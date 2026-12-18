package media

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

func TestTicks(t *testing.T) {
	if got := Ticks(time.Unix(0, 0)); got != 621355968000000000 {
		t.Fatalf("epoch = %d", got)
	}
	// 2024-01-01T00:00:00.1234567Z, as .NET writes it
	tm := time.Date(2024, 1, 1, 0, 0, 0, 123456789, time.UTC)
	if got := Ticks(tm); got != 638396640001234567 {
		t.Fatalf("got %d", got)
	}
	if !TicksTime(638396640001234567).Equal(tm.Truncate(100)) {
		t.Fatal("round trip")
	}
}

func TestExtensions(t *testing.T) {
	for _, n := range []string{"a.JPG", "b.heic", "c.Mp4", "d.cr3", "e.jfif", "f.m2ts"} {
		if !IsMediaName(n) {
			t.Errorf("%s should be media", n)
		}
	}
	for _, n := range []string{"a.svg", "b.ico", "c.txt", "d.jpg.part", "e.crdownload", "f.tmp", "gphotos.db", "noext"} {
		if IsMediaName(n) {
			t.Errorf("%s should not be media", n)
		}
	}
	if len(Extensions) != 39 {
		t.Errorf("%d extensions, want 39", len(Extensions))
	}
	if !NeedsJPEGCopy("x.JFIF") || NeedsJPEGCopy("x.jpg") {
		t.Error("jfif alias")
	}
	if !InModulesDir(filepath.Join("C:", "x", "Modules", "a.jpg")) || InModulesDir("/x/Modulesx/a.jpg") {
		t.Error("Modules rule")
	}
}

func TestHashFile(t *testing.T) {
	p := filepath.Join(t.TempDir(), "a")
	os.WriteFile(p, []byte("abc"), 0o600)
	h, err := HashFile(p)
	if err != nil || h != "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad" {
		t.Fatalf("%s %v", h, err)
	}
}

func TestLinks(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "target")
	os.MkdirAll(target, 0o755)
	file := filepath.Join(target, "a.jpg")
	os.WriteFile(file, []byte("x"), 0o600)
	if IsLink(target) || IsLink(file) {
		t.Fatal("plain dir/file reported as link")
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(target, link); err == nil {
		if !IsLink(link) {
			t.Error("symlink not detected")
		}
	} else {
		t.Logf("symlink not permitted here: %v", err)
	}
	if runtime.GOOS == "windows" {
		j := filepath.Join(dir, "junction")
		if out, err := exec.Command("cmd", "/c", "mklink", "/J", j, target).CombinedOutput(); err != nil {
			t.Fatalf("mklink /J: %v %s", err, out)
		}
		if !IsLink(j) {
			t.Error("junction not detected")
		}
	}
}

func TestReadyProbe(t *testing.T) {
	p := filepath.Join(t.TempDir(), "a.mp4")
	now := time.Now()
	r := NewReadyProbe()
	r.Now = func() time.Time { return now }
	locked := false
	r.Locked = func(string) bool { return locked }

	if r.Probe(p) != NotFound {
		t.Fatal("missing file")
	}
	os.WriteFile(p, nil, 0o600)
	if r.Probe(p) != Wait {
		t.Fatal("empty file must wait")
	}
	os.WriteFile(p, []byte("12345"), 0o600)
	os.Chtimes(p, now, now)
	if r.Probe(p) != Wait {
		t.Fatal("fresh file: first probe waits")
	}
	if r.Probe(p) != Ready {
		t.Fatal("fresh file, same size on second probe: ready")
	}
	os.WriteFile(p, []byte("123456"), 0o600)
	os.Chtimes(p, now, now)
	if r.Probe(p) != Wait {
		t.Fatal("growing file waits")
	}
	old := now.Add(-30 * time.Second)
	os.Chtimes(p, old, old)
	locked = true
	if r.Probe(p) != Wait {
		t.Fatal("locked recent file waits")
	}
	old = now.Add(-2 * time.Minute)
	os.Chtimes(p, old, old)
	if r.Probe(p) != Ready {
		t.Fatal("file untouched for 2 min is ready even if held open (cloud sync)")
	}
}

func TestLockedForWriteRealWriter(t *testing.T) {
	if runtime.GOOS != "windows" && runtime.GOOS != "linux" {
		t.Skip("uses lsof on this OS")
	}
	p := filepath.Join(t.TempDir(), "rec.mp4")
	// Our own process holding it open for writing counts only on Windows (Linux skips itself)
	f, err := os.OpenFile(p, os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS == "windows" && !LockedForWrite(p) {
		t.Error("open writer not detected")
	}
	f.Close()
	if LockedForWrite(p) {
		t.Error("closed file reported as locked")
	}
}
