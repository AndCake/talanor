//go:build !windows

package server

import "syscall"

// diskFree returns the free space available to unprivileged users.
func diskFree(dir string) int64 {
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err != nil {
		return 0
	}
	return int64(st.Bavail) * int64(st.Bsize)
}

// diskSpace returns the free space available to unprivileged users and the
// size of the file system, as `df` counts it (reserved blocks excluded).
func diskSpace(dir string) (free, total int64) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err != nil {
		return 0, 0
	}
	bs := int64(st.Bsize)
	free = int64(st.Bavail) * bs
	used := (int64(st.Blocks) - int64(st.Bfree)) * bs
	return free, used + free
}
