package scan

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"testing"
	"time"

	"googleunlimited/internal/dedup"
	"googleunlimited/internal/media"
	"googleunlimited/internal/store"
)

func setup(t *testing.T) (string, *store.Store, *dedup.Checker) {
	dir := t.TempDir()
	db, err := store.Open(filepath.Join(dir, "gphotos.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return dir, db, dedup.NewChecker(db)
}

func write(t *testing.T, p, content string) {
	os.MkdirAll(filepath.Dir(p), 0o755)
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-time.Hour)
	os.Chtimes(p, old, old)
}

func collect(s *Scanner, dirs []string) ([]string, Summary) {
	out := make(chan dedup.Decision)
	var got []string
	done := make(chan struct{})
	go func() {
		for d := range out {
			got = append(got, d.Path)
		}
		close(done)
	}()
	sum := s.Run(context.Background(), dirs, out)
	close(out)
	<-done
	sort.Strings(got)
	return got, sum
}

func TestRoots(t *testing.T) {
	d := t.TempDir()
	a := filepath.Join(d, "a")
	ab := filepath.Join(d, "a", "b")
	abc := filepath.Join(d, "abc")
	for _, x := range []string{ab, abc} {
		os.MkdirAll(x, 0o755)
	}
	got := Roots([]string{ab, a, abc, filepath.Join(d, "missing"), a})
	if len(got) != 2 || got[0] != a || got[1] != abc {
		t.Fatalf("%v", got)
	}
}

func TestScanFindsNewSkipsKnown(t *testing.T) {
	dir, db, chk := setup(t)
	m := filepath.Join(dir, "media")
	write(t, filepath.Join(m, "a.jpg"), "aaa")
	write(t, filepath.Join(m, "sub", "deep", "b.MP4"), "bbb")
	write(t, filepath.Join(m, "notes.txt"), "x")
	write(t, filepath.Join(m, "icon.svg"), "x")
	write(t, filepath.Join(m, "Modules", "c.jpg"), "x")
	write(t, filepath.Join(m, "known.jpg"), "known")

	fi, _ := os.Stat(filepath.Join(m, "known.jpg"))
	db.SaveUpload(store.Upload{Path: filepath.Join(m, "known.jpg"), FileName: "known.jpg", Size: 5, Ticks: media.Ticks(fi.ModTime()), Hash: "x"})

	s := &Scanner{Checker: chk, Threads: 4}
	got, sum := collect(s, []string{m})
	want := []string{filepath.Join(m, "a.jpg"), filepath.Join(m, "sub", "deep", "b.MP4")}
	if len(got) != 2 || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("got %v", got)
	}
	if sum.Media != 3 || sum.New != 2 || sum.Hashed != 0 {
		t.Fatalf("summary %+v", sum)
	}

	s.Force = true
	got, _ = collect(s, []string{m})
	if len(got) != 3 {
		t.Fatalf("force: %v", got)
	}
}

func TestScanRecordsTouchesAndDualBoot(t *testing.T) {
	dir, db, chk := setup(t)
	m := filepath.Join(dir, "media")
	p := filepath.Join(m, "touched.jpg")
	write(t, p, "same")
	h, _ := media.HashFile(p)
	db.SaveUpload(store.Upload{Path: p, FileName: "touched.jpg", Size: 4, Hash: h, Ticks: 1})
	// Uploaded from "the other OS" under another path
	db.SaveUpload(store.Upload{Path: "/other/os/IMG.jpg", FileName: "IMG.jpg", Size: 5, Hash: hashOf(t, "photo")})
	write(t, filepath.Join(m, "IMG.jpg"), "photo")

	s := &Scanner{Checker: chk}
	got, sum := collect(s, []string{m})
	if len(got) != 0 || sum.Hashed != 2 {
		t.Fatalf("got %v %+v", got, sum)
	}
	if u, _, _ := db.ByPath(p); u.Ticks == 1 {
		t.Fatal("touch not recorded")
	}
	if u, found, _ := db.ByPath(filepath.Join(m, "IMG.jpg")); !found || u.MediaKey != store.DualBootKey {
		t.Fatal("dual boot not recorded")
	}
	// Second scan: nothing hashed
	_, sum = collect(s, []string{m})
	if sum.Hashed != 0 {
		t.Fatalf("second scan hashed %d", sum.Hashed)
	}
}

func TestScanSkipsLinkedFolders(t *testing.T) {
	dir, _, chk := setup(t)
	m := filepath.Join(dir, "media")
	outside := filepath.Join(dir, "outside")
	write(t, filepath.Join(outside, "secret.jpg"), "x")
	write(t, filepath.Join(m, "ok.jpg"), "x")
	linked := false
	if err := os.Symlink(outside, filepath.Join(m, "link")); err == nil {
		linked = true
	}
	if runtime.GOOS == "windows" {
		if err := exec.Command("cmd", "/c", "mklink", "/J", filepath.Join(m, "junction"), outside).Run(); err == nil {
			linked = true
		}
	}
	if !linked {
		t.Skip("cannot create links here")
	}
	got, _ := collect(&Scanner{Checker: chk}, []string{m})
	if len(got) != 1 || filepath.Base(got[0]) != "ok.jpg" {
		t.Fatalf("followed a link: %v", got)
	}
}

func TestScanManyFiles(t *testing.T) {
	dir, _, chk := setup(t)
	m := filepath.Join(dir, "media")
	for i := 0; i < 300; i++ {
		write(t, filepath.Join(m, string(rune('a'+i%7)), string(rune('a'+i%5)), "f"+itoa(i)+".jpg"), itoa(i))
	}
	got, sum := collect(&Scanner{Checker: chk, Threads: 8}, []string{m})
	if len(got) != 300 || sum.Media != 300 {
		t.Fatalf("%d %+v", len(got), sum)
	}
}

func TestScanCancel(t *testing.T) {
	dir, _, chk := setup(t)
	m := filepath.Join(dir, "media")
	for i := 0; i < 50; i++ {
		write(t, filepath.Join(m, "f"+itoa(i)+".jpg"), "x")
	}
	ctx, cancel := context.WithCancel(context.Background())
	out := make(chan dedup.Decision) // never read
	done := make(chan struct{})
	go func() { (&Scanner{Checker: chk}).Run(ctx, []string{m}, out); close(done) }()
	time.Sleep(100 * time.Millisecond)
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("scan did not stop after cancel")
	}
}

func hashOf(t *testing.T, s string) string {
	p := filepath.Join(t.TempDir(), "h")
	os.WriteFile(p, []byte(s), 0o600)
	h, _ := media.HashFile(p)
	return h
}

func itoa(i int) string {
	if i == 0 {
		return "0"
	}
	s := ""
	for ; i > 0; i /= 10 {
		s = string(rune('0'+i%10)) + s
	}
	return s
}
