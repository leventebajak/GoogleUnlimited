//go:build !windows

package app

import (
	"os"
	"path/filepath"
)

// DefaultDirs are the folders watched when watch_dirs.txt does not exist (as
// google-unlimited.sh): the ones of these that exist.
func DefaultDirs() []string {
	home, _ := os.UserHomeDir()
	return existingDirs([]string{
		filepath.Join(home, "Pictures"),
		filepath.Join(home, "Downloads"),
		filepath.Join(home, "Google Photos"),
		filepath.Join(home, "OneDrive", "Pictures"),
		filepath.Join(home, "Pictures", "iCloud Photos", "Photos"),
	})
}

// StandardFolders are offered as quick toggles in the folder manager.
func StandardFolders() []StandardFolder {
	home, _ := os.UserHomeDir()
	return []StandardFolder{
		{"P", "Pictures", filepath.Join(home, "Pictures")},
		{"W", "Downloads", filepath.Join(home, "Downloads")},
		{"O", "OneDrive", filepath.Join(home, "OneDrive", "Pictures")},
		{"V", "Videos", filepath.Join(home, "Videos")},
		{"D", "Desktop", filepath.Join(home, "Desktop")},
		{"M", "Documents", filepath.Join(home, "Documents")},
		{"U", "Music", filepath.Join(home, "Music")},
	}
}
