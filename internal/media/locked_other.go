//go:build !linux && !windows

package media

import (
	"bytes"
	"os/exec"
)

// LockedForWrite asks lsof (part of macOS) whether a process has path open for
// writing. Without lsof the file is treated as not locked.
func LockedForWrite(path string) bool {
	lsof, err := exec.LookPath("lsof")
	if err != nil {
		return false
	}
	out, _ := exec.Command(lsof, "-F", "a", "--", path).Output()
	for _, line := range bytes.Split(out, []byte("\n")) {
		if len(line) >= 2 && line[0] == 'a' && (line[1] == 'w' || line[1] == 'u') {
			return true
		}
	}
	return false
}
