// Package backup implements system backups (PiBod's own config) and restic data backups.
package backup

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"
)

// SystemFiles are the fixed absolute paths a system backup holds. Restore writes only these
// (plus stack files), whatever the archive claims to contain.
var SystemFiles = []string{
	"/etc/pibod/config.yaml",
	"/etc/samba/smb.conf",
	"/etc/samba/pibod-global.conf",
	"/etc/samba/pibod-shares.conf",
	"/var/lib/samba/private/passdb.tdb",
	"/var/lib/samba/private/secrets.tdb",
	"/etc/fstab",
	"/etc/docker/daemon.json",
	"/boot/dietpi.txt",
	"/boot/firmware/cmdline.txt",
	"/etc/sudoers.d/pibod",
	"/etc/systemd/system/pibod.service",
}

// stack files: <stacks>/<name>/compose.yaml or .env
var reStackFile = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}/(compose\.yaml|\.env)$`)

var reBackupName = regexp.MustCompile(`^pibod-system-\d{8}-\d{6}-[a-z0-9-]{1,32}\.tar\.gz$`)

func ValidBackupName(s string) bool { return reBackupName.MatchString(s) }

const KeepSystemBackups = 14

type Manifest struct {
	Version  string            `json:"version"`
	Created  time.Time         `json:"created"`
	Hostname string            `json:"hostname"`
	Reason   string            `json:"reason"`
	Disks    map[string]string `json:"disks"` // UUID -> mountpoint
	Files    []string          `json:"files"`
}

// stackPrefix is the archive folder for stack files.
const stackPrefix = "stacks/"

// archivePath maps an absolute system path to its path in the tar ("system/etc/fstab").
func archivePath(abs string) string { return "system" + abs }

// CreateSystem writes <dir>/pibod-system-<ts>-<reason>.tar.gz and returns its path.
// Runs as root (helper). Missing files are skipped, not fatal.
func CreateSystem(dir, stacksDir, reason, version string, disks map[string]string) (string, error) {
	if !regexp.MustCompile(`^[a-z0-9-]{1,32}$`).MatchString(reason) {
		return "", errors.New("invalid reason")
	}
	host, _ := os.Hostname()
	now := time.Now()
	m := Manifest{Version: version, Created: now, Hostname: host, Reason: reason, Disks: disks}

	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	add := func(name string, b []byte, mode fs.FileMode, mtime time.Time) error {
		m.Files = append(m.Files, name)
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: int64(mode.Perm()), Size: int64(len(b)), ModTime: mtime, Typeflag: tar.TypeReg}); err != nil {
			return err
		}
		_, err := tw.Write(b)
		return err
	}
	addFile := func(abs, name string) error {
		info, err := os.Stat(abs)
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		b, err := os.ReadFile(abs)
		if err != nil {
			return err
		}
		return add(name, b, info.Mode(), info.ModTime())
	}
	for _, f := range SystemFiles {
		if err := addFile(f, archivePath(f)); err != nil {
			return "", err
		}
	}
	stacks, _ := filepath.Glob(filepath.Join(stacksDir, "*", "*"))
	for _, f := range stacks {
		rel := filepath.ToSlash(strings.TrimPrefix(f, stacksDir+string(filepath.Separator)))
		if reStackFile.MatchString(rel) {
			if err := addFile(f, stackPrefix+rel); err != nil {
				return "", err
			}
		}
	}
	mb, _ := json.MarshalIndent(m, "", "  ")
	if err := add("manifest.json", mb, 0o644, now); err != nil {
		return "", err
	}
	if err := tw.Close(); err != nil {
		return "", err
	}
	if err := gz.Close(); err != nil {
		return "", err
	}
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return "", err
	}
	out := filepath.Join(dir, fmt.Sprintf("pibod-system-%s-%s.tar.gz", now.Format("20060102-150405"), reason))
	if err := os.WriteFile(out, buf.Bytes(), 0o600); err != nil {
		return "", err
	}
	return out, rotate(dir, KeepSystemBackups)
}

func rotate(dir string, keep int) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	var names []string
	for _, e := range entries {
		if ValidBackupName(e.Name()) {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names) // timestamped names sort oldest first
	for len(names) > keep {
		os.Remove(filepath.Join(dir, names[0]))
		names = names[1:]
	}
	return nil
}

// Change describes what restoring one file would do.
type Change struct {
	Path   string `json:"path"`
	Status string `json:"status"` // changed, new, same
	data   []byte
	mode   fs.FileMode
}

// ReadArchive maps archive entries to absolute target paths, dropping anything not on the allow-list.
func ReadArchive(r io.Reader, stacksDir string) (Manifest, []Change, error) {
	gz, err := gzip.NewReader(r)
	if err != nil {
		return Manifest{}, nil, fmt.Errorf("not a PiBod system backup: %w", err)
	}
	tr := tar.NewReader(gz)
	var m Manifest
	var changes []Change
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return m, nil, err
		}
		if h.Typeflag != tar.TypeReg || h.Size > 16<<20 {
			continue
		}
		b, err := io.ReadAll(io.LimitReader(tr, 16<<20))
		if err != nil {
			return m, nil, err
		}
		var target string
		switch {
		case h.Name == "manifest.json":
			if err := json.Unmarshal(b, &m); err != nil {
				return m, nil, fmt.Errorf("bad manifest: %w", err)
			}
			continue
		case strings.HasPrefix(h.Name, "system/") && slices.Contains(SystemFiles, strings.TrimPrefix(h.Name, "system")):
			target = strings.TrimPrefix(h.Name, "system")
		case strings.HasPrefix(h.Name, stackPrefix) && reStackFile.MatchString(strings.TrimPrefix(h.Name, stackPrefix)):
			target = filepath.Join(stacksDir, filepath.FromSlash(strings.TrimPrefix(h.Name, stackPrefix)))
		default:
			continue // not on the allow-list: ignored
		}
		c := Change{Path: target, data: b, mode: fs.FileMode(h.Mode).Perm(), Status: "new"}
		if cur, err := os.ReadFile(target); err == nil {
			c.Status = "changed"
			if bytes.Equal(cur, b) {
				c.Status = "same"
			}
		}
		changes = append(changes, c)
	}
	if m.Created.IsZero() {
		return m, nil, errors.New("not a PiBod system backup (no manifest)")
	}
	return m, changes, nil
}

// Apply writes changed and new files atomically. Returns the paths it wrote.
func Apply(changes []Change) ([]string, error) {
	var written []string
	for _, c := range changes {
		if c.Status == "same" {
			continue
		}
		if err := os.MkdirAll(filepath.Dir(c.Path), 0o755); err != nil {
			return written, err
		}
		mode := c.mode
		if info, err := os.Stat(c.Path); err == nil {
			mode = info.Mode().Perm() // keep current permissions
		}
		tmp := c.Path + ".pibod-restore"
		if err := os.WriteFile(tmp, c.data, mode); err != nil {
			return written, err
		}
		if err := os.Rename(tmp, c.Path); err != nil {
			os.Remove(tmp)
			return written, err
		}
		written = append(written, c.Path)
	}
	return written, nil
}
