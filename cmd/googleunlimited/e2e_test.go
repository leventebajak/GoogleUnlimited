package main

// End-to-end test: builds the real program (with -tags testfake, so uploads go
// to the fake uploader and nothing contacts Google), then runs it in a
// throwaway installation: background start, startup sync, live `status`, live
// pickup of a new file and a new folder, single-instance refusal, `stop`, and a
// restart that finds everything backed up.

import (
	"crypto/rand"
	"database/sql"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

type e2e struct {
	t    *testing.T
	bin  string
	home string
	env  []string
}

func (e *e2e) run(args ...string) string {
	e.t.Helper()
	cmd := exec.Command(e.bin, append([]string{"--home", e.home}, args...)...)
	cmd.Env = e.env
	out, _ := cmd.CombinedOutput()
	return string(out)
}

func (e *e2e) waitFor(what string, timeout time.Duration, cond func() bool) {
	e.t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(300 * time.Millisecond)
	}
	e.t.Fatalf("timed out waiting for %s\nstatus:\n%s\nlogs:\n%s", what, e.run("status"), e.run("logs", "-n", "40"))
}

func randomFile(t *testing.T, path string, size int, old bool) {
	t.Helper()
	os.MkdirAll(filepath.Dir(path), 0o755)
	b := make([]byte, size)
	rand.Read(b)
	if err := os.WriteFile(path, b, 0o644); err != nil {
		t.Fatal(err)
	}
	if old {
		ts := time.Now().Add(-10 * time.Minute)
		os.Chtimes(path, ts, ts)
	}
}

// fakeBinary builds the program with the fake uploader (or uses GU_E2E_BIN).
func fakeBinary(t *testing.T, dir string) string {
	t.Helper()
	if pre := os.Getenv("GU_E2E_BIN"); pre != "" {
		return pre // a binary built with -tags testfake (for running without a Go toolchain)
	}
	bin := filepath.Join(dir, "googleunlimited")
	if runtime.GOOS == "windows" {
		bin += ".exe"
	}
	build := exec.Command("go", "build", "-tags", "testfake", "-o", bin, ".")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	return bin
}

func TestEndToEnd(t *testing.T) {
	if testing.Short() {
		t.Skip("end-to-end test skipped in -short mode")
	}
	root := t.TempDir()
	bin := fakeBinary(t, root)
	home := filepath.Join(root, "install")
	media := filepath.Join(root, "media")
	os.MkdirAll(home, 0o755)
	e := &e2e{t: t, bin: bin, home: home, env: append(os.Environ(), "GU_FAKE_UPLOAD=1")}
	t.Cleanup(func() { e.run("stop") })

	// 8 files of 3 MB (the fake "sends" 4 MB/s per upload) and one Google already has
	for i := 1; i <= 8; i++ {
		dir := media
		if i%2 == 0 {
			dir = filepath.Join(media, "sub")
		}
		randomFile(t, filepath.Join(dir, "IMG_"+string(rune('0'+i))+".jpg"), 3<<20, true)
	}
	randomFile(t, filepath.Join(media, "known_photo.jpg"), 40_000, true)
	randomFile(t, filepath.Join(media, "notes.txt"), 100, true)
	// watch_dirs.txt first: without it the defaults (the real Pictures and
	// Downloads folders) would be watched, and `dirs add` keeps them in the list
	other := filepath.Join(root, "other")
	os.MkdirAll(other, 0o755)
	if err := os.WriteFile(filepath.Join(home, "watch_dirs.txt"), []byte("# test\n"+media+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if out := e.run("dirs", "add", other); !strings.Contains(out, "[OK] Added folder") {
		t.Fatalf("dirs add: %s", out)
	}
	if out := e.run("dirs", "list"); !strings.Contains(out, media) || !strings.Contains(out, other) || strings.Count(out, "] ") != 2 {
		t.Fatalf("dirs list: %s", out)
	}
	if out := e.run("dirs", "remove", "2"); !strings.Contains(out, "Removed folder") {
		t.Fatalf("dirs remove: %s", out)
	}

	// Startup sync in the background, with live status while it uploads
	if out := e.run("start"); !strings.Contains(out, "Watcher started in the background") {
		t.Fatalf("start: %s", out)
	}
	sawLive := false
	e.waitFor("startup sync", 60*time.Second, func() bool {
		s := e.run("status")
		if strings.Contains(s, "Upload progress") && strings.Contains(s, "-> IMG_") {
			sawLive = true
		}
		return strings.Contains(s, "Total Uploaded Files : 9") && strings.Contains(s, "watching for new files")
	})
	if !sawLive {
		t.Error("status never showed a running upload")
	}
	s := e.run("status")
	for _, want := range []string{"RUNNING", "8 uploaded, 1 already in library, 0 failed"} {
		if !strings.Contains(s, want) {
			t.Errorf("status lacks %q:\n%s", want, s)
		}
	}
	logs := e.run("logs")
	for _, want := range []string{"Startup sync: 8 uploaded (24.0 MB), 1 already in your library.", "ALREADY IN LIBRARY | known_photo.jpg"} {
		if !strings.Contains(logs, want) {
			t.Errorf("logs lack %q:\n%s", want, logs)
		}
	}

	// A second watcher for the same installation is refused
	if out := e.run("run"); !strings.Contains(out, "Another instance is already running") {
		t.Errorf("second instance: %s", out)
	}
	if out := e.run("start"); !strings.Contains(out, "already running") {
		t.Errorf("second start: %s", out)
	}

	// Live pickup: a new file, and a folder moved in with a file inside
	randomFile(t, filepath.Join(media, "new_clip.mp4"), 1<<20, false)
	staging := filepath.Join(root, "staging")
	randomFile(t, filepath.Join(staging, "deep", "moved.jpg"), 200_000, true)
	if err := os.Rename(staging, filepath.Join(media, "moved")); err != nil {
		t.Fatal(err)
	}
	e.waitFor("live uploads", 45*time.Second, func() bool {
		return strings.Contains(e.run("status"), "Total Uploaded Files : 11")
	})

	// Stop
	if out := e.run("stop"); !strings.Contains(out, "Stopped the watcher") {
		t.Fatalf("stop: %s", out)
	}
	if s := e.run("status"); !strings.Contains(s, "STOPPED") {
		t.Fatalf("after stop: %s", s)
	}
	if out := e.run("stop"); !strings.Contains(out, "No active watcher") {
		t.Errorf("second stop: %s", out)
	}
	if !strings.Contains(e.run("logs", "-n", "5"), "Watcher stopped cleanly.") {
		t.Error("watcher did not log a clean stop")
	}

	// The DB has ticks and hashes for every row, as the scripts expect
	db, err := sql.Open("sqlite", filepath.Join(home, "gphotos.db"))
	if err != nil {
		t.Fatal(err)
	}
	var missing int
	db.QueryRow(`SELECT COUNT(*) FROM uploads WHERE last_write_ticks IS NULL OR content_hash IS NULL OR file_size IS NULL`).Scan(&missing)
	db.Close()
	if missing != 0 {
		t.Errorf("%d upload rows lack ticks/hash/size", missing)
	}

	// Owner-only files on Unix
	if runtime.GOOS != "windows" {
		for _, f := range []string{"gphotos.db", "watcher_state.json", "watch_dirs.txt"} {
			if fi, err := os.Stat(filepath.Join(home, f)); err == nil && fi.Mode().Perm()&0o077 != 0 {
				t.Errorf("%s is readable by others: %v", f, fi.Mode().Perm())
			}
		}
	}

	// A foreground run finds everything backed up (ends when the test stops it)
	cmd := exec.Command(bin, "--home", home, "run")
	cmd.Env = e.env
	outFile := filepath.Join(root, "run.log")
	f, _ := os.Create(outFile)
	cmd.Stdout, cmd.Stderr = f, f
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	e.waitFor("second run reaches watching", 30*time.Second, func() bool {
		b, _ := os.ReadFile(outFile)
		return strings.Contains(string(b), "Real-time watcher active")
	})
	e.run("stop")
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case <-done:
	case <-time.After(15 * time.Second):
		cmd.Process.Kill()
		t.Fatal("foreground watcher did not stop")
	}
	f.Close()
	b, _ := os.ReadFile(outFile)
	out := string(b)
	for _, want := range []string{"Everything backed up - zero new files", "(0 hashed)", "Watcher stopped."} {
		if !strings.Contains(out, want) {
			t.Errorf("second run output lacks %q:\n%s", want, out)
		}
	}
}

// run --delete: files Google has are deleted locally once recorded, at startup
// and live; a failed upload is kept.
func TestEndToEndDelete(t *testing.T) {
	if testing.Short() {
		t.Skip("end-to-end test skipped in -short mode")
	}
	root := t.TempDir()
	bin := fakeBinary(t, root)
	home := filepath.Join(root, "install")
	media := filepath.Join(root, "media")
	os.MkdirAll(home, 0o755)
	e := &e2e{t: t, bin: bin, home: home, env: append(os.Environ(), "GU_FAKE_UPLOAD=1")}
	if err := os.WriteFile(filepath.Join(home, "watch_dirs.txt"), []byte(media+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	up := filepath.Join(media, "IMG_up.jpg")
	known := filepath.Join(media, "known_photo.jpg")
	refused := filepath.Join(media, "refuse_me.jpg")
	randomFile(t, up, 300_000, true)
	randomFile(t, known, 40_000, true)
	randomFile(t, refused, 40_000, true)

	cmd := exec.Command(bin, "--home", home, "run", "-d")
	cmd.Env = e.env
	outFile := filepath.Join(root, "run.log")
	f, _ := os.Create(outFile)
	cmd.Stdout, cmd.Stderr = f, f
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { e.run("stop"); cmd.Wait(); f.Close() })
	output := func() string { b, _ := os.ReadFile(outFile); return string(b) }
	e.waitFor("startup sync", 30*time.Second, func() bool {
		return strings.Contains(output(), "Real-time watcher active")
	})
	if !strings.Contains(output(), "Delete after upload is ON") {
		t.Errorf("banner does not say deletion is on:\n%s", output())
	}
	for _, p := range []string{up, known} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Errorf("%s was not deleted after upload (err=%v)", filepath.Base(p), err)
		}
	}
	if _, err := os.Stat(refused); err != nil {
		t.Errorf("refused file was deleted: %v", err)
	}

	live := filepath.Join(media, "live.jpg")
	randomFile(t, live, 100_000, false)
	e.waitFor("live file deleted", 30*time.Second, func() bool {
		_, err := os.Stat(live)
		return os.IsNotExist(err)
	})
	e.run("stop")
	cmd.Wait()

	logs := e.run("logs", "-n", "40")
	for _, n := range []string{"IMG_up.jpg", "known_photo.jpg", "live.jpg"} {
		if !strings.Contains(logs, "Deleted source after successful upload: "+n) {
			t.Errorf("no deletion log for %s:\n%s", n, logs)
		}
	}
	if s := e.run("status"); !strings.Contains(s, "Total Uploaded Files : 3") {
		t.Errorf("deleted files are not recorded:\n%s", s)
	}
}
