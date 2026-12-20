package watch

import (
	"context"
	"os"
	"path/filepath"
	"time"

	"googleunlimited/internal/media"
)

// PollInterval is how often the poller checks folder timestamps.
var PollInterval = 3 * time.Second

type dirState struct {
	mtime time.Time
	names map[string]bool
}

// startPoller watches one root by polling folder modification times. Adding,
// removing or renaming an entry updates its folder's time, so only changed
// folders are listed again; entries not seen before are reported.
func (w *Watcher) startPoller(ctx context.Context, root string) {
	w.wg.Add(1)
	go func() {
		defer w.wg.Done()
		dirs := map[string]*dirState{}
		var walk func(dir string, report bool)
		walk = func(dir string, report bool) {
			fi, err := os.Stat(dir)
			if err != nil {
				return
			}
			entries, err := os.ReadDir(dir)
			if err != nil {
				return
			}
			st := &dirState{mtime: fi.ModTime(), names: make(map[string]bool, len(entries))}
			dirs[dir] = st
			for _, e := range entries {
				st.names[e.Name()] = true
				p := filepath.Join(dir, e.Name())
				if e.IsDir() {
					if media.MaybeLink(e.Type()) && media.IsLink(p) {
						continue
					}
					if report {
						w.emit(ctx, p) // the receiver walks a new folder itself
					}
					walk(p, false)
				}
			}
		}
		walk(root, false)

		t := time.NewTicker(PollInterval)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
			for dir, st := range dirs {
				if ctx.Err() != nil {
					return
				}
				fi, err := os.Stat(dir)
				if err != nil {
					delete(dirs, dir)
					continue
				}
				if fi.ModTime().Equal(st.mtime) {
					continue
				}
				st.mtime = fi.ModTime()
				entries, err := os.ReadDir(dir)
				if err != nil {
					continue
				}
				seen := make(map[string]bool, len(entries))
				for _, e := range entries {
					seen[e.Name()] = true
					if st.names[e.Name()] {
						continue
					}
					p := filepath.Join(dir, e.Name())
					if e.IsDir() {
						if media.MaybeLink(e.Type()) && media.IsLink(p) {
							continue
						}
						w.emit(ctx, p)
						walk(p, false)
						continue
					}
					w.emit(ctx, p)
				}
				st.names = seen
			}
		}
	}()
}
