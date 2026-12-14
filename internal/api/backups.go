package api

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"pibod/internal/backup"
	"pibod/internal/config"
)

type backupsAPI struct {
	cfgPath   string
	r         *backup.Runner
	systemDir string
}

// SystemBackup asks the root helper for a system backup and returns the file name.
func SystemBackup(ctx context.Context, reason string) (string, error) {
	out, err := runHelperOut(ctx, 2*time.Minute, "system-backup", reason)
	return strings.TrimSpace(string(out)), err
}

// backupBeforeChange takes a system backup before a risky change and refuses the change if it fails.
func backupBeforeChange(w http.ResponseWriter, r *http.Request, reason string) bool {
	if _, err := SystemBackup(r.Context(), reason); err != nil {
		writeErr(w, http.StatusInternalServerError, "system backup before this change failed, nothing was changed: "+err.Error())
		return false
	}
	return true
}

func (a backupsAPI) jobs() []config.BackupJob {
	c, err := config.Load(a.cfgPath)
	if err != nil {
		return nil
	}
	return c.BackupJobs
}

func (a backupsAPI) job(w http.ResponseWriter, id string) (config.BackupJob, bool) {
	for _, j := range a.jobs() {
		if j.ID == id {
			return j, true
		}
	}
	writeErr(w, http.StatusNotFound, "backup job not found")
	return config.BackupJob{}, false
}

type jobStatus struct {
	config.BackupJob
	LastSuccess *time.Time  `json:"last_success"`
	LastRun     *backup.Run `json:"last_run"`
	Overdue     bool        `json:"overdue"`
	Warnings    []string    `json:"warnings"`
}

func (a backupsAPI) overview(w http.ResponseWriter, r *http.Request) {
	h := a.r.History()
	now := time.Now()
	jobs := []jobStatus{}
	for _, j := range a.jobs() {
		js := jobStatus{BackupJob: j, Overdue: backup.Overdue(j, h, now)}
		js.Warnings, _ = a.r.ValidateJob(&j)
		for i := len(h) - 1; i >= 0; i-- {
			if h[i].JobID != j.ID || h[i].Kind != "backup" {
				continue
			}
			if js.LastRun == nil {
				js.LastRun = &h[i]
			}
			if h[i].OK {
				js.LastSuccess = &h[i].End
				break
			}
		}
		jobs = append(jobs, js)
	}
	recent := h[max(0, len(h)-50):]
	slices.Reverse(recent)
	writeJSON(w, map[string]any{"jobs": jobs, "history": recent, "live": a.r.LiveState(), "allowed_env": backup.AllowedEnv})
}

func (a backupsAPI) saveJob(w http.ResponseWriter, r *http.Request, create bool) {
	var j config.BackupJob
	if err := readJSON(r, &j); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if !create {
		j.ID = r.PathValue("id")
	}
	if create && j.Password == "" {
		b := make([]byte, 24)
		rand.Read(b)
		j.Password = hex.EncodeToString(b)
	}
	warnings, err := a.r.ValidateJob(&j)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	_, err = config.Update(a.cfgPath, func(c *config.Config) error {
		i := slices.IndexFunc(c.BackupJobs, func(x config.BackupJob) bool { return x.ID == j.ID })
		switch {
		case create && i >= 0:
			return errors.New("a job with that id already exists")
		case create:
			j.Created = time.Now()
			c.BackupJobs = append(c.BackupJobs, j)
		case i < 0:
			return errors.New("backup job not found")
		default:
			j.Created = c.BackupJobs[i].Created
			c.BackupJobs[i] = j
		}
		return nil
	})
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	slog.Info("backup job saved", "id", j.ID, "created", create)
	writeJSON(w, map[string]any{"ok": true, "warnings": warnings, "password": j.Password})
}

func (a backupsAPI) deleteJob(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	_, err := config.Update(a.cfgPath, func(c *config.Config) error {
		c.BackupJobs = slices.DeleteFunc(c.BackupJobs, func(x config.BackupJob) bool { return x.ID == id })
		return nil
	})
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	slog.Info("backup job deleted (repository kept)", "id", id)
	writeJSON(w, map[string]bool{"ok": true})
}

func (a backupsAPI) runJob(w http.ResponseWriter, r *http.Request) {
	j, ok := a.job(w, r.PathValue("id"))
	if !ok {
		return
	}
	var err error
	switch kind := r.PathValue("kind"); kind {
	case "backup":
		err = a.r.Enqueue(j.ID, kind, func(ctx context.Context, run *backup.Run) error { return a.r.Backup(ctx, j, run) })
	case "check":
		err = a.r.Enqueue(j.ID, kind, func(ctx context.Context, run *backup.Run) error { return a.r.Check(ctx, j) })
	default:
		writeErr(w, http.StatusNotFound, "unknown action")
		return
	}
	if err != nil {
		writeErr(w, http.StatusConflict, err.Error())
		return
	}
	writeJSON(w, map[string]bool{"ok": true})
}

// live streams the running task's state once a second.
func (a backupsAPI) live(w http.ResponseWriter, r *http.Request) {
	send, ok := sseStart(w)
	if !ok {
		return
	}
	t := time.NewTicker(time.Second)
	defer t.Stop()
	for {
		if err := send(a.r.LiveState()); err != nil {
			return
		}
		select {
		case <-r.Context().Done():
			return
		case <-t.C:
		}
	}
}

func (a backupsAPI) snapshots(w http.ResponseWriter, r *http.Request) {
	j, ok := a.job(w, r.PathValue("id"))
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
	defer cancel()
	s, err := a.r.Snapshots(ctx, j)
	if err != nil {
		writeErr(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, s)
}

func (a backupsAPI) ls(w http.ResponseWriter, r *http.Request) {
	j, ok := a.job(w, r.PathValue("id"))
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Minute)
	defer cancel()
	nodes, err := a.r.Ls(ctx, j, r.PathValue("snap"), r.URL.Query().Get("path"))
	if err != nil {
		writeErr(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, nodes)
}

func (a backupsAPI) restore(w http.ResponseWriter, r *http.Request) {
	j, ok := a.job(w, r.PathValue("id"))
	if !ok {
		return
	}
	var req struct {
		backup.RestorePlan
		Confirm bool `json:"confirm"`
	}
	if err := readJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if req.ToOriginal && !req.Confirm {
		writeErr(w, http.StatusBadRequest, "restoring over the original files needs explicit confirmation")
		return
	}
	plan := req.RestorePlan
	err := a.r.Enqueue(j.ID, "restore", func(ctx context.Context, run *backup.Run) error {
		target, err := a.r.Restore(ctx, j, plan)
		run.Snapshot = plan.Snapshot
		if err == nil {
			a.r.Log("Restored to " + target)
		}
		return err
	})
	if err != nil {
		writeErr(w, http.StatusConflict, err.Error())
		return
	}
	slog.Info("restore queued", "job", j.ID, "snapshot", plan.Snapshot, "paths", plan.Paths, "original", plan.ToOriginal)
	writeJSON(w, map[string]bool{"ok": true})
}

// ---- system backups ----

type systemFile struct {
	Name    string    `json:"name"`
	Size    int64     `json:"size"`
	ModTime time.Time `json:"mtime"`
}

func (a backupsAPI) systemList(w http.ResponseWriter, r *http.Request) {
	entries, err := os.ReadDir(a.systemDir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	out := []systemFile{}
	for _, e := range entries {
		if info, err := e.Info(); err == nil && backup.ValidBackupName(e.Name()) {
			out = append(out, systemFile{e.Name(), info.Size(), info.ModTime()})
		}
	}
	slices.SortFunc(out, func(x, y systemFile) int { return strings.Compare(y.Name, x.Name) })
	writeJSON(w, out)
}

func (a backupsAPI) systemCreate(w http.ResponseWriter, r *http.Request) {
	name, err := SystemBackup(r.Context(), "manual")
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, map[string]string{"name": name})
}

// systemDownload returns the archive, encrypted with the given password when one is set.
func (a backupsAPI) systemDownload(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if !backup.ValidBackupName(name) {
		writeErr(w, http.StatusBadRequest, "invalid backup name")
		return
	}
	var req struct {
		Password string `json:"password"`
	}
	if err := readJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	b, err := os.ReadFile(filepath.Join(a.systemDir, name))
	if err != nil {
		writeErr(w, http.StatusNotFound, "backup not found")
		return
	}
	if req.Password != "" {
		if b, err = backup.Encrypt(req.Password, b); err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		name += ".enc"
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", name))
	w.Write(b)
}

// systemUpload stores an uploaded (optionally encrypted) backup so it can be planned and restored.
func (a backupsAPI) systemUpload(w http.ResponseWriter, r *http.Request) {
	b, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 64<<20))
	if err != nil {
		writeErr(w, http.StatusBadRequest, "upload too large or interrupted")
		return
	}
	if backup.IsEncrypted(b) {
		if b, err = backup.Decrypt(r.Header.Get("X-Backup-Password"), b); err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
	}
	if _, _, err := backup.ReadArchive(bytes.NewReader(b), os.TempDir()); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	name := fmt.Sprintf("pibod-system-%s-uploaded.tar.gz", time.Now().Format("20060102-150405"))
	if err := os.WriteFile(filepath.Join(a.systemDir, name), b, 0o600); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, map[string]string{"name": name})
}

func (a backupsAPI) systemPlan(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if !backup.ValidBackupName(name) {
		writeErr(w, http.StatusBadRequest, "invalid backup name")
		return
	}
	out, err := runHelperOut(r.Context(), time.Minute, "system-restore-plan", name)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Write(out)
}

func (a backupsAPI) systemRestore(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	var req struct {
		Confirm bool `json:"confirm"`
	}
	if err := readJSON(r, &req); err != nil || !req.Confirm || !backup.ValidBackupName(name) {
		writeErr(w, http.StatusBadRequest, "confirm the restore and pick a valid backup")
		return
	}
	slog.Warn("system restore", "backup", name, "ip", clientIP(r))
	out, err := runHelperOut(r.Context(), 10*time.Minute, "system-restore", name)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, map[string]string{"result": strings.TrimSpace(string(out))})
}

func (a backupsAPI) routes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/backups", a.overview)
	mux.HandleFunc("GET /api/backups/live", a.live)
	mux.HandleFunc("POST /api/backups/jobs", func(w http.ResponseWriter, r *http.Request) { a.saveJob(w, r, true) })
	mux.HandleFunc("PUT /api/backups/jobs/{id}", func(w http.ResponseWriter, r *http.Request) { a.saveJob(w, r, false) })
	mux.HandleFunc("DELETE /api/backups/jobs/{id}", a.deleteJob)
	mux.HandleFunc("POST /api/backups/jobs/{id}/run/{kind}", a.runJob)
	mux.HandleFunc("GET /api/backups/jobs/{id}/snapshots", a.snapshots)
	mux.HandleFunc("GET /api/backups/jobs/{id}/snapshots/{snap}/ls", a.ls)
	mux.HandleFunc("POST /api/backups/jobs/{id}/restore", a.restore)
	mux.HandleFunc("GET /api/backups/system", a.systemList)
	mux.HandleFunc("POST /api/backups/system", a.systemCreate)
	mux.HandleFunc("POST /api/backups/system/upload", a.systemUpload)
	mux.HandleFunc("POST /api/backups/system/{name}/download", a.systemDownload)
	mux.HandleFunc("GET /api/backups/system/{name}/plan", a.systemPlan)
	mux.HandleFunc("POST /api/backups/system/{name}/restore", a.systemRestore)
}
