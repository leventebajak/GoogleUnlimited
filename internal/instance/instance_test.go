package instance

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestSingleInstance(t *testing.T) {
	home := t.TempDir()
	lock := filepath.Join(home, ".watcher.lock")
	if Running(lock) != 0 {
		t.Fatal("running before acquire")
	}
	l, err := Acquire(home, lock)
	if err != nil {
		t.Fatal(err)
	}
	if pid := Running(lock); pid != os.Getpid() {
		t.Fatalf("Running = %d, want %d", pid, os.Getpid())
	}
	if _, err := Acquire(home, lock); err == nil {
		t.Fatal("second acquire succeeded")
	}
	l.Release()
	if Running(lock) != 0 {
		t.Fatal("still running after release")
	}
	l2, err := Acquire(home, lock)
	if err != nil {
		t.Fatalf("re-acquire: %v", err)
	}
	l2.Release()
}

func TestStopRequestCancels(t *testing.T) {
	home := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sctx := StopRequests(ctx, home)
	// On Unix requestStop would SIGTERM ourselves: only exercise it on Windows
	if sctx == ctx {
		t.Skip("stop requests are signals on this OS")
	}
	if err := requestStop(home, os.Getpid()); err != nil {
		t.Fatal(err)
	}
	select {
	case <-sctx.Done():
	case <-time.After(3 * time.Second):
		t.Fatal("stop request did not cancel")
	}
}
