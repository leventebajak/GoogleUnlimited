// Package ui formats sizes and times and draws the live terminal panel.
package ui

import (
	"fmt"
	"math"
)

const (
	KB = 1024.0
	MB = 1024 * KB
	GB = 1024 * MB
)

// Bytes formats a size like the scripts: "512 KB", "3.4 MB", "1.25 GB".
func Bytes(b float64) string {
	switch {
	case b >= GB:
		return fmt.Sprintf("%.2f GB", b/GB)
	case b >= MB:
		return fmt.Sprintf("%.1f MB", b/MB)
	default:
		return fmt.Sprintf("%.0f KB", b/KB)
	}
}

// Remaining formats a time left: "~1h 5m left", "~3m 20s left", "~12s left".
func Remaining(sec float64) string {
	s := int(math.Round(sec))
	switch {
	case s >= 3600:
		return fmt.Sprintf("~%dh %dm left", s/3600, (s%3600)/60)
	case s >= 60:
		return fmt.Sprintf("~%dm %ds left", s/60, s%60)
	case s > 0:
		return fmt.Sprintf("~%ds left", s)
	default:
		return "finishing..."
	}
}

// Colours (ANSI). Disabled when output is not a terminal.
type Color string

const (
	Reset  Color = "\x1b[0m"
	Red    Color = "\x1b[31m"
	Green  Color = "\x1b[32m"
	Yellow Color = "\x1b[33m"
	Cyan   Color = "\x1b[36m"
	Gray   Color = "\x1b[90m"
	White  Color = "\x1b[97m"

	Reverse Color = "\x1b[7m" // swap fg/bg, for the highlighted menu row
)
