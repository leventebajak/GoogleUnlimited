package dedup

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"googleunlimited/internal/media"
	"googleunlimited/internal/store"
)

type env struct {
	t      *testing.T
	dir    string
	db     *store.Store
	c      *Checker
	hashes int
}

func newEnv(t *testing.T) *env {
	dir := t.TempDir()
	db, err := store.Open(filepath.Join(dir, "gphotos.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	e := &env{t: t, dir: dir, db: db}
	e.c = NewChecker(db)
	e.c.Hash = func(p string) (string, error) { e.hashes++; return media.HashFile(p) }
	return e
}

func (e *env) file(name, content string, mtime time.Time) (string, int64, int64) {
	p := filepath.Join(e.dir, "media", name)
	os.MkdirAll(filepath.Dir(p), 0o755)
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		e.t.Fatal(err)
	}
	os.Chtimes(p, mtime, mtime)
	return p, int64(len(content)), media.Ticks(mtime)
}

func (e *env) check(p string) Decision {
	fi, err := os.Stat(p)
	if err != nil {
		e.t.Fatal(err)
	}
	d, err := e.c.Check(p, fi.Size(), media.Ticks(fi.ModTime()))
	if err != nil {
		e.t.Fatal(err)
	}
	return d
}

func (e *env) record(p, content string, ticks int64, withHash bool) {
	h := ""
	if withHash {
		h, _ = media.HashFile(p)
	}
	if err := e.db.SaveUpload(store.Upload{Path: p, MediaKey: "k", FileName: filepath.Base(p), Size: int64(len(content)), Hash: h, Ticks: ticks}); err != nil {
		e.t.Fatal(err)
	}
}

var t0 = time.Date(2025, 5, 1, 12, 0, 0, 0, time.UTC)

func TestUnknownFileIsNew(t *testing.T) {
	e := newEnv(t)
	p, _, _ := e.file("a.jpg", "hello", t0)
	if d := e.check(p); d.Kind != New || e.hashes != 0 {
		t.Fatalf("got %v hashes=%d", d.Kind, e.hashes)
	}
}

func TestSamePathSameTicksSkipsWithoutHashing(t *testing.T) {
	e := newEnv(t)
	p, _, ticks := e.file("a.jpg", "hello", t0)
	e.record(p, "hello", ticks, true)
	if d := e.check(p); d.Kind != Unchanged || e.hashes != 0 {
		t.Fatalf("got %v hashes=%d", d.Kind, e.hashes)
	}
}

func TestSizeChangeReuploads(t *testing.T) {
	e := newEnv(t)
	p, _, ticks := e.file("a.jpg", "hello", t0)
	e.record(p, "hello", ticks, true)
	e.file("a.jpg", "hello world", t0)
	if d := e.check(p); d.Kind != New || e.hashes != 0 {
		t.Fatalf("got %v hashes=%d", d.Kind, e.hashes)
	}
}

func TestTouchedButSameContentRecordsTicks(t *testing.T) {
	e := newEnv(t)
	p, _, ticks := e.file("a.jpg", "hello", t0)
	e.record(p, "hello", ticks, true)
	_, _, newTicks := e.file("a.jpg", "hello", t0.Add(time.Hour))
	d := e.check(p)
	if d.Kind != Touch || e.hashes != 1 {
		t.Fatalf("got %v hashes=%d", d.Kind, e.hashes)
	}
	if err := e.c.Apply(d); err != nil {
		t.Fatal(err)
	}
	if u, _, _ := e.db.ByPath(p); u.Ticks != newTicks {
		t.Fatalf("ticks not recorded: %d want %d", u.Ticks, newTicks)
	}
	if d := e.check(p); d.Kind != Unchanged || e.hashes != 1 {
		t.Fatalf("second check: %v hashes=%d", d.Kind, e.hashes)
	}
}

func TestSameSizeDifferentContentReuploads(t *testing.T) {
	e := newEnv(t)
	p, _, ticks := e.file("a.jpg", "hello", t0)
	e.record(p, "hello", ticks, true)
	e.file("a.jpg", "HELLO", t0.Add(time.Hour))
	if d := e.check(p); d.Kind != New || d.Hash == "" {
		t.Fatalf("got %v", d.Kind)
	}
}

func TestRecordWithoutTicksOrHashCountsAsUploaded(t *testing.T) {
	e := newEnv(t)
	p, _, _ := e.file("a.jpg", "hello", t0)
	e.record(p, "hello", 0, false)
	if d := e.check(p); d.Kind != Touch || e.hashes != 0 {
		t.Fatalf("got %v hashes=%d", d.Kind, e.hashes)
	}
}

func TestDualBootMatchByNameSizeHash(t *testing.T) {
	e := newEnv(t)
	p, _, ticks := e.file("IMG_1.jpg", "photo", t0)
	e.record(p, "photo", ticks, true)
	q, _, _ := e.file(filepath.Join("other", "IMG_1.jpg"), "photo", t0.Add(time.Minute))
	d := e.check(q)
	if d.Kind != DualBoot || d.Backfill {
		t.Fatalf("got %v backfill=%v", d.Kind, d.Backfill)
	}
	if err := e.c.Apply(d); err != nil {
		t.Fatal(err)
	}
	u, found, _ := e.db.ByPath(q)
	if !found || u.MediaKey != store.DualBootKey || u.Hash == "" || u.Ticks == 0 {
		t.Fatalf("dual-boot record: %+v", u)
	}
}

func TestDualBootDifferentContentIsNew(t *testing.T) {
	e := newEnv(t)
	p, _, ticks := e.file("IMG_1.jpg", "photo", t0)
	e.record(p, "photo", ticks, true)
	q, _, _ := e.file(filepath.Join("other", "IMG_1.jpg"), "PHOTO", t0)
	if d := e.check(q); d.Kind != New {
		t.Fatalf("got %v", d.Kind)
	}
}

func TestDualBootRecordWithoutHashIsBackfilled(t *testing.T) {
	e := newEnv(t)
	p, _, ticks := e.file("IMG_1.jpg", "photo", t0)
	e.record(p, "photo", ticks, false)
	q, _, _ := e.file(filepath.Join("other", "IMG_1.jpg"), "photo", t0)
	d := e.check(q)
	if d.Kind != DualBoot || !d.Backfill {
		t.Fatalf("got %v backfill=%v", d.Kind, d.Backfill)
	}
	e.c.Apply(d)
	if u, _, _ := e.db.ByPath(p); u.Hash != d.Hash {
		t.Fatalf("original row not backfilled: %q", u.Hash)
	}
}

func TestPermanentFailureSkippedUntilChanged(t *testing.T) {
	e := newEnv(t)
	p, size, ticks := e.file("bad.jpg", "broken", t0)
	e.db.SaveFailed(p, size, ticks, "refused")
	if d := e.check(p); d.Kind != Failed {
		t.Fatalf("got %v", d.Kind)
	}
	e.file("bad.jpg", "broken", t0.Add(time.Second))
	if d := e.check(p); d.Kind != New {
		t.Fatalf("after change: %v", d.Kind)
	}
}

func TestSuccessClearsFailedAndRetry(t *testing.T) {
	e := newEnv(t)
	p, size, ticks := e.file("bad.jpg", "broken", t0)
	e.db.SaveRetry(p, 2)
	e.db.SaveFailed(p, size, ticks, "x")
	e.record(p, "broken", ticks, true)
	if e.db.IsFailed(p, size, ticks) {
		t.Fatal("failed row not cleared")
	}
	if r, _ := e.db.Retries(); len(r) != 0 {
		t.Fatal("retry row not cleared")
	}
}
