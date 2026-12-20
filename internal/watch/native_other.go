//go:build !linux && !windows

package watch

import "context"

// macOS and other systems: poll folder timestamps (see package comment).
func startNative(ctx context.Context, w *Watcher, roots []string) {
	for _, r := range roots {
		w.startPoller(ctx, r)
	}
}
