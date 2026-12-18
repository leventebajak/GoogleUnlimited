//go:build windows

package media

import (
	"os"

	"golang.org/x/sys/windows"
)

// isReparseTagNameSurrogate: set for symlinks, junctions and mount points, which
// stand for another named entity. Cloud-file tags (OneDrive, iCloud) are not.
const nameSurrogateBit = 0x20000000

func isLinkInfo(path string, fi os.FileInfo) bool {
	if fi.Mode()&os.ModeSymlink != 0 {
		return true
	}
	if fi.Mode()&os.ModeIrregular == 0 {
		return false
	}
	// A reparse point other than a symlink: ask for its tag
	return reparseTag(path)&nameSurrogateBit != 0
}

func reparseTag(path string) uint32 {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return 0
	}
	var data windows.Win32finddata
	h, err := windows.FindFirstFile(p, &data)
	if err != nil {
		return 0
	}
	_ = windows.FindClose(h)
	if data.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT == 0 {
		return 0
	}
	return data.Reserved0
}

// openShared opens for reading while letting other programs keep writing or
// deleting the file (os.Open already shares read and write).
func openShared(path string) (*os.File, error) { return os.Open(path) }
