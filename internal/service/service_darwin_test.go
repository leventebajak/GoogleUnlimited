//go:build darwin

package service

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestPlistLints(t *testing.T) {
	p := filepath.Join(t.TempDir(), "x.plist")
	text := PlistText("/Users/a b/Photos & more/googleunlimited", "/Users/a b/Photos & more")
	if !strings.Contains(text, "Photos &amp; more") {
		t.Fatal("not escaped")
	}
	os.WriteFile(p, []byte(text), 0o644)
	if out, err := exec.Command("plutil", "-lint", p).CombinedOutput(); err != nil {
		t.Fatalf("plutil: %v %s", err, out)
	}
}
