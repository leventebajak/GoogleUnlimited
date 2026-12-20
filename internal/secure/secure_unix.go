//go:build !windows

package secure

import "os"

func ownerOnly(path string) {
	if _, err := os.Stat(path); err == nil {
		_ = os.Chmod(path, 0o600)
	}
}
