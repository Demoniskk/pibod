package disks

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// Root-side disk operations, run as `pibod helper disk-*` via sudo. Every input is validated here
// and the boot disk is re-checked here, so a compromised or buggy server cannot get around it.

var (
	reUUID    = regexp.MustCompile(`^[0-9A-Fa-f]{4}-[0-9A-Fa-f]{4}$|^[0-9A-Fa-f-]{8,36}$`)
	reName    = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]{0,31}$`)
	reDisk    = regexp.MustCompile(`^(sd[a-z]{1,2}|nvme[0-9]+n[0-9]+|mmcblk[0-9]+)$`)
	reLabel   = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,16}$`)
	FstabPath = "/etc/fstab"
)

const MountBase = "/mnt"

func ValidUUID(s string) bool  { return reUUID.MatchString(s) }
func ValidName(s string) bool  { return reName.MatchString(s) }
func ValidDisk(s string) bool  { return reDisk.MatchString(s) }
func ValidLabel(s string) bool { return reLabel.MatchString(s) }

// RunHelper dispatches `pibod helper disk-...` subcommands.
func RunHelper(args []string) error {
	if len(args) == 0 {
		return errors.New("missing subcommand")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()
	switch cmd, a := args[0], args[1:]; {
	case cmd == "disk-mount" && (len(a) == 2 || len(a) == 3 && a[2] == "--persist"):
		return mount(ctx, a[0], a[1], len(a) == 3)
	case cmd == "disk-unmount" && (len(a) == 1 || len(a) == 2 && a[1] == "--forget"):
		return unmount(ctx, a[0], len(a) == 2)
	case cmd == "disk-format" && len(a) == 2:
		return format(ctx, a[0], a[1])
	}
	return fmt.Errorf("unknown or malformed helper command: %q", args)
}

func run(ctx context.Context, name string, args ...string) error {
	out, err := exec.CommandContext(ctx, name, args...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("%s: %v: %s", name, err, strings.TrimSpace(string(out)))
	}
	return nil
}

func mount(ctx context.Context, uuid, name string, persist bool) error {
	if !ValidUUID(uuid) || !ValidName(name) {
		return errors.New("invalid uuid or mount name")
	}
	devs, err := lsblk(ctx)
	if err != nil {
		return err
	}
	d, ok := FindUUID(devs, uuid)
	switch {
	case !ok:
		return fmt.Errorf("no filesystem with UUID %s", uuid)
	case d.Boot:
		return errors.New("refusing: this is the boot device")
	case d.Mountpoint != "":
		return fmt.Errorf("already mounted at %s", d.Mountpoint)
	case d.FSType == "" || d.FSType == "swap":
		return errors.New("no mountable filesystem")
	}
	mp := filepath.Join(MountBase, name)
	if entries, err := os.ReadDir(mp); err == nil && len(entries) > 0 {
		return fmt.Errorf("%s is not empty; mounting there would hide its files", mp)
	}
	if err := os.MkdirAll(mp, 0o755); err != nil {
		return err
	}
	if persist {
		if err := fstabEdit(ctx, func(lines []string) []string {
			return append(withoutUUID(lines, uuid), FstabLine(uuid, mp, d.FSType))
		}); err != nil {
			return err
		}
		return run(ctx, "mount", mp)
	}
	return run(ctx, "mount", "-o", mountOpts(d.FSType), "UUID="+uuid, mp)
}

func unmount(ctx context.Context, uuid string, forget bool) error {
	if !ValidUUID(uuid) {
		return errors.New("invalid uuid")
	}
	devs, err := lsblk(ctx)
	if err != nil {
		return err
	}
	d, ok := FindUUID(devs, uuid)
	if !ok {
		return fmt.Errorf("no filesystem with UUID %s", uuid)
	}
	if d.Boot {
		return errors.New("refusing: this is the boot device")
	}
	if d.Mountpoint != "" {
		if !strings.HasPrefix(d.Mountpoint, MountBase+"/") {
			return fmt.Errorf("refusing: %s is not under %s", d.Mountpoint, MountBase)
		}
		if err := run(ctx, "umount", d.Mountpoint); err != nil {
			return err
		}
	}
	if forget {
		return fstabEdit(ctx, func(lines []string) []string { return withoutUUID(lines, uuid) })
	}
	return nil
}

// format wipes a whole disk and creates one GPT partition with ext4. The server has already
// required typed confirmation; this re-checks boot and mount state.
func format(ctx context.Context, disk, label string) error {
	if !ValidDisk(disk) || !ValidLabel(label) {
		return errors.New("invalid disk or label")
	}
	devs, err := lsblk(ctx)
	if err != nil {
		return err
	}
	d, ok := Find(devs, disk)
	if !ok || d.Type != "disk" {
		return fmt.Errorf("no disk named %s", disk)
	}
	if d.Boot {
		return errors.New("refusing: this is the boot device")
	}
	if mp := anyMount(d); mp != "" {
		return fmt.Errorf("refusing: %s is mounted at %s; unmount it first", disk, mp)
	}
	dev := "/dev/" + disk
	fmt.Fprintf(os.Stderr, "pibod-helper: formatting %s (%s %s) as ext4 label=%s\n", dev, d.Model, d.Serial, label)
	if err := run(ctx, "wipefs", "-a", dev); err != nil {
		return err
	}
	sf := exec.CommandContext(ctx, "sfdisk", "--quiet", dev)
	sf.Stdin = strings.NewReader("label: gpt\n,,L\n")
	if out, err := sf.CombinedOutput(); err != nil {
		return fmt.Errorf("sfdisk: %v: %s", err, out)
	}
	run(ctx, "udevadm", "settle")
	part := dev + "1"
	if strings.HasPrefix(disk, "nvme") || strings.HasPrefix(disk, "mmcblk") {
		part = dev + "p1"
	}
	return run(ctx, "mkfs.ext4", "-F", "-L", label, part)
}

func anyMount(d Device) string {
	if d.Mountpoint != "" {
		return d.Mountpoint
	}
	for _, c := range d.Children {
		if mp := anyMount(c); mp != "" {
			return mp
		}
	}
	return ""
}

func mountOpts(fstype string) string {
	switch fstype {
	case "vfat", "exfat", "ntfs", "ntfs3":
		// no Unix permissions on these: give files to the share user so SMB and the file browser can write
		return "noatime,uid=pibod-share,gid=pibod-share,umask=002"
	}
	return "noatime"
}

// FstabLine always uses UUID= and nofail so a missing disk never blocks boot.
func FstabLine(uuid, mp, fstype string) string {
	pass := "0"
	if fstype == "ext4" || fstype == "ext3" || fstype == "ext2" {
		pass = "2"
	}
	return fmt.Sprintf("UUID=%s %s %s %s,nofail 0 %s", uuid, mp, fstype, mountOpts(fstype), pass)
}

func withoutUUID(lines []string, uuid string) []string {
	out := lines[:0:0]
	for _, l := range lines {
		if f := strings.Fields(l); len(f) > 0 && strings.EqualFold(f[0], "UUID="+uuid) {
			continue
		}
		out = append(out, l)
	}
	return out
}

// fstabEdit backs up fstab, writes the edited version atomically, validates it with
// `findmnt --verify`, and restores the backup if validation fails.
func fstabEdit(ctx context.Context, edit func([]string) []string) error {
	orig, err := os.ReadFile(FstabPath)
	if err != nil {
		return err
	}
	backup := FstabPath + ".pibod-" + time.Now().Format("20060102-150405")
	if err := os.WriteFile(backup, orig, 0o644); err != nil {
		return err
	}
	lines := edit(strings.Split(strings.TrimRight(string(orig), "\n"), "\n"))
	if err := writeAtomic(FstabPath, []byte(strings.Join(lines, "\n")+"\n")); err != nil {
		return err
	}
	if err := run(ctx, "findmnt", "--verify", "--tab-file", FstabPath); err != nil {
		if rerr := writeAtomic(FstabPath, orig); rerr != nil {
			return fmt.Errorf("fstab invalid (%v) and restore failed (%v); backup at %s", err, rerr, backup)
		}
		return fmt.Errorf("fstab change rejected, original restored: %w", err)
	}
	run(ctx, "systemctl", "daemon-reload")
	return nil
}

func writeAtomic(path string, b []byte) error {
	tmp := path + ".pibod-tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
