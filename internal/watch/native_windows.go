//go:build windows

package watch

import (
	"context"
	"path/filepath"
	"unsafe"

	"golang.org/x/sys/windows"
)

// One recursive ReadDirectoryChangesW watch per root, with a 64 KB buffer (the
// size the PowerShell watcher used). A zero-byte completion means the buffer
// overflowed and events were lost.
const bufferSize = 64 * 1024

func startNative(ctx context.Context, w *Watcher, roots []string) {
	for _, r := range roots {
		if err := w.watchRoot(ctx, r); err != nil {
			w.logf("WARN", "Could not watch "+r+" - "+err.Error()+"; polling it instead")
			w.startPoller(ctx, r)
		}
	}
}

func (w *Watcher) watchRoot(ctx context.Context, root string) error {
	p, err := windows.UTF16PtrFromString(root)
	if err != nil {
		return err
	}
	h, err := windows.CreateFile(p, windows.FILE_LIST_DIRECTORY,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil,
		windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OVERLAPPED, 0)
	if err != nil {
		return err
	}
	ev, err := windows.CreateEvent(nil, 1, 0, nil)
	if err != nil {
		windows.CloseHandle(h)
		return err
	}
	stop, err := windows.CreateEvent(nil, 1, 0, nil)
	if err != nil {
		windows.CloseHandle(ev)
		windows.CloseHandle(h)
		return err
	}
	const mask = windows.FILE_NOTIFY_CHANGE_FILE_NAME | windows.FILE_NOTIFY_CHANGE_DIR_NAME |
		windows.FILE_NOTIFY_CHANGE_SIZE | windows.FILE_NOTIFY_CHANGE_LAST_WRITE | windows.FILE_NOTIFY_CHANGE_CREATION

	w.wg.Add(2)
	go func() {
		defer w.wg.Done()
		<-ctx.Done()
		windows.SetEvent(stop)
	}()
	go func() {
		defer w.wg.Done()
		defer windows.CloseHandle(h)
		defer windows.CloseHandle(ev)
		defer windows.CloseHandle(stop)
		buf := make([]byte, bufferSize)
		for {
			var ov windows.Overlapped
			ov.HEvent = ev
			windows.ResetEvent(ev)
			if err := windows.ReadDirectoryChanges(h, &buf[0], uint32(len(buf)), true, mask, nil, &ov, 0); err != nil {
				w.logf("WARN", "Stopped watching "+root+" - "+err.Error()+"; the safety sweep will catch new files")
				w.overflow()
				return
			}
			r, _ := windows.WaitForMultipleObjects([]windows.Handle{ev, stop}, false, windows.INFINITE)
			if r == windows.WAIT_OBJECT_0+1 {
				windows.CancelIoEx(h, &ov)
				var n uint32
				windows.GetOverlappedResult(h, &ov, &n, true)
				return
			}
			var n uint32
			if err := windows.GetOverlappedResult(h, &ov, &n, false); err != nil {
				w.logf("WARN", "Stopped watching "+root+" - "+err.Error()+"; the safety sweep will catch new files")
				w.overflow()
				return
			}
			if n == 0 {
				w.logf("WARN", "Folder watcher buffer overflow on "+root+" - running a safety sweep to catch missed files")
				w.overflow()
				continue
			}
			w.parse(ctx, root, buf[:n])
		}
	}()
	return nil
}

func (w *Watcher) parse(ctx context.Context, root string, buf []byte) {
	off := 0
	for {
		if off+12 > len(buf) {
			return
		}
		info := (*windows.FileNotifyInformation)(unsafe.Pointer(&buf[off]))
		nameLen := int(info.FileNameLength) / 2
		namePtr := unsafe.Pointer(&info.FileName)
		name := windows.UTF16ToString(unsafe.Slice((*uint16)(namePtr), nameLen))
		switch info.Action {
		case windows.FILE_ACTION_ADDED, windows.FILE_ACTION_MODIFIED, windows.FILE_ACTION_RENAMED_NEW_NAME:
			w.emit(ctx, filepath.Join(root, name))
		}
		if info.NextEntryOffset == 0 {
			return
		}
		off += int(info.NextEntryOffset)
	}
}
