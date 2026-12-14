package backup

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"pibod/internal/config"
)

var (
	reJobID     = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)
	reContainer = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,127}$`)
	reVolume    = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,127}$`)
	reDBUser    = regexp.MustCompile(`^[a-zA-Z0-9_][a-zA-Z0-9_.-]{0,62}$`)
	reInPath    = regexp.MustCompile(`^/[a-zA-Z0-9._/-]{1,255}$`)
	reSnapshot  = regexp.MustCompile(`^([0-9a-f]{8,64}|latest)$`)
	reTime      = regexp.MustCompile(`^([01][0-9]|2[0-3]):[0-5][0-9]$`)
)

// AllowedEnv are the backend credential variables a job may set (also kept through sudo).
var AllowedEnv = []string{"AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY", "AWS_DEFAULT_REGION", "B2_ACCOUNT_ID", "B2_ACCOUNT_KEY", "RESTIC_REST_USERNAME", "RESTIC_REST_PASSWORD"}

func ValidSnapshot(s string) bool { return reSnapshot.MatchString(s) }

// Run is one entry in the backup history.
type Run struct {
	JobID    string    `json:"job_id"` // "system" for system backups
	Kind     string    `json:"kind"`   // backup, check, restore, system
	Start    time.Time `json:"start"`
	End      time.Time `json:"end"`
	OK       bool      `json:"ok"`
	Error    string    `json:"error,omitempty"`
	Added    int64     `json:"added,omitempty"` // bytes added to the repo
	Total    int64     `json:"total,omitempty"` // bytes processed
	Snapshot string    `json:"snapshot,omitempty"`
}

// Live is the state of the running task, polled by the UI.
type Live struct {
	JobID   string    `json:"job_id"`
	Kind    string    `json:"kind"`
	Start   time.Time `json:"start"`
	Percent float64   `json:"percent"`
	Lines   []string  `json:"lines"`
}

// Runner executes one backup task at a time and keeps the history on the data disk.
type Runner struct {
	DataRoots   []string
	DockerRoot  string // <data>/docker, for volume paths
	DumpDir     string // <data>/pibod/dumps
	CacheDir    string // <data>/pibod/restic-cache
	RestoreDir  string // <data>/restore
	HistoryFile string // <data>/pibod/backup-history.json
	Restic      string // restic binary, run through sudo

	mu      sync.Mutex
	running bool
	queued  map[string]bool
	live    *Live
	tasks   chan task
}

type task struct {
	key string
	fn  func(ctx context.Context, r *Run) error
	run Run
}

// Start launches the single worker.
func (r *Runner) Start(ctx context.Context) {
	r.tasks = make(chan task, 32)
	r.queued = map[string]bool{}
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case t := <-r.tasks:
				r.exec(ctx, t)
			}
		}
	}()
}

// Enqueue adds a task unless the same key is already waiting or running.
func (r *Runner) Enqueue(jobID, kind string, fn func(ctx context.Context, run *Run) error) error {
	key := jobID + "/" + kind
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.queued[key] {
		return errors.New("already queued or running")
	}
	select {
	case r.tasks <- task{key: key, fn: fn, run: Run{JobID: jobID, Kind: kind}}:
		r.queued[key] = true
		return nil
	default:
		return errors.New("backup queue is full")
	}
}

func (r *Runner) exec(ctx context.Context, t task) {
	run := t.run
	run.Start = time.Now()
	r.mu.Lock()
	r.running = true
	r.live = &Live{JobID: run.JobID, Kind: run.Kind, Start: run.Start}
	r.mu.Unlock()

	err := t.fn(ctx, &run)
	run.End, run.OK = time.Now(), err == nil
	if err != nil {
		run.Error = err.Error()
		r.log("ERROR: " + err.Error())
	}
	r.appendHistory(run)

	r.mu.Lock()
	r.running, r.live = false, nil
	delete(r.queued, t.key)
	r.mu.Unlock()
}

// Log adds a line to the running task's output.
func (r *Runner) Log(line string) { r.log(line) }

func (r *Runner) log(line string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.live == nil {
		return
	}
	r.live.Lines = append(r.live.Lines, line)
	if len(r.live.Lines) > 300 {
		r.live.Lines = r.live.Lines[len(r.live.Lines)-300:]
	}
}

// LiveState returns a copy of the running task's state (nil when idle).
func (r *Runner) LiveState() *Live {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.live == nil {
		return nil
	}
	l := *r.live
	l.Lines = slices.Clone(l.Lines)
	return &l
}

const keepHistory = 500

var historyMu sync.Mutex

func (r *Runner) History() []Run {
	historyMu.Lock()
	defer historyMu.Unlock()
	var h []Run
	b, err := os.ReadFile(r.HistoryFile)
	if err == nil {
		json.Unmarshal(b, &h)
	}
	return h
}

func (r *Runner) appendHistory(run Run) {
	h := append(r.History(), run)
	if len(h) > keepHistory {
		h = h[len(h)-keepHistory:]
	}
	historyMu.Lock()
	defer historyMu.Unlock()
	b, _ := json.Marshal(h)
	tmp := r.HistoryFile + ".tmp"
	if os.WriteFile(tmp, b, 0o600) == nil {
		os.Rename(tmp, r.HistoryFile)
	}
}

// ValidateJob checks a job before it is saved. warnings are shown in the UI but don't block.
func (r *Runner) ValidateJob(j *config.BackupJob) (warnings []string, err error) {
	if !reJobID.MatchString(j.ID) {
		return nil, errors.New("job id: lowercase letters, digits and - only")
	}
	if strings.TrimSpace(j.Name) == "" {
		j.Name = j.ID
	}
	if len(j.Sources)+len(j.Volumes)+len(j.Hooks) == 0 {
		return nil, errors.New("pick at least one folder, volume or database")
	}
	for i, s := range j.Sources {
		j.Sources[i] = path.Clean(s)
		if !r.insideData(j.Sources[i]) {
			return nil, fmt.Errorf("source %q is not inside the data folders", s)
		}
	}
	for _, v := range j.Volumes {
		if !reVolume.MatchString(v) {
			return nil, fmt.Errorf("invalid volume name %q", v)
		}
	}
	for _, h := range j.Hooks {
		if !reContainer.MatchString(h.Container) {
			return nil, fmt.Errorf("invalid container name %q", h.Container)
		}
		switch h.Type {
		case "postgres", "mysql":
			if h.User != "" && !reDBUser.MatchString(h.User) {
				return nil, fmt.Errorf("invalid database user %q", h.User)
			}
		case "sqlite":
			if !reInPath.MatchString(h.Path) || strings.Contains(h.Path, "..") {
				return nil, fmt.Errorf("sqlite hook needs the database path inside the container, e.g. /data/app.db")
			}
		default:
			return nil, fmt.Errorf("unknown hook type %q", h.Type)
		}
	}
	for _, c := range j.StopContainers {
		if !reContainer.MatchString(c) {
			return nil, fmt.Errorf("invalid container name %q", c)
		}
	}
	for k := range j.Env {
		if !slices.Contains(AllowedEnv, k) {
			return nil, fmt.Errorf("unsupported setting %q (allowed: %s)", k, strings.Join(AllowedEnv, ", "))
		}
	}
	j.Repo = strings.TrimSpace(j.Repo)
	switch {
	case j.Repo == "":
		return nil, errors.New("target repository is required")
	case strings.HasPrefix(j.Repo, "/"):
		j.Repo = path.Clean(j.Repo)
		if r.overlapsSources(j) {
			return nil, errors.New("the target can't be inside a source folder (or the other way round)")
		}
		if sameDisk(j.Repo, append(slices.Clone(j.Sources), r.DockerRoot)) {
			warnings = append(warnings, "Target is on the same physical disk as the data. This is not a real backup: if the disk dies, both are gone.")
		}
	case strings.HasPrefix(j.Repo, "-") || strings.ContainsAny(j.Repo, " \n\t"):
		return nil, errors.New("invalid repository")
	}
	if j.Password == "" {
		return nil, errors.New("repository password is required")
	}
	switch j.Schedule.Kind {
	case "manual":
	case "daily", "weekly":
		if !reTime.MatchString(j.Schedule.Time) {
			return nil, errors.New("pick a time like 03:00")
		}
		if j.Schedule.Weekday < 0 || j.Schedule.Weekday > 6 {
			return nil, errors.New("invalid weekday")
		}
	case "hourly":
		if j.Schedule.EveryHours < 1 || j.Schedule.EveryHours > 168 {
			return nil, errors.New("custom schedule: every 1–168 hours")
		}
	default:
		return nil, errors.New("schedule must be manual, daily, weekly or hourly")
	}
	if j.Keep.Daily < 0 || j.Keep.Weekly < 0 || j.Keep.Monthly < 0 {
		return nil, errors.New("retention counts can't be negative")
	}
	if len(j.StopContainers) > 0 {
		warnings = append(warnings, "Containers listed under “stop during backup” are down while the backup runs.")
	}
	return warnings, nil
}

func (r *Runner) insideData(p string) bool {
	return slices.ContainsFunc(r.DataRoots, func(root string) bool { return p == root || strings.HasPrefix(p, root+"/") })
}

func (r *Runner) overlapsSources(j *config.BackupJob) bool {
	within := func(a, b string) bool { return a == b || strings.HasPrefix(a, b+"/") }
	for _, s := range append(slices.Clone(j.Sources), r.DumpDir) {
		if within(j.Repo, s) || within(s, j.Repo) {
			return true
		}
	}
	return false
}

// restic runs restic as root through sudo at low CPU and I/O priority. Secrets travel in the
// environment (kept by the env_keep rule in deploy/sudoers), never on the command line.
func (r *Runner) restic(ctx context.Context, j config.BackupJob, line func(string), args ...string) error {
	full := append([]string{"-c3", "nice", "-n", "19", "sudo", "-n", r.Restic}, args...)
	cmd := exec.CommandContext(ctx, "ionice", full...)
	env := append(os.Environ(), "RESTIC_REPOSITORY="+j.Repo, "RESTIC_PASSWORD="+j.Password, "RESTIC_CACHE_DIR="+r.CacheDir)
	for k, v := range j.Env {
		env = append(env, k+"="+v)
	}
	cmd.Env = env
	pr, pw := io.Pipe()
	cmd.Stdout, cmd.Stderr = pw, pw
	if err := cmd.Start(); err != nil {
		return err
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait(); pw.Close() }()
	sc := bufio.NewScanner(pr)
	sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
	var last string
	for sc.Scan() {
		last = sc.Text()
		line(last)
	}
	if err := <-done; err != nil {
		if last != "" && !strings.HasPrefix(last, "{") {
			return fmt.Errorf("restic: %s", last)
		}
		return fmt.Errorf("restic: %w", err)
	}
	return nil
}

// resticJSON runs restic and returns stdout only (for --json listings).
func (r *Runner) resticJSON(ctx context.Context, j config.BackupJob, args ...string) ([]byte, error) {
	var out []byte
	var other []string
	err := r.restic(ctx, j, func(l string) {
		if strings.HasPrefix(l, "{") || strings.HasPrefix(l, "[") {
			out = append(append(out, l...), '\n')
		} else {
			other = append(other, l)
		}
	}, args...)
	if err != nil && len(other) > 0 {
		err = fmt.Errorf("restic: %s", other[len(other)-1])
	}
	return out, err
}

func (r *Runner) ensureRepo(ctx context.Context, j config.BackupJob) error {
	if _, err := r.resticJSON(ctx, j, "cat", "config", "--json"); err == nil {
		return nil
	}
	if strings.HasPrefix(j.Repo, "/") {
		if err := os.MkdirAll(j.Repo, 0o700); err != nil && !errors.Is(err, os.ErrPermission) {
			return err
		}
	}
	r.log("Initialising repository " + j.Repo)
	return r.restic(ctx, j, r.log, "init")
}

// Backup runs hooks, (optionally) stops containers, backs up, then applies retention.
func (r *Runner) Backup(ctx context.Context, j config.BackupJob, run *Run) error {
	dumpDir := filepath.Join(r.DumpDir, j.ID)
	sources := slices.Clone(j.Sources)
	if len(j.Hooks) > 0 {
		if err := os.MkdirAll(dumpDir, 0o700); err != nil {
			return err
		}
		for _, h := range j.Hooks {
			if err := r.dump(ctx, h, dumpDir); err != nil {
				return fmt.Errorf("pre-backup hook %s/%s: %w", h.Type, h.Container, err)
			}
		}
		sources = append(sources, dumpDir)
	}
	for _, v := range j.Volumes {
		sources = append(sources, filepath.Join(r.DockerRoot, "volumes", v, "_data"))
	}
	if len(j.StopContainers) > 0 {
		r.log("Stopping containers (opt-in): " + strings.Join(j.StopContainers, ", "))
		if out, err := exec.CommandContext(ctx, "docker", append([]string{"stop"}, j.StopContainers...)...).CombinedOutput(); err != nil {
			return fmt.Errorf("stop containers: %s", strings.TrimSpace(string(out)))
		}
		defer func() {
			// Start them again even if the backup failed or was cancelled.
			sctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
			defer cancel()
			out, err := exec.CommandContext(sctx, "docker", append([]string{"start"}, j.StopContainers...)...).CombinedOutput()
			r.log(fmt.Sprintf("Started containers again: %s %v", strings.TrimSpace(string(out)), err))
		}()
	}
	if err := r.ensureRepo(ctx, j); err != nil {
		return err
	}
	r.log("Backing up " + strings.Join(sources, ", "))
	args := append([]string{"backup", "--json", "--tag", "pibod-" + j.ID}, sources...)
	err := r.restic(ctx, j, func(l string) {
		var m struct {
			Type       string  `json:"message_type"`
			Percent    float64 `json:"percent_done"`
			Added      int64   `json:"data_added"`
			Total      int64   `json:"total_bytes_processed"`
			SnapshotID string  `json:"snapshot_id"`
			Error      *struct {
				Message string `json:"message"`
			} `json:"error"`
			Item string `json:"item"`
		}
		if json.Unmarshal([]byte(l), &m) != nil {
			r.log(l)
			return
		}
		switch m.Type {
		case "status":
			r.mu.Lock()
			if r.live != nil {
				r.live.Percent = m.Percent
			}
			r.mu.Unlock()
		case "summary":
			run.Added, run.Total, run.Snapshot = m.Added, m.Total, m.SnapshotID
			r.log(fmt.Sprintf("Snapshot %s saved: %d bytes processed, %d new", m.SnapshotID, m.Total, m.Added))
		case "error":
			if m.Error != nil {
				r.log("warning: " + m.Item + ": " + m.Error.Message)
			}
		}
	}, args...)
	if err != nil {
		return err
	}
	if k := j.Keep; k.Daily+k.Weekly+k.Monthly > 0 {
		r.log("Applying retention")
		return r.restic(ctx, j, r.log, "forget", "--prune", "--tag", "pibod-"+j.ID,
			"--keep-daily", fmt.Sprint(k.Daily), "--keep-weekly", fmt.Sprint(k.Weekly), "--keep-monthly", fmt.Sprint(k.Monthly))
	}
	return nil
}

// dump writes one database dump into dir via `docker exec`. Containers keep running.
func (r *Runner) dump(ctx context.Context, h config.Hook, dir string) error {
	var args []string
	switch h.Type {
	case "postgres":
		user := h.User
		if user == "" {
			user = "postgres"
		}
		args = []string{"exec", h.Container, "pg_dumpall", "-U", user}
	case "mysql":
		// fixed script; the password comes from the container's own environment
		args = []string{"exec", h.Container, "sh", "-c", `exec mysqldump --all-databases --single-transaction -uroot -p"${MYSQL_ROOT_PASSWORD:-$MARIADB_ROOT_PASSWORD}"`}
	case "sqlite":
		args = []string{"exec", h.Container, "sqlite3", h.Path, ".dump"}
	}
	out := filepath.Join(dir, h.Container+"-"+h.Type+".sql")
	f, err := os.OpenFile(out+".tmp", os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, "docker", args...)
	var stderr strings.Builder
	cmd.Stdout, cmd.Stderr = f, &stderr
	r.log(fmt.Sprintf("Dumping %s database in %s", h.Type, h.Container))
	err = cmd.Run()
	f.Close()
	if err != nil {
		os.Remove(out + ".tmp")
		return fmt.Errorf("%v: %s", err, strings.TrimSpace(stderr.String()))
	}
	return os.Rename(out+".tmp", out)
}

func (r *Runner) Check(ctx context.Context, j config.BackupJob) error {
	return r.restic(ctx, j, r.log, "check")
}

type Snapshot struct {
	ID      string    `json:"id"`
	ShortID string    `json:"short_id"`
	Time    time.Time `json:"time"`
	Paths   []string  `json:"paths"`
	Tags    []string  `json:"tags"`
	Summary *struct {
		TotalBytes int64 `json:"total_bytes_processed"`
		DataAdded  int64 `json:"data_added"`
	} `json:"summary,omitempty"`
}

func (r *Runner) Snapshots(ctx context.Context, j config.BackupJob) ([]Snapshot, error) {
	out, err := r.resticJSON(ctx, j, "snapshots", "--json")
	if err != nil {
		return nil, err
	}
	var s []Snapshot
	if err := json.Unmarshal(out, &s); err != nil {
		return nil, err
	}
	slices.Reverse(s) // newest first
	return s, nil
}

type Node struct {
	Name  string    `json:"name"`
	Type  string    `json:"type"` // file, dir, symlink
	Path  string    `json:"path"`
	Size  int64     `json:"size"`
	MTime time.Time `json:"mtime"`
}

// Ls lists the direct children of dir inside a snapshot.
func (r *Runner) Ls(ctx context.Context, j config.BackupJob, snap, dir string) ([]Node, error) {
	if !ValidSnapshot(snap) {
		return nil, errors.New("invalid snapshot id")
	}
	dir = path.Clean("/" + dir)
	out, err := r.resticJSON(ctx, j, "ls", "--json", snap, dir)
	if err != nil {
		return nil, err
	}
	nodes := []Node{}
	sc := bufio.NewScanner(strings.NewReader(string(out)))
	sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
	for sc.Scan() {
		var n Node
		var kind struct {
			StructType string `json:"struct_type"`
		}
		json.Unmarshal(sc.Bytes(), &kind)
		if kind.StructType != "node" || json.Unmarshal(sc.Bytes(), &n) != nil || n.Path == dir {
			continue
		}
		nodes = append(nodes, n)
	}
	return nodes, nil
}

// RestorePlan says where a restore goes. ToOriginal overwrites live files and needs confirmation.
type RestorePlan struct {
	Snapshot   string   `json:"snapshot"`
	Paths      []string `json:"paths"`
	ToOriginal bool     `json:"to_original"`
}

// Restore restores into <restore>/<snap>-<date>/ by default. To the original location it first
// takes a fresh snapshot of the current state.
func (r *Runner) Restore(ctx context.Context, j config.BackupJob, p RestorePlan) (string, error) {
	if !ValidSnapshot(p.Snapshot) || len(p.Paths) == 0 {
		return "", errors.New("pick a snapshot and at least one file or folder")
	}
	for i, x := range p.Paths {
		p.Paths[i] = path.Clean("/" + x)
		if !r.insideData(p.Paths[i]) && !strings.HasPrefix(p.Paths[i], r.DumpDir+"/") {
			return "", fmt.Errorf("%s is outside the data folders", x)
		}
	}
	target := filepath.Join(r.RestoreDir, fmt.Sprintf("%s-%s", p.Snapshot, time.Now().Format("20060102-150405")))
	if p.ToOriginal {
		target = "/"
		r.log("Taking a snapshot of the current state first")
		if err := r.restic(ctx, j, r.log, append([]string{"backup", "--tag", "pibod-" + j.ID, "--tag", "pre-restore"}, p.Paths...)...); err != nil {
			return "", fmt.Errorf("safety snapshot failed, nothing restored: %w", err)
		}
	}
	args := []string{"restore", p.Snapshot, "--target", target}
	for _, x := range p.Paths {
		args = append(args, "--include", x)
	}
	r.log(fmt.Sprintf("Restoring %s to %s", strings.Join(p.Paths, ", "), target))
	return target, r.restic(ctx, j, r.log, args...)
}
