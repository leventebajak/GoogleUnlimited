//go:build windows

package instance

import (
	"strings"
	"testing"
)

// The PowerShell watcher's mutex is held while the Go watcher runs, and a
// holder of that mutex (the old watcher) blocks the Go watcher.
func TestLegacyMutexExclusion(t *testing.T) {
	home := t.TempDir()
	release, err := holdLegacy(home)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := holdLegacy(home); err == nil || !strings.Contains(err.Error(), "PowerShell watcher") {
		t.Fatalf("second holder not refused: %v", err)
	}
	release()
	r2, err := holdLegacy(home)
	if err != nil {
		t.Fatalf("after release: %v", err)
	}
	r2()
	if got := cleanBase(`C:\Tools\Google Unlimited`); got != "c_tools_google_unlimited" {
		t.Fatalf("cleanBase = %q", got)
	}
}
