//go:build linux

package media

import (
	"bufio"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// LockedForWrite reports whether another process has path open for writing.
// It looks through /proc/<pid>/fd of the processes it may inspect (its own user's).
func LockedForWrite(path string) bool {
	target, err := filepath.EvalSymlinks(path)
	if err != nil {
		return false
	}
	self := strconv.Itoa(os.Getpid())
	procs, err := os.ReadDir("/proc")
	if err != nil {
		return false
	}
	for _, p := range procs {
		pid := p.Name()
		if pid == self || pid[0] < '0' || pid[0] > '9' {
			continue
		}
		fdDir := "/proc/" + pid + "/fd"
		fds, err := os.ReadDir(fdDir)
		if err != nil {
			continue
		}
		for _, fd := range fds {
			link, err := os.Readlink(fdDir + "/" + fd.Name())
			if err != nil || link != target {
				continue
			}
			if fdWritable("/proc/" + pid + "/fdinfo/" + fd.Name()) {
				return true
			}
		}
	}
	return false
}

// fdWritable reads the "flags:" line of an fdinfo file (octal open flags).
func fdWritable(fdinfo string) bool {
	f, err := os.Open(fdinfo)
	if err != nil {
		return false
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := sc.Text()
		if !strings.HasPrefix(line, "flags:") {
			continue
		}
		flags, err := strconv.ParseInt(strings.TrimSpace(strings.TrimPrefix(line, "flags:")), 8, 64)
		if err != nil {
			return false
		}
		acc := flags & 3 // O_ACCMODE
		return acc == 1 || acc == 2
	}
	return false
}
