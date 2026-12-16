//go:build linux

package watch

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"syscall"

	"github.com/fsnotify/fsnotify"

	"googleunlimited/internal/media"
)

func startNative(ctx context.Context, w *Watcher, roots []string) {
	fw, err := fsnotify.NewWatcher()
	if err != nil {
		w.logf("WARN", "inotify unavailable ("+err.Error()+"); polling the watched folders instead")
		for _, r := range roots {
			w.startPoller(ctx, r)
		}
		return
	}
	limited := false
	// addTree watches dir and its subfolders; false when the watch limit is hit
	var addTree func(dir string) bool
	addTree = func(dir string) bool {
		if err := fw.Add(dir); err != nil {
			if errors.Is(err, syscall.ENOSPC) {
				return false
			}
			return true // unreadable folder: skip it
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			return true
		}
		for _, e := range entries {
			if !e.IsDir() {
				continue
			}
			p := filepath.Join(dir, e.Name())
			if media.MaybeLink(e.Type()) && media.IsLink(p) {
				continue
			}
			if !addTree(p) {
				return false
			}
		}
		return true
	}
	for _, r := range roots {
		if !addTree(r) {
			limited = true
			w.logf("WARN", "inotify watch limit reached (fs.inotify.max_user_watches); polling "+r+" instead")
			w.startPoller(ctx, r)
		}
	}

	w.wg.Add(1)
	go func() {
		defer w.wg.Done()
		defer fw.Close()
		for {
			select {
			case <-ctx.Done():
				return
			case ev, ok := <-fw.Events:
				if !ok {
					return
				}
				if !ev.Has(fsnotify.Create) && !ev.Has(fsnotify.Write) {
					continue
				}
				if ev.Has(fsnotify.Create) {
					if fi, err := os.Lstat(ev.Name); err == nil && fi.IsDir() && !media.IsLinkInfo(ev.Name, fi) {
						if !limited && !addTree(ev.Name) {
							limited = true
							w.logf("WARN", "inotify watch limit reached; new folders are found by the safety sweep")
						}
					}
				}
				w.emit(ctx, ev.Name)
			case err, ok := <-fw.Errors:
				if !ok {
					return
				}
				if errors.Is(err, fsnotify.ErrEventOverflow) {
					w.logf("WARN", "inotify event queue overflow - running a safety sweep to catch missed files")
					w.overflow()
				}
			}
		}
	}()
}
