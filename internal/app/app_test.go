package app

import (
	"os"
	"path/filepath"
	"testing"
)

func TestExpandPath(t *testing.T) {
	t.Setenv("GU_TEST_A", "/data")
	home, _ := os.UserHomeDir()
	cases := map[string]string{
		"$GU_TEST_A/photos":    "/data/photos",
		"${GU_TEST_A}/x":       "/data/x",
		"%GU_TEST_A%\\y":       "/data\\y",
		"$GU_UNKNOWN_VAR/z":    "$GU_UNKNOWN_VAR/z",
		"%GU_UNKNOWN_VAR%":     "%GU_UNKNOWN_VAR%",
		"~/Pictures":           home + "/Pictures",
		"  \"/quoted path\"  ": "/quoted path",
		"$(rm -rf /)":          "$(rm -rf /)",
		"`whoami`":             "`whoami`",
	}
	for in, want := range cases {
		if got := ExpandPath(in); got != want {
			t.Errorf("ExpandPath(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestWatchFileRoundTripAndWatchDirs(t *testing.T) {
	home := t.TempDir()
	p := For(home)
	a := filepath.Join(home, "a")
	b := filepath.Join(home, "b")
	os.MkdirAll(a, 0o755)
	os.MkdirAll(b, 0o755)
	if err := WriteWatchFile(p.WatchDirs, []string{a, filepath.Join(home, "missing"), a}); err != nil {
		t.Fatal(err)
	}
	got, custom := Configured(p)
	if !custom || len(got) != 2 {
		t.Fatalf("Configured = %v %v", got, custom)
	}
	dirs := WatchDirs(p, []string{b})
	if len(dirs) != 2 || dirs[0] != a || dirs[1] != b {
		t.Fatalf("WatchDirs = %v", dirs)
	}
	raw, _ := os.ReadFile(p.WatchDirs)
	if string(raw[:2]) != "# " {
		t.Fatalf("header missing: %q", raw)
	}
}

func TestConfigPathPrefersInstallFolder(t *testing.T) {
	home := t.TempDir()
	os.WriteFile(filepath.Join(home, "gotohp.config"), []byte("x"), 0o600)
	if got := ConfigPath(home); got != filepath.Join(home, "gotohp.config") {
		t.Fatal(got)
	}
}
