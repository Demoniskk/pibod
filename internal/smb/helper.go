package smb

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/user"
	"path"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"pibod/internal/config"
)

const (
	GlobalFile = "/etc/samba/pibod-global.conf"
	SharesFile = "/etc/samba/pibod-shares.conf"
	MainConf   = "/etc/samba/smb.conf"
	userMarker = "pibod-smb" // GECOS of users PiBod created; it never touches any other account
)

// RunHelper handles `pibod helper smb-*` as root. stdin carries JSON settings or a password.
func RunHelper(dataRoots []string, args []string, stdin io.Reader) error {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
	defer cancel()
	if len(args) == 0 {
		return errors.New("missing subcommand")
	}
	cmd, a := args[0], args[1:]
	switch {
	case cmd == "smb-apply" && len(a) == 0:
		var s config.SMB
		if err := json.NewDecoder(io.LimitReader(stdin, 1<<20)).Decode(&s); err != nil {
			return fmt.Errorf("bad settings: %w", err)
		}
		return apply(ctx, s, dataRoots)
	case cmd == "smb-reload" && len(a) == 0:
		return run(ctx, nil, "smbcontrol", "all", "reload-config")
	case cmd == "smb-status" && len(a) == 0:
		return status(ctx)
	case cmd == "smb-kill" && len(a) == 1:
		return kill(a[0])
	case cmd == "smb-useradd" && len(a) == 1:
		return useradd(ctx, a[0])
	case cmd == "smb-userdel" && len(a) == 1:
		if err := ours(a[0]); err != nil {
			return err
		}
		run(ctx, nil, "smbpasswd", "-x", a[0]) // may not be in passdb yet
		return run(ctx, nil, "userdel", a[0])
	case cmd == "smb-passwd" && len(a) == 1:
		if err := ours(a[0]); err != nil {
			return err
		}
		pw, err := bufio.NewReader(io.LimitReader(stdin, 1024)).ReadString('\n')
		pw = strings.TrimRight(pw, "\r\n")
		if (err != nil && err != io.EOF) || len(pw) < 8 {
			return errors.New("password must be at least 8 characters")
		}
		// -s reads the new password twice from stdin; never on the command line, never logged.
		return run(ctx, strings.NewReader(pw+"\n"+pw+"\n"), "smbpasswd", "-a", "-s", a[0])
	case cmd == "smb-enable" && len(a) == 2 && (a[1] == "on" || a[1] == "off"):
		if err := ours(a[0]); err != nil {
			return err
		}
		flag := "-e"
		if a[1] == "off" {
			flag = "-d"
		}
		return run(ctx, nil, "smbpasswd", flag, a[0])
	case cmd == "smb-fixperms" && len(a) == 1:
		p := path.Clean(a[0])
		if !slices.ContainsFunc(dataRoots, func(r string) bool { return p == r || strings.HasPrefix(p, r+"/") }) {
			return errors.New("path must be inside the data folders")
		}
		// Ownership only: file contents are never touched.
		if err := run(ctx, nil, "chown", "-R", "--no-dereference", "pibod-share:pibod-share", "--", p); err != nil {
			return err
		}
		return run(ctx, nil, "chmod", "-R", "u+rwX,g+rwX", "--", p)
	}
	return fmt.Errorf("unknown or malformed helper command: %q", args)
}

func run(ctx context.Context, stdin io.Reader, name string, args ...string) error {
	c := exec.CommandContext(ctx, name, args...)
	c.Stdin = stdin
	if out, err := c.CombinedOutput(); err != nil {
		return fmt.Errorf("%s: %v: %s", name, err, strings.TrimSpace(string(out)))
	}
	return nil
}

// ours refuses any account PiBod did not create.
func ours(name string) error {
	if !ValidUser(name) {
		return errors.New("invalid user name")
	}
	u, err := user.Lookup(name)
	if err != nil {
		return fmt.Errorf("no such user %q", name)
	}
	if u.Name != userMarker {
		return fmt.Errorf("refusing: %q was not created by PiBod", name)
	}
	return nil
}

func useradd(ctx context.Context, name string) error {
	if !ValidUser(name) {
		return errors.New("invalid user name")
	}
	if _, err := user.Lookup(name); err == nil {
		if ours(name) == nil {
			return nil // already ours: nothing to do
		}
		return fmt.Errorf("a system user called %q already exists", name)
	}
	// No home, no login shell, no own group: an SMB-only identity.
	return run(ctx, nil, "useradd", "-M", "-N", "-g", "pibod-share", "-s", "/usr/sbin/nologin", "-c", userMarker, name)
}

// apply validates, writes temp files, checks them with testparm against a temp smb.conf,
// then moves them into place and reloads. On any error nothing changes.
func apply(ctx context.Context, s config.SMB, dataRoots []string) error {
	if err := Validate(&s, dataRoots); err != nil {
		return err
	}
	for _, sh := range s.Shares {
		if info, err := os.Stat(sh.Path); err != nil || !info.IsDir() {
			return fmt.Errorf("share %q: folder %s does not exist", sh.Name, sh.Path)
		}
	}
	main, err := os.ReadFile(MainConf)
	if err != nil {
		return err
	}
	tmpG, tmpS, tmpMain := GlobalFile+".new", SharesFile+".new", MainConf+".pibod-check"
	defer os.Remove(tmpMain)
	if err := os.WriteFile(tmpG, []byte(GenerateGlobal(s)), 0o644); err != nil {
		return err
	}
	if err := os.WriteFile(tmpS, []byte(GenerateShares(s)), 0o644); err != nil {
		os.Remove(tmpG)
		return err
	}
	check := strings.NewReplacer(GlobalFile, tmpG, SharesFile, tmpS).Replace(string(main))
	if err := os.WriteFile(tmpMain, []byte(check), 0o644); err != nil {
		return err
	}
	out, err := exec.CommandContext(ctx, "testparm", "-s", "--suppress-prompt", tmpMain).CombinedOutput()
	if err != nil || strings.Contains(string(out), "Unknown parameter") || strings.Contains(string(out), "ERROR") {
		os.Remove(tmpG)
		os.Remove(tmpS)
		return fmt.Errorf("testparm rejected the config, nothing applied: %s", strings.TrimSpace(string(out)))
	}
	if err := os.Rename(tmpG, GlobalFile); err != nil {
		return err
	}
	if err := os.Rename(tmpS, SharesFile); err != nil {
		return err
	}
	if !s.Enabled {
		return run(ctx, nil, "systemctl", "disable", "--now", "smbd")
	}
	if err := run(ctx, nil, "systemctl", "enable", "--now", "smbd"); err != nil {
		return err
	}
	return run(ctx, nil, "smbcontrol", "smbd", "reload-config")
}

func status(ctx context.Context) error {
	var st Status
	out, err := exec.CommandContext(ctx, "smbstatus", "-j").Output()
	if err == nil {
		st, err = ParseStatusJSON(out)
	}
	if err != nil { // older Samba or smbd stopped: fall back to the text table
		out, _ := exec.CommandContext(ctx, "smbstatus", "-b").Output()
		st = ParseStatusText(string(out))
	}
	return json.NewEncoder(os.Stdout).Encode(st)
}

// kill ends one client session: only an smbd child process, never the main daemon.
func kill(pidStr string) error {
	pid, err := strconv.Atoi(pidStr)
	if err != nil || pid <= 1 {
		return errors.New("invalid pid")
	}
	comm, err := os.ReadFile(fmt.Sprintf("/proc/%d/comm", pid))
	if err != nil || strings.TrimSpace(string(comm)) != "smbd" {
		return errors.New("not an smbd session")
	}
	stat, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return err
	}
	// field 4 is the parent pid; the main smbd is started by systemd (ppid 1)
	if f := strings.Fields(string(stat[strings.LastIndexByte(string(stat), ')')+1:])); len(f) < 2 || f[1] == "1" {
		return errors.New("refusing to stop the main smbd process")
	}
	p, err := os.FindProcess(pid)
	if err != nil {
		return err
	}
	return p.Signal(syscall.SIGTERM)
}
