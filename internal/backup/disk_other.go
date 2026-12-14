//go:build !linux

package backup

func sameDisk(string, []string) bool { return false }
