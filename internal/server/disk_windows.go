//go:build windows

package server

import "golang.org/x/sys/windows"

// diskFree returns the free space available to the current user.
func diskFree(dir string) int64 {
	p, err := windows.UTF16PtrFromString(dir)
	if err != nil {
		return 0
	}
	var free, total, totalFree uint64
	if err := windows.GetDiskFreeSpaceEx(p, &free, &total, &totalFree); err != nil {
		return 0
	}
	return int64(free)
}

// diskSpace returns the free space available to the current user and the
// size of the volume.
func diskSpace(dir string) (free, total int64) {
	p, err := windows.UTF16PtrFromString(dir)
	if err != nil {
		return 0, 0
	}
	var f, t, tf uint64
	if err := windows.GetDiskFreeSpaceEx(p, &f, &t, &tf); err != nil {
		return 0, 0
	}
	return int64(f), int64(t)
}
