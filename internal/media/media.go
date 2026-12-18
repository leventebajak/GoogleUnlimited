// Package media holds the rules shared by the scanner, the watcher and the upload
// pool: which files are media, how timestamps and hashes are stored, and which
// paths are links that must never be followed.
package media

import (
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Extensions lists the supported media types (lower case, with the dot).
// .svg and .ico are intentionally missing: they are vector graphics and icons.
var Extensions = map[string]bool{
	// Photos
	".jpg": true, ".jpeg": true, ".png": true, ".heic": true, ".heif": true, ".webp": true,
	".gif": true, ".bmp": true, ".tiff": true, ".tif": true, ".jfif": true, ".avif": true,
	// Camera RAW
	".dng": true, ".raw": true, ".cr2": true, ".cr3": true, ".nef": true, ".arw": true,
	".orf": true, ".rw2": true, ".pef": true, ".srw": true, ".raf": true,
	// Video
	".mp4": true, ".mov": true, ".mkv": true, ".avi": true, ".m4v": true, ".3gp": true,
	".3g2": true, ".wmv": true, ".webm": true, ".mpg": true, ".mpeg": true, ".mts": true,
	".m2ts": true, ".ts": true, ".flv": true, ".vob": true,
}

// jpegAliases are JPEG files whose extension Google Photos rejects; they are
// uploaded from a temporary copy named .jpg.
var jpegAliases = map[string]bool{".jfif": true}

// Ext returns the lower-case extension of path, with the dot.
func Ext(path string) string { return strings.ToLower(filepath.Ext(path)) }

// IsMediaName reports whether the file name has a supported media extension.
func IsMediaName(path string) bool { return Extensions[Ext(path)] }

// NeedsJPEGCopy reports whether the file is uploaded from a temporary .jpg copy.
func NeedsJPEGCopy(path string) bool { return jpegAliases[Ext(path)] }

// InModulesDir reports whether path lies in a "Modules" folder, which is never
// uploaded (the Windows install keeps its PowerShell modules there).
func InModulesDir(path string) bool {
	p := filepath.ToSlash(path)
	return strings.Contains(p, "/Modules/")
}

// ticksEpochOffset is 1970-01-01 in .NET ticks (100 ns since 0001-01-01).
const ticksEpochOffset int64 = 621355968000000000

// Ticks converts a modification time to the .NET UTC ticks stored in
// uploads.last_write_ticks by both scripts.
func Ticks(t time.Time) int64 { return t.UnixNano()/100 + ticksEpochOffset }

// TicksTime converts .NET UTC ticks back to a time.
func TicksTime(ticks int64) time.Time {
	return time.Unix(0, (ticks-ticksEpochOffset)*100).UTC()
}

// HashFile returns the lowercase hex SHA-256 of the file, the format stored in
// uploads.content_hash by both scripts.
func HashFile(path string) (string, error) {
	f, err := openShared(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	buf := make([]byte, 1<<20)
	if _, err := io.CopyBuffer(h, f, buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// IsLink reports whether path itself is a symbolic link, junction or mount point.
// Cloud-sync placeholders (OneDrive, iCloud) are reparse points too, but not links.
func IsLink(path string) bool {
	fi, err := os.Lstat(path)
	if err != nil {
		return false
	}
	return isLinkInfo(path, fi)
}

// IsLinkInfo is IsLink for an entry whose Lstat info (or DirEntry info) is known.
func IsLinkInfo(path string, fi os.FileInfo) bool { return isLinkInfo(path, fi) }

// MaybeLink is a cheap pre-check on a DirEntry type: true when the entry might be
// a link and IsLink must be asked.
func MaybeLink(mode os.FileMode) bool {
	return mode&(os.ModeSymlink|os.ModeIrregular) != 0
}
