// Package service turns start-on-login on and off: a shortcut in the Windows
// Startup folder, a systemd user service on Linux, a launchd agent on macOS.
// The names are those the script versions used, so enabling from the Go
// version replaces an entry made by the scripts.
package service

// Result describes what Enable or Disable did, for the user.
type Result struct {
	Path  string   // the shortcut, unit or plist
	Notes []string // extra lines to show
}
