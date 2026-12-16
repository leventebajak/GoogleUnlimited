// Package store reads and writes gphotos.db, the upload history shared with the
// PowerShell and bash versions (same schema, WAL mode, .NET ticks, lowercase
// SHA-256 hex), so a dual-boot machine can keep one history for all of them.
package store

import (
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"googleunlimited/internal/secure"

	_ "modernc.org/sqlite"
)

// DualBootKey is the media key recorded for a file matched to an upload made
// from another path (another OS on a dual-boot machine), as the scripts do.
const DualBootKey = "DUAL_BOOT_SYNC"

const schema = `
CREATE TABLE IF NOT EXISTS uploads (
    path        TEXT PRIMARY KEY,
    media_key   TEXT,
    uploaded_at TEXT NOT NULL DEFAULT (datetime('now','localtime'))
);
CREATE TABLE IF NOT EXISTS retry_queue (
    path         TEXT PRIMARY KEY,
    attempts     INTEGER NOT NULL DEFAULT 0,
    last_attempt TEXT
);
CREATE TABLE IF NOT EXISTS logs (
    id        INTEGER PRIMARY KEY AUTOINCREMENT,
    timestamp TEXT NOT NULL DEFAULT (datetime('now','localtime')),
    level     TEXT NOT NULL,
    message   TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_logs_ts    ON logs(timestamp);
CREATE INDEX IF NOT EXISTS idx_logs_level ON logs(level);
`

// migrations run in order; "duplicate column" errors mean already applied.
var migrations = []string{
	`ALTER TABLE uploads ADD COLUMN file_name TEXT`,
	`ALTER TABLE uploads ADD COLUMN file_size INTEGER`,
	`CREATE INDEX IF NOT EXISTS idx_uploads_file ON uploads(file_name, file_size)`,
	`ALTER TABLE uploads ADD COLUMN content_hash TEXT`,
	`CREATE INDEX IF NOT EXISTS idx_uploads_hash ON uploads(content_hash)`,
	`ALTER TABLE uploads ADD COLUMN last_write_ticks INTEGER`,
	`CREATE TABLE IF NOT EXISTS failed_uploads (
    path             TEXT PRIMARY KEY,
    file_size        INTEGER,
    last_write_ticks INTEGER,
    reason           TEXT,
    failed_at        TEXT NOT NULL DEFAULT (datetime('now','localtime'))
)`,
	albumsTable,
}

// Store is the open database. Reads may run concurrently; writes are serialised.
type Store struct {
	db   *sql.DB
	path string
	wmu  sync.Mutex
}

// Upload is one row of the uploads table.
type Upload struct {
	Path       string
	MediaKey   string
	FileName   string
	Size       int64
	Hash       string
	Ticks      int64 // 0 = unknown (NULL)
	UploadedAt string
}

// Open opens (creating if needed) the database and brings its schema up to date.
func Open(path string) (*Store, error) {
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY, 0o600)
		if err != nil {
			return nil, err
		}
		f.Close()
	}
	secure.OwnerOnly(path)
	db, err := sql.Open("sqlite", dsn(path))
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(16)
	s := &Store{db: db, path: path}
	if _, err := db.Exec(schema); err != nil {
		db.Close()
		return nil, fmt.Errorf("initialise %s: %w", filepath.Base(path), err)
	}
	for _, m := range migrations {
		if _, err := db.Exec(m); err != nil && !strings.Contains(err.Error(), "duplicate column") {
			db.Close()
			return nil, fmt.Errorf("migrate %s: %w", filepath.Base(path), err)
		}
	}
	secure.OwnerOnly(path + "-wal")
	secure.OwnerOnly(path + "-shm")
	return s, nil
}

// OpenReadOnly opens an existing database for status and log views without
// creating or migrating anything.
func OpenReadOnly(path string) (*Store, error) {
	if _, err := os.Stat(path); err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", dsn(path)+"&mode=ro")
	if err != nil {
		return nil, err
	}
	return &Store{db: db, path: path}, nil
}

func dsn(path string) string {
	u := url.URL{Scheme: "file", Path: filepath.ToSlash(path)}
	if filepath.VolumeName(path) != "" {
		u.Path = "/" + u.Path // file:///C:/...
	}
	q := url.Values{}
	q.Add("_pragma", "busy_timeout(15000)")
	q.Add("_pragma", "journal_mode(WAL)")
	q.Add("_pragma", "synchronous(NORMAL)")
	return u.String() + "?" + q.Encode()
}

func (s *Store) Close() error { return s.db.Close() }

// DB exposes the handle for tests.
func (s *Store) DB() *sql.DB { return s.db }

func nullString(v string) any {
	if v == "" {
		return nil
	}
	return v
}

func nullTicks(t int64) any {
	if t <= 0 {
		return nil
	}
	return t
}

// ByPath returns the upload record for an exact path.
func (s *Store) ByPath(path string) (Upload, bool, error) {
	var u Upload
	var name, hash, key sql.NullString
	var size, ticks sql.NullInt64
	err := s.db.QueryRow(`SELECT media_key, file_name, file_size, content_hash, last_write_ticks FROM uploads WHERE path = ? LIMIT 1`, path).
		Scan(&key, &name, &size, &hash, &ticks)
	if errors.Is(err, sql.ErrNoRows) {
		return u, false, nil
	}
	if err != nil {
		return u, false, err
	}
	u = Upload{Path: path, MediaKey: key.String, FileName: name.String, Size: size.Int64, Hash: hash.String, Ticks: ticks.Int64}
	return u, true, nil
}

// HasPath reports whether path has an upload record.
func (s *Store) HasPath(path string) bool {
	var one int
	return s.db.QueryRow(`SELECT 1 FROM uploads WHERE path = ? LIMIT 1`, path).Scan(&one) == nil
}

// ByNameSize finds an upload with the same file name and size (dual-boot match).
// hash is "" when the matching row has no content hash yet.
func (s *Store) ByNameSize(name string, size int64) (hash string, found bool, err error) {
	var h sql.NullString
	err = s.db.QueryRow(`SELECT content_hash FROM uploads WHERE file_name = ? AND file_size = ? AND file_size > 0 LIMIT 1`, name, size).Scan(&h)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return h.String, true, nil
}

// SaveUpload records a finished upload and clears it from the retry and failed lists.
func (s *Store) SaveUpload(u Upload) error {
	s.wmu.Lock()
	defer s.wmu.Unlock()
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`INSERT OR REPLACE INTO uploads(path, media_key, file_name, file_size, content_hash, last_write_ticks) VALUES(?, ?, ?, ?, ?, ?)`,
		u.Path, u.MediaKey, u.FileName, u.Size, nullString(u.Hash), nullTicks(u.Ticks)); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM retry_queue WHERE path = ?`, u.Path); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM failed_uploads WHERE path = ?`, u.Path); err != nil {
		return err
	}
	return tx.Commit()
}

// BackfillHash fills in the content hash of name+size rows that have none.
func (s *Store) BackfillHash(name string, size int64, hash string) error {
	s.wmu.Lock()
	defer s.wmu.Unlock()
	_, err := s.db.Exec(`UPDATE uploads SET content_hash = ? WHERE file_name = ? AND file_size = ? AND (content_hash IS NULL OR content_hash = '')`, hash, name, size)
	return err
}

// PathTicks pairs a path with its file timestamp.
type PathTicks struct {
	Path  string
	Ticks int64
}

// SetTicks records timestamps of files verified unchanged by hash, so the next
// scan can skip hashing them.
func (s *Store) SetTicks(items []PathTicks) error {
	if len(items) == 0 {
		return nil
	}
	s.wmu.Lock()
	defer s.wmu.Unlock()
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	st, err := tx.Prepare(`UPDATE uploads SET last_write_ticks = ? WHERE path = ?`)
	if err != nil {
		return err
	}
	defer st.Close()
	for _, it := range items {
		if _, err := st.Exec(it.Ticks, it.Path); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// SaveRetry puts path on the retry queue with the given attempt count.
func (s *Store) SaveRetry(path string, attempts int) error {
	s.wmu.Lock()
	defer s.wmu.Unlock()
	_, err := s.db.Exec(`INSERT OR REPLACE INTO retry_queue(path, attempts, last_attempt) VALUES(?, ?, datetime('now','localtime'))`, path, attempts)
	return err
}

func (s *Store) RemoveRetry(path string) error {
	s.wmu.Lock()
	defer s.wmu.Unlock()
	_, err := s.db.Exec(`DELETE FROM retry_queue WHERE path = ?`, path)
	return err
}

// Retry is one retry_queue row.
type Retry struct {
	Path     string
	Attempts int
}

func (s *Store) Retries() ([]Retry, error) {
	rows, err := s.db.Query(`SELECT path, attempts FROM retry_queue ORDER BY path`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Retry
	for rows.Next() {
		var r Retry
		if err := rows.Scan(&r.Path, &r.Attempts); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// SaveFailed records a permanent failure; the file is skipped until its size or
// timestamp changes.
func (s *Store) SaveFailed(path string, size, ticks int64, reason string) error {
	s.wmu.Lock()
	defer s.wmu.Unlock()
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`INSERT OR REPLACE INTO failed_uploads(path, file_size, last_write_ticks, reason) VALUES(?, ?, ?, ?)`, path, size, ticks, reason); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM retry_queue WHERE path = ?`, path); err != nil {
		return err
	}
	return tx.Commit()
}

// IsFailed reports whether path failed permanently with exactly this size and timestamp.
func (s *Store) IsFailed(path string, size, ticks int64) bool {
	var one int
	return s.db.QueryRow(`SELECT 1 FROM failed_uploads WHERE path = ? AND file_size = ? AND last_write_ticks = ? LIMIT 1`, path, size, ticks).Scan(&one) == nil
}

// Failed is one failed_uploads row.
type Failed struct {
	Path, Reason, FailedAt string
}

func (s *Store) FailedList() ([]Failed, error) {
	rows, err := s.db.Query(`SELECT path, COALESCE(reason,''), failed_at FROM failed_uploads ORDER BY failed_at DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Failed
	for rows.Next() {
		var f Failed
		if err := rows.Scan(&f.Path, &f.Reason, &f.FailedAt); err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

// Log writes one activity log row. Callers must not pass secrets.
func (s *Store) Log(level, msg string) error {
	s.wmu.Lock()
	defer s.wmu.Unlock()
	_, err := s.db.Exec(`INSERT INTO logs(level, message) VALUES(?, ?)`, level, msg)
	return err
}

// LogRow is one logs row.
type LogRow struct {
	Timestamp, Level, Message string
}

// RecentLogs returns the last n log rows, oldest first.
func (s *Store) RecentLogs(n int) ([]LogRow, error) {
	rows, err := s.db.Query(`SELECT timestamp, level, message FROM logs ORDER BY id DESC LIMIT ?`, n)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []LogRow
	for rows.Next() {
		var l LogRow
		if err := rows.Scan(&l.Timestamp, &l.Level, &l.Message); err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out, rows.Err()
}

// PurgeLogs deletes log rows older than days.
func (s *Store) PurgeLogs(days int) error {
	s.wmu.Lock()
	defer s.wmu.Unlock()
	_, err := s.db.Exec(fmt.Sprintf(`DELETE FROM logs WHERE timestamp < datetime('now', '-%d days')`, days))
	return err
}

func (s *Store) CountUploads() (int, error) {
	var n int
	err := s.db.QueryRow(`SELECT COUNT(*) FROM uploads`).Scan(&n)
	return n, err
}

// RecentUploads returns the n most recent upload rows.
func (s *Store) RecentUploads(n int) ([]Upload, error) {
	rows, err := s.db.Query(`SELECT path, COALESCE(media_key,''), COALESCE(file_name,''), COALESCE(file_size,0), COALESCE(content_hash,''), COALESCE(last_write_ticks,0), uploaded_at FROM uploads ORDER BY uploaded_at DESC LIMIT ?`, n)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Upload
	for rows.Next() {
		var u Upload
		if err := rows.Scan(&u.Path, &u.MediaKey, &u.FileName, &u.Size, &u.Hash, &u.Ticks, &u.UploadedAt); err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

// The albums table is new in the Go version (the scripts ignore it): it keeps
// the key of the album created for --album NAME, so later runs add to the same
// album instead of creating another one with the same name.
const albumsTable = `CREATE TABLE IF NOT EXISTS albums (
    name       TEXT PRIMARY KEY,
    album_key  TEXT NOT NULL,
    created_at TEXT NOT NULL DEFAULT (datetime('now','localtime'))
)`

// AlbumKey returns the stored key of the album with this name.
func (s *Store) AlbumKey(name string) (string, bool) {
	var k string
	if err := s.db.QueryRow(`SELECT album_key FROM albums WHERE name = ?`, name).Scan(&k); err != nil {
		return "", false
	}
	return k, true
}

// SaveAlbumKey remembers the key of the album created for name.
func (s *Store) SaveAlbumKey(name, key string) error {
	s.wmu.Lock()
	defer s.wmu.Unlock()
	_, err := s.db.Exec(`INSERT OR REPLACE INTO albums(name, album_key) VALUES(?, ?)`, name, key)
	return err
}
