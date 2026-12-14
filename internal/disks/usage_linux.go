package disks

import "syscall"

func statfs(path string) *Usage {
	var s syscall.Statfs_t
	if err := syscall.Statfs(path, &s); err != nil {
		return nil
	}
	bs := uint64(s.Bsize)
	return &Usage{Total: s.Blocks * bs, Used: (s.Blocks - s.Bfree) * bs, Free: s.Bavail * bs}
}
