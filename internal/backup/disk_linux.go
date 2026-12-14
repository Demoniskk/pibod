package backup

import (
	"fmt"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

// sameDisk reports whether target lives on the same physical disk as any of the sources.
func sameDisk(target string, sources []string) bool {
	t := diskOf(target)
	if t == "" {
		return false
	}
	for _, s := range sources {
		if diskOf(s) == t {
			return true
		}
	}
	return false
}

// diskOf maps a path to its whole-disk name (sda1 -> sda) via /sys/dev/block.
func diskOf(p string) string {
	for ; p != "/" && p != "."; p = filepath.Dir(p) {
		var st unix.Stat_t
		if unix.Stat(p, &st) != nil {
			continue // not created yet: look at the parent
		}
		real, err := filepath.EvalSymlinks(fmt.Sprintf("/sys/dev/block/%d:%d", unix.Major(st.Dev), unix.Minor(st.Dev)))
		if err != nil {
			return ""
		}
		if parent := filepath.Dir(real); filepath.Base(parent) != "block" {
			if _, err := os.Stat(filepath.Join(parent, "dev")); err == nil {
				return filepath.Base(parent) // partition: parent is the disk
			}
		}
		return filepath.Base(real)
	}
	return ""
}
