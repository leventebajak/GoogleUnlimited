//go:build !windows

package media

import "os"

func isLinkInfo(_ string, fi os.FileInfo) bool { return fi.Mode()&os.ModeSymlink != 0 }

func openShared(path string) (*os.File, error) { return os.Open(path) }
