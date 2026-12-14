//go:build !linux

package disks

// statfs is Linux-only; other platforms (dev machines) only need to compile.
func statfs(string) *Usage { return nil }
