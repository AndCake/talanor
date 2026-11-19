//go:build !windows

package main

import (
	"os"
	"strings"
	"syscall"
)

// restartSelf replaces the process with a fresh start of the program (same
// process id, so service managers keep tracking it).
func restartSelf() error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	exe = strings.TrimSuffix(exe, " (deleted)") // the binary was replaced by an update
	return syscall.Exec(exe, os.Args, os.Environ())
}
