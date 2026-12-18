//go:build windows

package app

import (
	"os"
	"path/filepath"

	"golang.org/x/sys/windows"
)

func known(id *windows.KNOWNFOLDERID) string {
	p, err := windows.KnownFolderPath(id, 0)
	if err != nil {
		return ""
	}
	return p
}

func oneDrive() string {
	if v := os.Getenv("OneDrive"); v != "" {
		return v
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, "OneDrive")
}

// DefaultDirs are the folders watched when watch_dirs.txt does not exist:
// Pictures, Downloads and cloud photo folders that exist (as WatchAndUpload.ps1).
func DefaultDirs() []string {
	home, _ := os.UserHomeDir()
	return existingDirs([]string{
		known(windows.FOLDERID_Downloads),
		known(windows.FOLDERID_Pictures),
		filepath.Join(home, "Pictures"),
		filepath.Join(home, "Downloads"),
		filepath.Join(home, "OneDrive", "Pictures"),
		filepath.Join(home, "OneDrive", "Pictures", "Camera Roll"),
		filepath.Join(home, "Pictures", "iCloud Photos", "Photos"),
		filepath.Join(home, "Google Drive", "Google Photos"),
		filepath.Join(home, "Google Photos"),
	})
}

// StandardFolders are offered as quick toggles in the folder manager.
func StandardFolders() []StandardFolder {
	return []StandardFolder{
		{"P", "Pictures", known(windows.FOLDERID_Pictures)},
		{"W", "Downloads", known(windows.FOLDERID_Downloads)},
		{"O", "OneDrive", filepath.Join(oneDrive(), "Pictures")},
		{"V", "Videos", known(windows.FOLDERID_Videos)},
		{"D", "Desktop", known(windows.FOLDERID_Desktop)},
		{"M", "Documents", known(windows.FOLDERID_Documents)},
		{"U", "Music", known(windows.FOLDERID_Music)},
	}
}
