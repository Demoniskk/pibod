package backup

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Paths the helper derives from the data root (read from the root-owned config by the caller).
type Paths struct {
	SystemDir string // <data>/backups/system
	StacksDir string // <data>/stacks
}

// RunHelper handles `pibod helper system-*` as root. Output (paths, plans) goes to stdout.
func RunHelper(p Paths, version string, disks map[string]string, args []string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	switch {
	case len(args) == 2 && args[0] == "system-backup":
		out, err := CreateSystem(p.SystemDir, p.StacksDir, args[1], version, disks)
		if err != nil {
			return err
		}
		chownPibod(out)
		fmt.Println(filepath.Base(out))
		return nil
	case len(args) == 2 && (args[0] == "system-restore-plan" || args[0] == "system-restore"):
		if !ValidBackupName(args[1]) {
			return errors.New("invalid backup name")
		}
		f, err := os.Open(filepath.Join(p.SystemDir, args[1]))
		if err != nil {
			return err
		}
		defer f.Close()
		m, changes, err := ReadArchive(f, p.StacksDir)
		if err != nil {
			return err
		}
		if args[0] == "system-restore-plan" {
			return json.NewEncoder(os.Stdout).Encode(map[string]any{"manifest": m, "changes": changes})
		}
		return restore(ctx, p, version, disks, changes)
	}
	return fmt.Errorf("unknown or malformed helper command: %q", args)
}

func restore(ctx context.Context, p Paths, version string, disks map[string]string, changes []Change) error {
	// Validate the risky files before touching anything.
	for _, c := range changes {
		if c.Status == "same" {
			continue
		}
		var check []string
		switch c.Path {
		case "/etc/sudoers.d/pibod":
			check = []string{"visudo", "-c", "-f"}
		case "/etc/fstab":
			check = []string{"findmnt", "--verify", "--tab-file"}
		default:
			continue
		}
		tmp, err := os.CreateTemp("", "pibod-check-*")
		if err != nil {
			return err
		}
		tmp.Write(c.data)
		tmp.Close()
		out, err := exec.CommandContext(ctx, check[0], append(check[1:], tmp.Name())...).CombinedOutput()
		os.Remove(tmp.Name())
		if err != nil {
			return fmt.Errorf("backup's %s is invalid, nothing restored: %s", c.Path, bytes.TrimSpace(out))
		}
	}
	pre, err := CreateSystem(p.SystemDir, p.StacksDir, "pre-restore", version, disks)
	if err != nil {
		return fmt.Errorf("pre-restore backup failed, nothing restored: %w", err)
	}
	chownPibod(pre)
	written, err := Apply(changes)
	for _, w := range written {
		if strings.HasPrefix(w, p.StacksDir+string(filepath.Separator)) {
			chownPibod(w)
			chownPibod(filepath.Dir(w))
		}
	}
	if err != nil {
		return fmt.Errorf("restore stopped after %d files (pre-restore backup: %s): %w", len(written), filepath.Base(pre), err)
	}
	// Restart what changed. PiBod itself last, without waiting, since that ends this request.
	touched := func(prefix string) bool {
		return slices.ContainsFunc(written, func(w string) bool { return strings.HasPrefix(w, prefix) })
	}
	exec.CommandContext(ctx, "systemctl", "daemon-reload").Run()
	if touched("/etc/samba/") || touched("/var/lib/samba/") {
		exec.CommandContext(ctx, "systemctl", "try-restart", "smbd").Run()
	}
	if touched("/etc/docker/") {
		exec.CommandContext(ctx, "systemctl", "restart", "docker").Run()
	}
	fmt.Printf("restored %d files; pre-restore backup %s\n", len(written), filepath.Base(pre))
	if touched("/etc/pibod/") || touched("/etc/systemd/system/pibod.service") {
		exec.Command("systemctl", "restart", "--no-block", "pibod").Run()
	}
	return nil
}

func chownPibod(path string) {
	u, err := user.Lookup("pibod")
	if err != nil {
		return
	}
	uid, _ := strconv.Atoi(u.Uid)
	gid, _ := strconv.Atoi(u.Gid)
	os.Chown(path, uid, gid)
}
