//go:build !windows

package instance

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

func lockFile(f *os.File) error   { return syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) }
func unlockFile(f *os.File) error { return syscall.Flock(int(f.Fd()), syscall.LOCK_UN) }

func holdLegacy(string) (func(), error) { return func() {}, nil }

// legacyRunning reports a running google-unlimited.sh watcher of this install
// (it records its PID in .watcher.pid).
func legacyRunning(home string) string {
	b, err := os.ReadFile(filepath.Join(home, ".watcher.pid"))
	if err != nil {
		return ""
	}
	pid, _ := strconv.Atoi(strings.TrimSpace(string(b)))
	if pid <= 0 || syscall.Kill(pid, 0) != nil {
		return ""
	}
	cmd := processCommand(pid)
	if !strings.Contains(cmd, "google-unlimited") {
		return ""
	}
	return "the old google-unlimited.sh watcher is running here (PID " + strconv.Itoa(pid) + "); stop it first with: ./google-unlimited.sh stop"
}

func processCommand(pid int) string {
	if b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/cmdline"); err == nil {
		return strings.ReplaceAll(string(b), "\x00", " ")
	}
	out, _ := execOutput("ps", "-p", strconv.Itoa(pid), "-o", "command=")
	return out
}

func requestStop(_ string, pid int) error {
	if pid <= 0 {
		return nil
	}
	return syscall.Kill(pid, syscall.SIGTERM)
}

func kill(pid int) error { return syscall.Kill(pid, syscall.SIGKILL) }

func stopRequests(parent context.Context, _ string) context.Context { return parent }

func execOutput(name string, args ...string) (string, error) {
	b, err := exec.Command(name, args...).Output()
	return string(b), err
}
