package uploader

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Fake is an Uploader for tests. It never touches the network. It reads the
// file like gotohp does (hash pass, then a paced send pass) and decides the
// outcome from the file name:
//
//	*known*   Google already has it (AlreadyInLibrary, nothing "sent")
//	*refuse*  permanent refusal
//	*fail*    a retryable error every time
//	*flaky*   fails on the first attempt, succeeds afterwards
type Fake struct {
	// BytesPerSecond paces the send pass (0 = as fast as possible).
	BytesPerSecond int64
	// Pause before each phase, like gotohp waiting for Google.
	Pause time.Duration

	mu       sync.Mutex
	Uploaded []string // paths successfully "uploaded" (including already-in-library)
	Albums   map[string][]string
	attempts map[string]int

	Active    atomic.Int32 // uploads running right now
	MaxActive atomic.Int32 // highest concurrency seen
}

func (f *Fake) Upload(ctx context.Context, worker int, path string, onProgress func(Progress)) (Result, error) {
	n := f.Active.Add(1)
	defer f.Active.Add(-1)
	for {
		m := f.MaxActive.Load()
		if n <= m || f.MaxActive.CompareAndSwap(m, n) {
			break
		}
	}
	name := strings.ToLower(filepath.Base(path))
	f.mu.Lock()
	if f.attempts == nil {
		f.attempts = map[string]int{}
	}
	f.attempts[path]++
	attempt := f.attempts[path]
	f.mu.Unlock()

	report := func(p Progress) {
		if onProgress != nil {
			onProgress(p)
		}
	}
	fi, err := os.Stat(path)
	if err != nil {
		return Result{}, err
	}
	total := fi.Size()
	report(Progress{Phase: PhaseChecking, Total: total})
	if err := readAll(ctx, path, 0, nil); err != nil {
		return Result{}, err
	}
	if err := sleep(ctx, f.Pause); err != nil {
		return Result{}, err
	}
	switch {
	case strings.Contains(name, "refuse"):
		return Result{}, &PermanentError{Reason: "refused by fake uploader"}
	case strings.Contains(name, "fail"):
		return Result{}, errors.New("simulated network error")
	case strings.Contains(name, "flaky") && attempt == 1:
		return Result{}, errors.New("simulated first-attempt error")
	}
	already := strings.Contains(name, "known")
	if !already {
		err := readAll(ctx, path, f.BytesPerSecond, func(sent int64) {
			report(Progress{Phase: PhaseUploading, Sent: sent, Total: total})
		})
		if err != nil {
			return Result{}, err
		}
		report(Progress{Phase: PhaseFinishing, Sent: total, Total: total})
		if err := sleep(ctx, f.Pause); err != nil {
			return Result{}, err
		}
	}
	f.mu.Lock()
	f.Uploaded = append(f.Uploaded, path)
	f.mu.Unlock()
	return Result{MediaKey: "fake-" + filepath.Base(path), AlreadyInLibrary: already}, nil
}

func (f *Fake) AddToAlbum(_ context.Context, mediaKeys []string, album string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.Albums == nil {
		f.Albums = map[string][]string{}
	}
	key := album
	if !strings.HasPrefix(album, "AF1Qip") {
		key = "AF1Qip-fake-" + album
	}
	f.Albums[key] = append(f.Albums[key], mediaKeys...)
	return key, nil
}

// Attempts returns how often path was tried.
func (f *Fake) Attempts(path string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.attempts[path]
}

func sleep(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func readAll(ctx context.Context, path string, bps int64, onRead func(int64)) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	buf := make([]byte, 64*1024)
	var sent int64
	start := time.Now()
	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		n, err := file.Read(buf)
		sent += int64(n)
		if onRead != nil && n > 0 {
			onRead(sent)
		}
		if bps > 0 {
			want := time.Duration(float64(sent) / float64(bps) * float64(time.Second))
			if d := want - time.Since(start); d > 0 {
				if err := sleep(ctx, d); err != nil {
					return err
				}
			}
		}
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
	}
}
