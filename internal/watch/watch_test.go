package watch

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func expectEvent(t *testing.T, w *Watcher, want func(string) bool, what string) {
	t.Helper()
	deadline := time.After(10 * time.Second)
	for {
		select {
		case p := <-w.Events:
			if want(p) {
				return
			}
		case <-deadline:
			t.Fatalf("no event for %s", what)
		}
	}
}

func run(t *testing.T, poll bool) {
	root := t.TempDir()
	existing := filepath.Join(root, "existing")
	os.MkdirAll(existing, 0o755)
	old := ForcePolling
	ForcePolling = poll
	PollInterval = 200 * time.Millisecond
	defer func() { ForcePolling = old }()

	ctx, cancel := context.WithCancel(context.Background())
	w := Start(ctx, []string{root}, func(l, m string) { t.Log(l, m) })
	time.Sleep(300 * time.Millisecond)

	f := filepath.Join(root, "a.jpg")
	os.WriteFile(f, []byte("x"), 0o644)
	expectEvent(t, w, func(p string) bool { return p == f }, "new file")

	g := filepath.Join(existing, "b.jpg")
	os.WriteFile(g, []byte("x"), 0o644)
	expectEvent(t, w, func(p string) bool { return p == g }, "file in existing subfolder")

	// A new folder: either the folder or the file inside is reported
	nd := filepath.Join(root, "new")
	os.MkdirAll(nd, 0o755)
	h := filepath.Join(nd, "c.jpg")
	os.WriteFile(h, []byte("x"), 0o644)
	expectEvent(t, w, func(p string) bool { return p == nd || p == h }, "new folder")

	// And files added to the new folder later are seen too
	time.Sleep(500 * time.Millisecond)
	k := filepath.Join(nd, "d.jpg")
	os.WriteFile(k, []byte("x"), 0o644)
	expectEvent(t, w, func(p string) bool { return strings.HasSuffix(p, "d.jpg") }, "file in new folder")

	cancel()
	done := make(chan struct{})
	go func() { w.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("watcher did not stop")
	}
}

func TestNativeWatcher(t *testing.T)  { run(t, false) }
func TestPollingWatcher(t *testing.T) { run(t, true) }
