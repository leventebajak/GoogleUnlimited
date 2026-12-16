// Package instance keeps one watcher per installation and lets `stop` end it.
//
// The watcher holds an OS lock on .watcher.lock in the install folder (released
// automatically if the process dies) and writes its PID into it. On Windows it
// also holds the named mutex the PowerShell watcher used, so the old and the new
// watcher can never run on the same folder at the same time, and it waits on a
// named event that `stop` sets. On Unix `stop` sends SIGTERM.
package instance

import (
	"context"
	"errors"
	"os"
	"strconv"
	"strings"
	"time"
)

// ErrRunning means another watcher of this installation is running.
var ErrRunning = errors.New("another watcher is already running for this installation")

// Lock is a held single-instance lock.
type Lock struct {
	f       *os.File
	release func()
}

// Acquire takes the lock for the installation in home (lockPath is its
// .watcher.lock). It fails with ErrRunning if a watcher already holds it, or
// with a descriptive error if an old script watcher is running there.
func Acquire(home, lockPath string) (*Lock, error) {
	if msg := legacyRunning(home); msg != "" {
		return nil, errors.New(msg)
	}
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := lockFile(f); err != nil {
		f.Close()
		return nil, ErrRunning
	}
	release, err := holdLegacy(home)
	if err != nil {
		unlockFile(f)
		f.Close()
		return nil, err
	}
	f.Truncate(0)
	f.WriteAt([]byte(strconv.Itoa(os.Getpid())+"\n"), 0)
	f.Sync()
	return &Lock{f: f, release: release}, nil
}

// Release frees the lock.
func (l *Lock) Release() {
	if l == nil || l.f == nil {
		return
	}
	l.f.Truncate(0)
	unlockFile(l.f)
	l.f.Close()
	l.f = nil
	if l.release != nil {
		l.release()
	}
}

// Running returns the PID of the watcher holding the lock, or 0.
func Running(lockPath string) int {
	f, err := os.OpenFile(lockPath, os.O_RDWR, 0)
	if err != nil {
		return 0
	}
	defer f.Close()
	if err := lockFile(f); err == nil {
		unlockFile(f) // nobody holds it
		return 0
	}
	b := make([]byte, 32)
	n, _ := f.ReadAt(b, 0)
	pid, _ := strconv.Atoi(strings.TrimSpace(string(b[:n])))
	if pid == 0 {
		pid = -1 // held, PID unknown
	}
	return pid
}

// Stop asks the running watcher to stop and waits up to timeout for it to exit,
// then ends it forcibly. It returns the PID stopped, or 0 if none was running.
func Stop(home, lockPath string, timeout time.Duration) (int, error) {
	pid := Running(lockPath)
	if pid == 0 {
		return 0, nil
	}
	if err := requestStop(home, pid); err != nil {
		return pid, err
	}
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if Running(lockPath) == 0 {
			return pid, nil
		}
		time.Sleep(100 * time.Millisecond)
	}
	if pid > 0 {
		if err := kill(pid); err != nil {
			return pid, err
		}
	}
	for i := 0; i < 30 && Running(lockPath) != 0; i++ {
		time.Sleep(100 * time.Millisecond)
	}
	return pid, nil
}

// StopRequests returns a context cancelled when `stop` asks this watcher to
// stop (Windows); on Unix SIGTERM is handled by the caller.
func StopRequests(parent context.Context, home string) context.Context {
	return stopRequests(parent, home)
}
