//go:build windows

package media

import (
	"golang.org/x/sys/windows"
)

// LockedForWrite reports whether another program has the file open for writing:
// opening it for reading without sharing write access fails with a sharing
// violation while a writer (a download, a screen recording) holds it.
func LockedForWrite(path string) bool {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return false
	}
	h, err := windows.CreateFile(p, windows.GENERIC_READ, windows.FILE_SHARE_READ, nil,
		windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		return err == windows.ERROR_SHARING_VIOLATION || err == windows.ERROR_LOCK_VIOLATION
	}
	_ = windows.CloseHandle(h)
	return false
}
