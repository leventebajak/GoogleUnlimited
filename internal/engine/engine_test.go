package engine

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"googleunlimited/internal/media"
	"googleunlimited/internal/state"
	"googleunlimited/internal/store"
	"googleunlimited/internal/ui"
	"googleunlimited/internal/uploader"
	"googleunlimited/internal/watch"
)

func init() {
	RetryFlush = 300 * time.Millisecond
	ReadyRecheck = 100 * time.Millisecond
	StateInterval = 100 * time.Millisecond
	watch.PollInterval = 200 * time.Millisecond
}

type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) { s.mu.Lock(); defer s.mu.Unlock(); return s.b.Write(p) }
func (s *syncBuf) String() string              { s.mu.Lock(); defer s.mu.Unlock(); return s.b.String() }

type harness struct {
	t      *testing.T
	home   string
	media  string
	db     *store.Store
	fake   *uploader.Fake
	out    *syncBuf
	cfg    Config
	eng    *Engine
	cancel context.CancelFunc
	done   chan struct{}
}

func newHarness(t *testing.T) *harness {
	home := t.TempDir()
	m := filepath.Join(home, "media")
	os.MkdirAll(m, 0o755)
	db, err := store.Open(filepath.Join(home, "gphotos.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return &harness{
		t: t, home: home, media: m, db: db,
		fake: &uploader.Fake{BytesPerSecond: 2 << 20, Pause: 50 * time.Millisecond},
		out:  &syncBuf{},
		cfg:  Config{Home: home, WatchDirs: []string{m}, Jobs: 3},
	}
}

// file writes a media file with an old timestamp (so it is ready at once).
func (h *harness) file(rel string, size int) string {
	p := filepath.Join(h.media, rel)
	os.MkdirAll(filepath.Dir(p), 0o755)
	b := make([]byte, size)
	for i := range b {
		b[i] = byte(i*31 + len(rel))
	}
	if err := os.WriteFile(p, b, 0o644); err != nil {
		h.t.Fatal(err)
	}
	old := time.Now().Add(-time.Hour)
	os.Chtimes(p, old, old)
	return p
}

func (h *harness) start() {
	h.eng = New(h.cfg, h.db, h.fake, ui.NewPlainConsole(h.out))
	ctx, cancel := context.WithCancel(context.Background())
	h.cancel = cancel
	h.done = make(chan struct{})
	go func() { h.eng.Run(ctx); close(h.done) }()
	// Also stop it when a test fails early, before restoring package settings
	done := h.done
	h.t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
		}
	})
}

func (h *harness) stop() {
	h.cancel()
	select {
	case <-h.done:
	case <-time.After(10 * time.Second):
		h.t.Fatal("engine did not stop")
	}
}

func (h *harness) waitFor(what string, cond func() bool) {
	h.t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	h.t.Fatalf("timed out waiting for %s\n--- output ---\n%s", what, h.out.String())
}

func (h *harness) phase() string {
	st, err := state.Read(state.Path(h.home))
	if err != nil {
		return ""
	}
	return st.Phase
}

func (h *harness) uploads() int { n, _ := h.db.CountUploads(); return n }

func TestStartupSyncParallelAndRecorded(t *testing.T) {
	h := newHarness(t)
	var paths []string
	for i := 0; i < 7; i++ {
		paths = append(paths, h.file(filepath.Join("sub", "IMG_"+string(rune('a'+i))+".jpg"), 300_000))
	}
	h.file("notes.txt", 100)
	h.start()
	h.waitFor("watching phase", func() bool { return h.phase() == "watching" })
	h.stop()

	if n := h.uploads(); n != 7 {
		t.Fatalf("uploads = %d", n)
	}
	if m := h.fake.MaxActive.Load(); m > 3 || m < 2 {
		t.Errorf("max concurrent uploads = %d, want 2..3", m)
	}
	for _, p := range paths {
		u, found, _ := h.db.ByPath(p)
		fi, _ := os.Stat(p)
		want, _ := media.HashFile(p)
		if !found || u.Ticks != media.Ticks(fi.ModTime()) || u.Hash != want || u.Size != 300_000 || u.MediaKey == "" {
			t.Errorf("record %+v", u)
		}
	}
	st := h.eng.Stats()
	if st.Uploaded != 7 || st.Failed != 0 {
		t.Errorf("stats %+v", st)
	}
	out := h.out.String()
	if !strings.Contains(out, "Startup sync complete: 7 uploaded") {
		t.Errorf("summary missing:\n%s", out)
	}
	if h.phase() != "stopped" {
		t.Errorf("final phase %q", h.phase())
	}

	// Second run: everything known, nothing uploaded or hashed
	before := len(h.fake.Uploaded)
	h.out = &syncBuf{}
	h.start()
	h.waitFor("watching phase", func() bool { return h.phase() == "watching" })
	h.stop()
	if len(h.fake.Uploaded) != before {
		t.Fatal("second run uploaded again")
	}
	if !strings.Contains(h.out.String(), "Everything backed up - zero new files") || !strings.Contains(h.out.String(), "(0 hashed)") {
		t.Fatalf("second run output:\n%s", h.out.String())
	}
}

func TestAlreadyInLibraryRefusedAndFlaky(t *testing.T) {
	h := newHarness(t)
	known := h.file("known_photo.jpg", 50_000)
	refused := h.file("refuse_me.mov", 50_000)
	flaky := h.file("flaky.jpg", 50_000)
	h.start()
	h.waitFor("flaky file uploaded on retry", func() bool { return h.db.HasPath(flaky) })
	h.stop()

	if !h.db.HasPath(known) {
		t.Error("already-in-library file not recorded")
	}
	if h.db.HasPath(refused) {
		t.Error("refused file recorded as uploaded")
	}
	fi, _ := os.Stat(refused)
	if !h.db.IsFailed(refused, fi.Size(), media.Ticks(fi.ModTime())) {
		t.Error("refused file not in failed_uploads")
	}
	if h.fake.Attempts(refused) != 1 {
		t.Errorf("refused file tried %d times", h.fake.Attempts(refused))
	}
	if h.fake.Attempts(flaky) != 2 {
		t.Errorf("flaky tried %d times", h.fake.Attempts(flaky))
	}
	out := h.out.String()
	for _, want := range []string{"ALREADY IN LIBRARY | known_photo.jpg", "SKIPPED by gotohp: refuse_me.mov", "FAILED upload (attempt 1/3) - queued for retry: flaky.jpg"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in output:\n%s", want, out)
		}
	}

	// The permanently failed file is skipped by the next scan until it changes
	h.out = &syncBuf{}
	h.start()
	h.waitFor("watching", func() bool { return h.phase() == "watching" })
	h.stop()
	if h.fake.Attempts(refused) != 1 || !strings.Contains(h.out.String(), "1 skipped after earlier permanent failures") {
		t.Fatalf("refused file retried:\n%s", h.out.String())
	}
}

func TestGivesUpAfterThreeFailures(t *testing.T) {
	h := newHarness(t)
	bad := h.file("always_fail.jpg", 20_000)
	h.start()
	h.waitFor("third attempt recorded as failed", func() bool {
		fi, _ := os.Stat(bad)
		return h.db.IsFailed(bad, fi.Size(), media.Ticks(fi.ModTime()))
	})
	time.Sleep(2 * RetryFlush)
	h.stop()
	if n := h.fake.Attempts(bad); n != 3 {
		t.Fatalf("attempts = %d, want 3", n)
	}
	if r, _ := h.db.Retries(); len(r) != 0 {
		t.Fatalf("still in retry queue: %+v", r)
	}
	if !strings.Contains(h.out.String(), "GAVE UP after 3 upload attempts: always_fail.jpg") {
		t.Fatal(h.out.String())
	}
}

func TestLiveFileAndNewFolder(t *testing.T) {
	h := newHarness(t)
	h.start()
	h.waitFor("watching", func() bool { return h.phase() == "watching" })
	p := h.file("live.jpg", 40_000)
	h.waitFor("live file uploaded", func() bool { return h.db.HasPath(p) })

	// A folder moved in with files already inside
	staging := filepath.Join(h.home, "staging")
	os.MkdirAll(filepath.Join(staging, "deep"), 0o755)
	q := filepath.Join(staging, "deep", "moved.jpg")
	os.WriteFile(q, bytes.Repeat([]byte{7}, 30_000), 0o644)
	old := time.Now().Add(-time.Hour)
	os.Chtimes(q, old, old)
	if err := os.Rename(staging, filepath.Join(h.media, "moved")); err != nil {
		t.Fatal(err)
	}
	moved := filepath.Join(h.media, "moved", "deep", "moved.jpg")
	h.waitFor("file in moved-in folder uploaded", func() bool { return h.db.HasPath(moved) })
	h.stop()
}

func TestFileStillBeingWrittenDoesNotBlockOthers(t *testing.T) {
	h := newHarness(t)
	oldTimeout, oldFlush := ReadyTimeout, RetryFlush
	ReadyTimeout = 1500 * time.Millisecond
	// Keep the recording in the retry queue until the test has checked it
	RetryFlush = time.Hour
	// Registered before h.start's cleanup, so it runs after the engine stopped
	t.Cleanup(func() { ReadyTimeout, RetryFlush = oldTimeout, oldFlush })

	h.start()
	h.waitFor("watching", func() bool { return h.phase() == "watching" })
	// A "recording" that keeps growing
	rec := filepath.Join(h.media, "recording.mp4")
	f, err := os.Create(rec)
	if err != nil {
		t.Fatal(err)
	}
	stopWriting := make(chan struct{})
	go func() {
		// Much faster than ReadyRecheck: every probe must see a new size. (On Linux
		// the writer check skips this process, so the size is the only signal here.)
		tk := time.NewTicker(10 * time.Millisecond)
		defer tk.Stop()
		for {
			select {
			case <-stopWriting:
				return
			case <-tk.C:
				f.Write(make([]byte, 1000))
			}
		}
	}()
	other := h.file("other.jpg", 20_000)
	h.waitFor("other file uploaded while the recording grows", func() bool { return h.db.HasPath(other) })
	h.waitFor("recording moved to the retry queue", func() bool {
		r, _ := h.db.Retries()
		return len(r) == 1
	})
	close(stopWriting)
	f.Close()
	if h.db.HasPath(rec) {
		t.Fatal("growing file was uploaded")
	}
	if !strings.Contains(h.out.String(), "File still downloading or locked (recording.mp4)") {
		t.Fatal(h.out.String())
	}
	h.stop()
}

func TestDeleteFromHostAndJFIF(t *testing.T) {
	h := newHarness(t)
	h.cfg.DeleteFromHost = true
	p := h.file("delete_me.jpg", 30_000)
	j := h.file("old_format.jfif", 30_000)
	h.start()
	h.waitFor("both recorded", func() bool { return h.db.HasPath(p) && h.db.HasPath(j) })
	h.waitFor("source deleted", func() bool { _, err := os.Stat(p); return os.IsNotExist(err) })
	h.stop()
	if _, err := os.Stat(j); !os.IsNotExist(err) {
		t.Error("jfif source not deleted")
	}
	sawJpgCopy := false
	for _, u := range h.fake.Uploaded {
		if strings.HasSuffix(u, "old_format.jpg") && !strings.HasPrefix(u, h.media) {
			sawJpgCopy = true
			if _, err := os.Stat(filepath.Dir(u)); !os.IsNotExist(err) {
				t.Error("temporary copy folder not removed")
			}
		}
	}
	if !sawJpgCopy {
		t.Errorf("jfif not uploaded as a .jpg copy: %v", h.fake.Uploaded)
	}
}

func TestAlbum(t *testing.T) {
	h := newHarness(t)
	h.cfg.Album = "Holiday"
	h.file("a.jpg", 20_000)
	h.file("b.jpg", 20_000)
	h.start()
	h.waitFor("watching", func() bool { return h.phase() == "watching" })
	h.stop()
	k, ok := h.db.AlbumKey("Holiday")
	if !ok || len(h.fake.Albums[k]) != 2 || len(h.fake.Albums) != 1 {
		t.Fatalf("album key %q ok=%v albums=%v", k, ok, h.fake.Albums)
	}
}

func TestForceResyncUploadsKnownFiles(t *testing.T) {
	h := newHarness(t)
	p := h.file("a.jpg", 20_000)
	fi, _ := os.Stat(p)
	h.db.SaveUpload(store.Upload{Path: p, FileName: "a.jpg", Size: fi.Size(), Ticks: media.Ticks(fi.ModTime())})
	h.cfg.Force = true
	h.start()
	h.waitFor("watching", func() bool { return h.phase() == "watching" })
	h.stop()
	if h.fake.Attempts(p) != 1 {
		t.Fatal("force resync did not upload the known file")
	}
}

func TestStopCancelsRunningUpload(t *testing.T) {
	h := newHarness(t)
	h.fake.BytesPerSecond = 50_000 // 4 MB takes ~80 s
	big := h.file("big.mp4", 4<<20)
	h.start()
	h.waitFor("upload running", func() bool { return h.fake.Active.Load() == 1 })
	t0 := time.Now()
	h.stop()
	if time.Since(t0) > 5*time.Second {
		t.Fatal("stop waited for the upload")
	}
	if h.db.HasPath(big) || h.fake.Active.Load() != 0 {
		t.Fatal("upload not cancelled")
	}
	if runtime.GOOS != "windows" {
		return
	}
}

// A folder event for a file that is already backed up and unchanged must not be
// reported as "skipped" in the summary (CI on Windows and macOS saw such events).
func TestEventForRecordedFileIsNotCountedAsSkipped(t *testing.T) {
	h := newHarness(t)
	known := h.file("known.jpg", 30_000)
	fi, _ := os.Stat(known)
	hash, _ := media.HashFile(known)
	if err := h.db.SaveUpload(store.Upload{Path: known, MediaKey: "k", FileName: "known.jpg", Size: fi.Size(), Hash: hash, Ticks: media.Ticks(fi.ModTime())}); err != nil {
		t.Fatal(err)
	}
	gone := filepath.Join(h.media, "vanished.jpg")
	e := New(h.cfg, h.db, h.fake, ui.NewPlainConsole(h.out))
	e.request(known, false) // live event
	e.request(known, true)  // stale scan result
	e.request(gone, false)  // file that disappeared: a real skip
	e.fill()
	if e.stats.QueuedFiles != 1 || e.stats.QueuedBytes != 0 {
		t.Fatalf("queued %d files / %d bytes, want 1 / 0", e.stats.QueuedFiles, e.stats.QueuedBytes)
	}
	if got := summaryParts(e.stats); !strings.Contains(got, "1 skipped") {
		t.Errorf("summary %q", got)
	}
	if len(e.jobs) != 0 {
		t.Error("an upload was started for a recorded file")
	}
}
