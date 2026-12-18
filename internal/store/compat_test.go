package store_test

import (
	"database/sql"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"googleunlimited/internal/dedup"
	"googleunlimited/internal/media"
	"googleunlimited/internal/store"
)

// fixtureBytes reproduces the media files behind testdata/windows_watcher.db.
func fixtureBytes(i int) []byte {
	n := 20000 + i*1000
	b := make([]byte, n)
	for k := range b {
		b[k] = byte((k*7 + i) % 251)
	}
	return b
}

func copyFile(t *testing.T, src, dst string) {
	t.Helper()
	in, err := os.Open(src)
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	out, err := os.Create(dst)
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	if _, err := io.Copy(out, in); err != nil {
		t.Fatal(err)
	}
}

// scriptFixtures lists DBs written by the former scripts, which existing
// installations still have: testdata/windows_watcher.db was written by the real
// WatchAndUpload.ps1 (with a fake gotohp, 4 files IMG_000i.jpg of 20000+i*1000
// bytes, byte k = (k*7+i) mod 251). The bash script used the same schema.
func scriptFixtures(t *testing.T) map[string]string {
	return map[string]string{"windows": filepath.Join("testdata", "windows_watcher.db")}
}

func TestOpenScriptDatabases(t *testing.T) {
	for name, fixture := range scriptFixtures(t) {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			dbPath := filepath.Join(dir, "gphotos.db")
			copyFile(t, fixture, dbPath)

			s, err := store.Open(dbPath)
			if err != nil {
				t.Fatalf("open: %v", err)
			}
			n, err := s.CountUploads()
			if err != nil || n != 4 {
				t.Fatalf("CountUploads = %d, %v; want 4", n, err)
			}

			// Every fixture row: lowercase SHA-256 of the deterministic content, plausible ticks
			rows, _ := s.RecentUploads(10)
			for _, u := range rows {
				var i int
				for k := 1; k <= 4; k++ {
					if u.FileName == "IMG_000"+string(rune('0'+k))+".jpg" {
						i = k
					}
				}
				if i == 0 {
					t.Fatalf("unexpected row %+v", u)
				}
				want := hashBytes(t, fixtureBytes(i))
				if u.Hash != want {
					t.Errorf("%s: hash %q, Go computes %q", u.FileName, u.Hash, want)
				}
				if u.Size != int64(len(fixtureBytes(i))) {
					t.Errorf("%s: size %d", u.FileName, u.Size)
				}
				tm := media.TicksTime(u.Ticks)
				if tm.Before(time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)) || tm.After(time.Now().Add(24*time.Hour)) {
					t.Errorf("%s: ticks %d -> %v not plausible", u.FileName, u.Ticks, tm)
				}
				if media.Ticks(tm) != u.Ticks {
					t.Errorf("ticks do not round-trip: %d", u.Ticks)
				}
			}

			// Dual boot: the same files at another path are recognised by name+size+hash
			other := filepath.Join(dir, "other OS")
			os.MkdirAll(other, 0o755)
			chk := dedup.NewChecker(s)
			for i := 1; i <= 4; i++ {
				p := filepath.Join(other, "IMG_000"+string(rune('0'+i))+".jpg")
				os.WriteFile(p, fixtureBytes(i), 0o644)
				d, ok, err := chk.CheckPath(p)
				if !ok || err != nil || d.Kind != dedup.DualBoot {
					t.Fatalf("file %d: decision %v ok=%v err=%v, want dualboot", i, d.Kind, ok, err)
				}
				if err := chk.Apply(d); err != nil {
					t.Fatal(err)
				}
			}
			// Same name and size, different content: must upload
			p := filepath.Join(other, "sub", "IMG_0001.jpg")
			os.MkdirAll(filepath.Dir(p), 0o755)
			b := fixtureBytes(1)
			b[0] ^= 0xff
			os.WriteFile(p, b, 0o644)
			if d, _, _ := chk.CheckPath(p); d.Kind != dedup.New {
				t.Fatalf("changed content: %v, want new", d.Kind)
			}

			// Writes from Go are readable with the scripts' own queries
			s.SaveFailed("/x/failed.jpg", 123, 456, "test reason")
			s.SaveRetry("/x/retry.jpg", 2)
			s.Log("INFO", "written by Go")
			s.Close()

			raw, err := sql.Open("sqlite", dbPath)
			if err != nil {
				t.Fatal(err)
			}
			defer raw.Close()
			var mode string
			raw.QueryRow("PRAGMA journal_mode").Scan(&mode)
			if mode != "wal" {
				t.Errorf("journal_mode = %q, want wal", mode)
			}
			var size int64
			var hash string
			var ticks int64
			err = raw.QueryRow("SELECT file_size, content_hash, last_write_ticks FROM uploads WHERE path = ? LIMIT 1",
				filepath.Join(other, "IMG_0002.jpg")).Scan(&size, &hash, &ticks)
			if err != nil || size != 22000 || hash != hashBytes(t, fixtureBytes(2)) || ticks == 0 {
				t.Errorf("dual-boot row: size=%d hash=%s ticks=%d err=%v", size, hash, ticks, err)
			}
			var key string
			raw.QueryRow("SELECT media_key FROM uploads WHERE path = ?", filepath.Join(other, "IMG_0002.jpg")).Scan(&key)
			if key != "DUAL_BOOT_SYNC" {
				t.Errorf("media_key = %q", key)
			}
			var one int
			if raw.QueryRow("SELECT 1 FROM failed_uploads WHERE path = ? AND file_size = ? AND last_write_ticks = ? LIMIT 1", "/x/failed.jpg", 123, 456).Scan(&one) != nil {
				t.Error("failed_uploads row not found with the scanner's query")
			}
			var attempts int
			raw.QueryRow("SELECT attempts FROM retry_queue WHERE path = ?", "/x/retry.jpg").Scan(&attempts)
			if attempts != 2 {
				t.Errorf("retry attempts = %d", attempts)
			}
			var ts, lvl, msg string
			raw.QueryRow("SELECT timestamp, level, message FROM logs ORDER BY id DESC LIMIT 1").Scan(&ts, &lvl, &msg)
			if msg != "written by Go" || len(ts) != len("2006-01-02 15:04:05") {
				t.Errorf("log row: %q %q %q", ts, lvl, msg)
			}
		})
	}
}

// A database from before the dual-boot columns existed is migrated in place.
func TestMigrateLegacyDatabase(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "gphotos.db")
	raw, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	_, err = raw.Exec(`CREATE TABLE uploads (path TEXT PRIMARY KEY, media_key TEXT, uploaded_at TEXT NOT NULL DEFAULT (datetime('now','localtime')));
INSERT INTO uploads(path, media_key) VALUES('/old/a.jpg', 'key-a');`)
	raw.Close()
	if err != nil {
		t.Fatal(err)
	}
	s, err := store.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	u, found, err := s.ByPath("/old/a.jpg")
	if err != nil || !found || u.MediaKey != "key-a" || u.Ticks != 0 || u.Hash != "" {
		t.Fatalf("legacy row: %+v found=%v err=%v", u, found, err)
	}
	if err := s.SaveFailed("/old/b.jpg", 1, 2, "r"); err != nil {
		t.Fatalf("failed_uploads table missing after migration: %v", err)
	}
	// Opening again is a no-op
	s2, err := store.Open(dbPath)
	if err != nil {
		t.Fatalf("second open: %v", err)
	}
	s2.Close()
}

func hashBytes(t *testing.T, b []byte) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "h")
	os.WriteFile(p, b, 0o600)
	h, err := media.HashFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return h
}
