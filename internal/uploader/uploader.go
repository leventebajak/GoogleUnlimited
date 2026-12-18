// Package uploader sends files to Google Photos. The real implementation calls
// gotohp's upload library in-process; tests use Fake.
package uploader

import (
	"context"
	"errors"
)

// Phases reported while a file uploads.
const (
	PhaseChecking  = "checking"  // hashing and asking Google whether it has the file
	PhaseUploading = "uploading" // sending bytes
	PhaseFinishing = "finishing" // committing the upload
)

// Progress is one progress report.
type Progress struct {
	Phase string
	Sent  int64
	Total int64
}

// Result describes a successful upload.
type Result struct {
	MediaKey string
	// AlreadyInLibrary: Google already had the file (matched by hash); nothing was sent.
	AlreadyInLibrary bool
}

// Uploader uploads one file at a time per worker. Each worker number keeps its
// own signed-in client, so calls with the same worker never overlap.
type Uploader interface {
	Upload(ctx context.Context, worker int, path string, onProgress func(Progress)) (Result, error)
	// AddToAlbum adds uploaded items to the album with this name or key and
	// returns the album key to use for later additions.
	AddToAlbum(ctx context.Context, mediaKeys []string, albumNameOrKey string) (string, error)
}

// PermanentError marks a file the uploader refuses; retrying cannot help until
// the file changes.
type PermanentError struct{ Reason string }

func (e *PermanentError) Error() string { return e.Reason }

// IsPermanent reports whether err is a PermanentError.
func IsPermanent(err error) (string, bool) {
	var p *PermanentError
	if errors.As(err, &p) {
		return p.Reason, true
	}
	return "", false
}
