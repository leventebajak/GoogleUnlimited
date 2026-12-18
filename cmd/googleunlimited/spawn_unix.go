//go:build !windows

package main

import (
	"os/exec"
	"syscall"
)

// spawnDetached starts the program in a new session, detached from this terminal.
func spawnDetached(exe string, args []string, dir string) error {
	cmd := exec.Command(exe, args...)
	cmd.Dir = dir
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return err
	}
	return cmd.Process.Release()
}
