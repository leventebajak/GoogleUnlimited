//go:build darwin

package service

import (
	"bytes"
	"encoding/xml"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
)

const label = "com.googleunlimited.watcher"

func plistPath() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, "Library", "LaunchAgents", label+".plist")
}

func esc(s string) string {
	var b bytes.Buffer
	xml.EscapeText(&b, []byte(s))
	return b.String()
}

// PlistText is the LaunchAgent that runs the watcher in home at login and
// restarts it if it crashes.
func PlistText(exe, home string) string {
	return fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
    <key>Label</key>
    <string>%s</string>
    <key>ProgramArguments</key>
    <array>
        <string>%s</string>
        <string>run</string>
    </array>
    <key>WorkingDirectory</key>
    <string>%s</string>
    <key>RunAtLoad</key>
    <true/>
    <key>KeepAlive</key>
    <dict>
        <key>SuccessfulExit</key>
        <false/>
        <key>Crashed</key>
        <true/>
    </dict>
    <key>ThrottleInterval</key>
    <integer>30</integer>
    <key>StandardOutPath</key>
    <string>/dev/null</string>
    <key>StandardErrorPath</key>
    <string>/dev/null</string>
</dict>
</plist>
`, label, esc(exe), esc(home))
}

func domain() string { return "gui/" + strconv.Itoa(os.Getuid()) }

// Enable writes and loads the LaunchAgent.
func Enable(exe, home string) (Result, error) {
	p := plistPath()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return Result{}, err
	}
	if err := os.WriteFile(p, []byte(PlistText(exe, home)), 0o644); err != nil {
		return Result{}, err
	}
	_ = exec.Command("launchctl", "bootout", domain(), p).Run()
	if out, err := exec.Command("launchctl", "bootstrap", domain(), p).CombinedOutput(); err != nil {
		// Older macOS: fall back to load -w
		if out2, err2 := exec.Command("launchctl", "load", "-w", p).CombinedOutput(); err2 != nil {
			return Result{Path: p}, fmt.Errorf("launchctl: %v %s %s", err, out, out2)
		}
	}
	return Result{Path: p, Notes: []string{"Check status: launchctl list | grep " + label}}, nil
}

// Disable unloads and removes the LaunchAgent.
func Disable() (Result, error) {
	p := plistPath()
	if err := exec.Command("launchctl", "bootout", domain(), p).Run(); err != nil {
		_ = exec.Command("launchctl", "unload", "-w", p).Run()
	}
	if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
		return Result{Path: p}, err
	}
	return Result{Path: p}, nil
}

// Enabled reports whether the plist exists.
func Enabled() bool {
	_, err := os.Stat(plistPath())
	return err == nil
}
