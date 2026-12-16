// Package scan walks the watched folders in parallel and reports the media files
// that need uploading. Results stream out while the walk continues, so uploads
// can start during the startup scan. Files whose path, size and timestamp match
// the upload history are skipped without hashing.
package scan

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"googleunlimited/internal/dedup"
	"googleunlimited/internal/media"
	"googleunlimited/internal/store"
)

// Summary describes a finished scan.
type Summary struct {
	Media    int // media files looked at
	Hashed   int // files that had to be hashed
	New      int // files reported as needing upload
	Failed   int // skipped after an earlier permanent failure
	Duration time.Duration
	Warnings []string // unreadable folders or files (at most 20 kept)
	Dropped  int      // warnings beyond the 20 kept
}

// Scanner holds the scan settings. Checked and Found can be read while it runs.
type Scanner struct {
	Checker *dedup.Checker
	Threads int
	// Force reports every media file as new (resync), without dedup checks.
	Force bool

	Checked atomic.Int64
	Found   atomic.Int64
}

// DefaultThreads is the number of scan workers: CPU cores, 2 to 8.
func DefaultThreads() int {
	n := runtime.NumCPU()
	if n < 2 {
		n = 2
	}
	if n > 8 {
		n = 8
	}
	return n
}

// caseInsensitive: Windows and macOS file systems usually ignore case.
var caseInsensitive = runtime.GOOS == "windows" || runtime.GOOS == "darwin"

func samePrefix(path, prefix string) bool {
	if caseInsensitive {
		return strings.HasPrefix(strings.ToLower(path), strings.ToLower(prefix))
	}
	return strings.HasPrefix(path, prefix)
}

// Roots drops folders that do not exist and folders nested in another one, so
// no folder is walked twice.
func Roots(dirs []string) []string {
	var existing []string
	for _, d := range dirs {
		if d == "" {
			continue
		}
		if fi, err := os.Stat(d); err == nil && fi.IsDir() {
			existing = append(existing, filepath.Clean(d))
		}
	}
	sort.SliceStable(existing, func(i, j int) bool { return len(existing[i]) < len(existing[j]) })
	var roots []string
	for _, d := range existing {
		nested := false
		for _, r := range roots {
			prefix := r
			if !strings.HasSuffix(prefix, string(filepath.Separator)) {
				prefix += string(filepath.Separator)
			}
			if samePrefix(d+string(filepath.Separator), prefix) {
				nested = true
				break
			}
		}
		if !nested {
			roots = append(roots, d)
		}
	}
	return roots
}

// work is a shared folder queue with a count of folders not yet finished.
type work struct {
	mu      sync.Mutex
	cond    *sync.Cond
	dirs    []string
	pending int
}

func (w *work) push(d string) {
	w.mu.Lock()
	w.dirs = append(w.dirs, d)
	w.pending++
	w.mu.Unlock()
	w.cond.Signal()
}

// pop returns the next folder, or false when every folder is done.
func (w *work) pop(ctx context.Context) (string, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	for len(w.dirs) == 0 {
		if w.pending == 0 || ctx.Err() != nil {
			return "", false
		}
		w.cond.Wait()
	}
	d := w.dirs[len(w.dirs)-1]
	w.dirs = w.dirs[:len(w.dirs)-1]
	return d, true
}

func (w *work) done() {
	w.mu.Lock()
	w.pending--
	finished := w.pending == 0
	w.mu.Unlock()
	if finished {
		w.cond.Broadcast()
	}
}

// Run scans dirs and sends every file that needs uploading to out. Dual-boot
// matches are recorded in the database as they are found; verified timestamps
// are recorded at the end. It returns when the scan is complete or ctx ends.
func (s *Scanner) Run(ctx context.Context, dirs []string, out chan<- dedup.Decision) Summary {
	start := time.Now()
	s.Checked.Store(0)
	s.Found.Store(0)
	roots := Roots(dirs)
	threads := s.Threads
	if threads <= 0 {
		threads = DefaultThreads()
	}

	w := &work{}
	w.cond = sync.NewCond(&w.mu)
	for _, r := range roots {
		w.push(r)
	}
	stop := context.AfterFunc(ctx, func() { w.cond.Broadcast() })
	defer stop()

	var (
		mu      sync.Mutex
		sum     Summary
		touches []store.PathTicks
		wg      sync.WaitGroup
	)
	warn := func(format string, a ...any) {
		mu.Lock()
		if len(sum.Warnings) < 20 {
			sum.Warnings = append(sum.Warnings, fmt.Sprintf(format, a...))
		} else {
			sum.Dropped++
		}
		mu.Unlock()
	}

	for i := 0; i < threads; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			var media_, hashed, failed int
			for {
				dir, ok := w.pop(ctx)
				if !ok {
					break
				}
				entries, err := os.ReadDir(dir)
				if err != nil {
					warn("Could not read folder %s - %v", dir, err)
				}
				for _, e := range entries {
					if ctx.Err() != nil {
						break
					}
					p := filepath.Join(dir, e.Name())
					if e.IsDir() {
						// Security: never descend into symlinks or junctions
						if media.MaybeLink(e.Type()) && media.IsLink(p) {
							continue
						}
						w.push(p)
						continue
					}
					if !media.IsMediaName(p) || media.InModulesDir(p) {
						continue
					}
					if media.MaybeLink(e.Type()) && media.IsLink(p) {
						continue
					}
					if e.Type()&os.ModeSymlink != 0 {
						continue
					}
					fi, err := e.Info()
					if err != nil {
						continue // vanished
					}
					if fi.IsDir() {
						continue // a directory reparse point reported as irregular
					}
					media_++
					s.Checked.Add(1)
					ticks := media.Ticks(fi.ModTime())
					if s.Force {
						s.Found.Add(1)
						send(ctx, out, dedup.Decision{Kind: dedup.New, Path: p, Name: e.Name(), Size: fi.Size(), Ticks: ticks})
						continue
					}
					d, err := s.Checker.Check(p, fi.Size(), ticks)
					if err != nil {
						warn("Could not check %s - %v", p, err)
						d = dedup.Decision{Kind: dedup.New, Path: p, Name: e.Name(), Size: fi.Size(), Ticks: ticks}
					}
					if d.Hashed {
						hashed++
					}
					switch d.Kind {
					case dedup.New:
						s.Found.Add(1)
						send(ctx, out, d)
					case dedup.Touch:
						mu.Lock()
						touches = append(touches, store.PathTicks{Path: d.Path, Ticks: d.Ticks})
						mu.Unlock()
					case dedup.DualBoot:
						if err := s.Checker.Apply(d); err != nil {
							warn("Could not record dual-boot match %s - %v", p, err)
						}
					case dedup.Failed:
						failed++
					}
				}
				w.done()
			}
			mu.Lock()
			sum.Media += media_
			sum.Hashed += hashed
			sum.Failed += failed
			mu.Unlock()
		}()
	}
	wg.Wait()

	if len(touches) > 0 && !s.Force {
		if err := s.Checker.DB.SetTicks(touches); err != nil {
			warn("Could not record file timestamps (next scan will re-verify by hash): %v", err)
		}
	}
	sum.New = int(s.Found.Load())
	sum.Duration = time.Since(start)
	return sum
}

func send(ctx context.Context, out chan<- dedup.Decision, d dedup.Decision) {
	select {
	case out <- d:
	case <-ctx.Done():
	}
}
