// Package watch reports files and folders that appear or change under the
// watched folders while the watcher runs.
//
//   - Windows: ReadDirectoryChangesW with subtree watching, one handle per root
//     (the same mechanism as .NET's FileSystemWatcher used before).
//   - Linux: inotify through fsnotify, one watch per folder; new folders are
//     added as they appear. If the inotify watch limit is reached, that root
//     falls back to polling.
//   - macOS (and as fallback): a poller that re-lists only folders whose
//     modification time changed, every 3 seconds. kqueue would need one open
//     file per photo.
//
// Events carry a path only; the receiver decides what it is. Overflow is
// signalled when events may have been lost, so the caller can run a sweep.
package watch

import (
	"context"
	"os"
	"sync"
)

// Logf receives warnings from the watcher.
type Logf func(level, msg string)

// Watcher delivers events until its context ends.
type Watcher struct {
	Events   chan string
	Overflow chan struct{}

	logf Logf
	wg   sync.WaitGroup
}

func newWatcher(logf Logf) *Watcher {
	if logf == nil {
		logf = func(string, string) {}
	}
	return &Watcher{Events: make(chan string, 4096), Overflow: make(chan struct{}, 1), logf: logf}
}

func (w *Watcher) emit(ctx context.Context, path string) {
	select {
	case w.Events <- path:
	case <-ctx.Done():
	}
}

//lint:ignore U1000 used by the Windows and Linux backends
func (w *Watcher) overflow() {
	select {
	case w.Overflow <- struct{}{}:
	default:
	}
}

// Wait blocks until every watcher goroutine has stopped (after ctx ends).
func (w *Watcher) Wait() { w.wg.Wait() }

// ForcePolling makes Start use the poller on every OS (set by tests and the
// GU_WATCH=poll environment variable).
var ForcePolling = os.Getenv("GU_WATCH") == "poll"

// Start watches roots until ctx ends.
func Start(ctx context.Context, roots []string, logf Logf) *Watcher {
	w := newWatcher(logf)
	if ForcePolling {
		for _, r := range roots {
			w.startPoller(ctx, r)
		}
		return w
	}
	startNative(ctx, w, roots)
	return w
}
