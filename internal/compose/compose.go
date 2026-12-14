// Package compose manages stacks: <dir>/<name>/compose.yaml plus an optional .env, driven by the
// `docker compose` CLI.
package compose

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

// Compose project names: lowercase letters, digits, dashes and underscores.
var reName = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)

func ValidName(s string) bool { return reName.MatchString(s) }

const (
	composeFile = "compose.yaml"
	envFile     = ".env"
)

type Stacks struct {
	Dir          string // e.g. /mnt/data/stacks
	DockerConfig string // DOCKER_CONFIG for the CLI (pibod has no home dir)
}

type Stack struct {
	Name    string `json:"name"`
	Compose string `json:"compose"`
	Env     string `json:"env"`
}

var ErrNotFound = errors.New("stack not found")

func (s *Stacks) path(name string, file ...string) string {
	return filepath.Join(append([]string{s.Dir, name}, file...)...)
}

// List returns stack names (directories that contain compose.yaml).
func (s *Stacks) List() ([]string, error) {
	entries, err := os.ReadDir(s.Dir)
	if err != nil {
		return nil, err
	}
	names := []string{}
	for _, e := range entries {
		if e.IsDir() && ValidName(e.Name()) {
			if _, err := os.Stat(s.path(e.Name(), composeFile)); err == nil {
				names = append(names, e.Name())
			}
		}
	}
	slices.Sort(names)
	return names, nil
}

func (s *Stacks) Get(name string) (Stack, error) {
	if !ValidName(name) {
		return Stack{}, ErrNotFound
	}
	c, err := os.ReadFile(s.path(name, composeFile))
	if errors.Is(err, fs.ErrNotExist) {
		return Stack{}, ErrNotFound
	}
	if err != nil {
		return Stack{}, err
	}
	env, err := os.ReadFile(s.path(name, envFile))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return Stack{}, err
	}
	return Stack{Name: name, Compose: string(c), Env: string(env)}, nil
}

// ValidationError carries `docker compose config` output to show inline in the editor.
type ValidationError struct{ Output string }

func (e *ValidationError) Error() string { return e.Output }

// Save validates the new files with `docker compose config -q` and only then replaces the old ones,
// keeping the previous versions as .bak. before runs between validation and the replace
// (the system backup); if it fails nothing is replaced.
func (s *Stacks) Save(ctx context.Context, st Stack, before func() error) error {
	if !ValidName(st.Name) {
		return fmt.Errorf("invalid stack name %q: lowercase letters, digits, - and _ only", st.Name)
	}
	dir := s.path(st.Name)
	if _, err := os.Stat(dir); errors.Is(err, fs.ErrNotExist) {
		defer os.Remove(dir) // new stack: drop the folder again if validation fails (no-op once it has files)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmpCompose, tmpEnv := filepath.Join(dir, ".compose.yaml.new"), filepath.Join(dir, ".env.new")
	defer os.Remove(tmpCompose)
	defer os.Remove(tmpEnv)
	if err := os.WriteFile(tmpCompose, []byte(st.Compose), 0o644); err != nil {
		return err
	}
	if err := os.WriteFile(tmpEnv, []byte(st.Env), 0o600); err != nil {
		return err
	}
	out, err := s.cmd(ctx, st.Name, "-f", tmpCompose, "--env-file", tmpEnv, "config", "-q").CombinedOutput()
	if err != nil {
		msg := strings.ReplaceAll(strings.TrimSpace(string(out)), tmpCompose, composeFile)
		if msg == "" {
			msg = err.Error()
		}
		return &ValidationError{Output: msg}
	}
	if err := before(); err != nil {
		return err
	}
	for _, f := range []string{composeFile, envFile} {
		if _, err := os.Stat(filepath.Join(dir, f)); err == nil {
			if err := copyFile(filepath.Join(dir, f), filepath.Join(dir, f+".bak")); err != nil {
				return err
			}
		}
	}
	if err := os.Rename(tmpCompose, filepath.Join(dir, composeFile)); err != nil {
		return err
	}
	if st.Env == "" {
		os.Remove(filepath.Join(dir, envFile))
		return nil
	}
	return os.Rename(tmpEnv, filepath.Join(dir, envFile))
}

// Rename moves a stack directory. The caller must make sure the stack is down first,
// because the compose project name changes with it.
func (s *Stacks) Rename(old, name string) error {
	if !ValidName(old) || !ValidName(name) {
		return errors.New("invalid stack name")
	}
	if _, err := os.Stat(s.path(name)); err == nil {
		return fmt.Errorf("stack %q already exists", name)
	}
	return os.Rename(s.path(old), s.path(name))
}

// Delete removes the stack's own files. Anything else in the folder (bind-mounted app data) is kept,
// and the folder stays if it isn't empty. Returns whether the folder was removed.
func (s *Stacks) Delete(name string) (removedDir bool, err error) {
	if !ValidName(name) {
		return false, ErrNotFound
	}
	for _, f := range []string{composeFile, envFile, composeFile + ".bak", envFile + ".bak"} {
		if err := os.Remove(s.path(name, f)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return false, err
		}
	}
	return os.Remove(s.path(name)) == nil, nil
}

// Actions maps UI actions to compose arguments.
var Actions = map[string][]string{
	"up":      {"up", "-d", "--remove-orphans"},
	"down":    {"down"},
	"pull":    {"pull"},
	"restart": {"restart"},
}

// Run executes a compose action and calls line for each output line.
func (s *Stacks) Run(ctx context.Context, name, action string, line func(string)) error {
	args, ok := Actions[action]
	if !ok {
		return fmt.Errorf("unknown action %q", action)
	}
	if !ValidName(name) {
		return ErrNotFound
	}
	if _, err := os.Stat(s.path(name, composeFile)); err != nil {
		return ErrNotFound
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Minute)
	defer cancel()
	cmd := s.cmd(ctx, name, append([]string{"-f", s.path(name, composeFile), "--ansi", "never", "--progress", "plain"}, args...)...)
	pr, pw := io.Pipe()
	cmd.Stdout, cmd.Stderr = pw, pw
	if err := cmd.Start(); err != nil {
		return err
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait(); pw.Close() }()
	sc := bufio.NewScanner(pr)
	for sc.Scan() {
		line(sc.Text())
	}
	return <-done
}

func (s *Stacks) cmd(ctx context.Context, name string, args ...string) *exec.Cmd {
	full := append([]string{"compose", "-p", name, "--project-directory", s.path(name)}, args...)
	cmd := exec.CommandContext(ctx, "docker", full...)
	cmd.Dir = s.path(name)
	cmd.Env = append(os.Environ(), "DOCKER_CONFIG="+s.DockerConfig)
	return cmd
}

func copyFile(src, dst string) error {
	b, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	info, err := os.Stat(src)
	if err != nil {
		return err
	}
	return os.WriteFile(dst, b, info.Mode().Perm())
}
