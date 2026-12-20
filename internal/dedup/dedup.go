// Package dedup decides whether a file still needs uploading, using the upload
// history in gphotos.db. The rules are those of both scripts:
//
//  0. A permanent failure with the same path, size and timestamp is skipped.
//  1. A record for the same path: a different size means re-upload; the same
//     timestamp means unchanged (no hashing); otherwise the SHA-256 decides, and
//     equal content records the new timestamp so the next check skips hashing.
//  2. No record for the path, but one with the same file name and size (another
//     OS on a dual-boot machine): equal SHA-256 means it is already uploaded; a
//     record without a hash counts as a match and gets the hash filled in.
package dedup

import (
	"os"
	"path/filepath"

	"googleunlimited/internal/media"
	"googleunlimited/internal/store"
)

// Kind is the outcome of a check.
type Kind int

const (
	// New: the file needs uploading.
	New Kind = iota
	// Unchanged: already uploaded and unchanged; nothing to do.
	Unchanged
	// Touch: already uploaded, content verified by hash; record Ticks for the path.
	Touch
	// DualBoot: uploaded from another path; record it under this path.
	DualBoot
	// Failed: failed permanently before and unchanged since; skip.
	Failed
)

func (k Kind) String() string {
	return [...]string{"new", "unchanged", "touch", "dualboot", "failed"}[k]
}

// Decision is the result of Check.
type Decision struct {
	Kind     Kind
	Path     string
	Name     string
	Size     int64
	Ticks    int64
	Hash     string // set when the check hashed the file
	Backfill bool   // DualBoot against a record without hash: fill it in
	Hashed   bool
}

// Checker runs checks against one database.
type Checker struct {
	DB *store.Store
	// Hash can be replaced in tests.
	Hash func(path string) (string, error)
}

// NewChecker returns a checker using SHA-256 file hashes.
func NewChecker(db *store.Store) *Checker { return &Checker{DB: db, Hash: media.HashFile} }

func (c *Checker) hash(path string) string {
	h, err := c.Hash(path)
	if err != nil {
		return ""
	}
	return h
}

// Check decides what to do with path, whose size and modification time are
// given (from the directory listing). Database errors are returned; the caller
// treats the file as new in that case.
func (c *Checker) Check(path string, size int64, ticks int64) (Decision, error) {
	d := Decision{Kind: New, Path: path, Name: filepath.Base(path), Size: size, Ticks: ticks}

	if c.DB.IsFailed(path, size, ticks) {
		d.Kind = Failed
		return d, nil
	}

	rec, found, err := c.DB.ByPath(path)
	if err != nil {
		return d, err
	}
	if found {
		if rec.Size > 0 && size > 0 && rec.Size != size {
			return d, nil // changed: upload again
		}
		if rec.Ticks != 0 && rec.Ticks == ticks {
			d.Kind = Unchanged
			return d, nil
		}
		if rec.Hash != "" {
			d.Hashed = true
			cur := c.hash(path)
			if cur == "" {
				d.Kind = Unchanged // unreadable now: leave it for the next check
				return d, nil
			}
			if cur != rec.Hash {
				d.Hash = cur
				return d, nil // content changed
			}
		}
		d.Kind = Touch
		return d, nil
	}

	nameHash, nameFound, err := c.DB.ByNameSize(d.Name, size)
	if err != nil {
		return d, err
	}
	if !nameFound {
		return d, nil
	}
	d.Hashed = true
	d.Hash = c.hash(path)
	if nameHash != "" {
		if nameHash == d.Hash {
			d.Kind = DualBoot
		}
		return d, nil
	}
	d.Kind = DualBoot
	d.Backfill = true
	return d, nil
}

// CheckPath stats path and runs Check. ok is false when the file is gone.
func (c *Checker) CheckPath(path string) (d Decision, ok bool, err error) {
	fi, err := os.Stat(path)
	if err != nil || fi.IsDir() {
		return Decision{}, false, nil
	}
	d, err = c.Check(path, fi.Size(), media.Ticks(fi.ModTime()))
	return d, true, err
}

// Apply records what a decision implies in the database: the verified timestamp
// for Touch, the dual-boot match for DualBoot. Other kinds need nothing.
func (c *Checker) Apply(d Decision) error {
	switch d.Kind {
	case Touch:
		return c.DB.SetTicks([]store.PathTicks{{Path: d.Path, Ticks: d.Ticks}})
	case DualBoot:
		if d.Backfill && d.Hash != "" {
			if err := c.DB.BackfillHash(d.Name, d.Size, d.Hash); err != nil {
				return err
			}
		}
		return c.DB.SaveUpload(store.Upload{
			Path: d.Path, MediaKey: store.DualBootKey, FileName: d.Name,
			Size: d.Size, Hash: d.Hash, Ticks: d.Ticks,
		})
	}
	return nil
}

// RecordedUnchanged reports whether path was uploaded (since a scan decided it
// was new) with exactly this size and timestamp; used to drop stale scan results.
func (c *Checker) RecordedUnchanged(path string, size, ticks int64) bool {
	rec, found, err := c.DB.ByPath(path)
	return err == nil && found && rec.Size == size && rec.Ticks == ticks
}
