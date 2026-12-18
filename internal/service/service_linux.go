//go:build linux

package service

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strings"
)

const unitName = "google-unlimited.service"

func unitPath() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".config", "systemd", "user", unitName)
}

// UnitText is the systemd user unit that runs the watcher in home.
func UnitText(exe, home string) string {
	return fmt.Sprintf(`[Unit]
Description=Google Photos Unlimited Auto-Sync Watcher
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
WorkingDirectory=%s
ExecStart=%s run
Restart=on-failure
RestartSec=10
KillMode=mixed

[Install]
WantedBy=default.target
`, home, systemdQuote(exe))
}

func systemdQuote(s string) string {
	if !strings.ContainsAny(s, " \t\"\\") {
		return s
	}
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s) + `"`
}

func systemctl(args ...string) error {
	out, err := exec.Command("systemctl", append([]string{"--user"}, args...)...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("systemctl --user %s: %v %s", strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return nil
}

// Enable writes and starts the user service.
func Enable(exe, home string) (Result, error) {
	if _, err := exec.LookPath("systemctl"); err != nil {
		return Result{}, errors.New("systemctl not found: this Linux does not use systemd. Add '" + exe + " run' to your desktop autostart or cron (@reboot) instead")
	}
	p := unitPath()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return Result{}, err
	}
	if err := os.WriteFile(p, []byte(UnitText(exe, home)), 0o644); err != nil {
		return Result{}, err
	}
	for _, args := range [][]string{{"daemon-reload"}, {"enable", unitName}, {"restart", unitName}} {
		if err := systemctl(args...); err != nil {
			return Result{Path: p}, err
		}
	}
	r := Result{Path: p, Notes: []string{"Status check: systemctl --user status " + unitName}}
	if _, err := exec.LookPath("loginctl"); err == nil {
		if u, err := user.Current(); err == nil {
			_ = exec.Command("loginctl", "enable-linger", u.Username).Run()
		}
	}
	return r, nil
}

// Disable stops and removes the user service.
func Disable() (Result, error) {
	p := unitPath()
	if _, err := exec.LookPath("systemctl"); err == nil {
		_ = systemctl("stop", unitName)
		_ = systemctl("disable", unitName)
	}
	if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
		return Result{Path: p}, err
	}
	if _, err := exec.LookPath("systemctl"); err == nil {
		_ = systemctl("daemon-reload")
	}
	return Result{Path: p}, nil
}

// Enabled reports whether the unit file exists.
func Enabled() bool {
	_, err := os.Stat(unitPath())
	return err == nil
}
