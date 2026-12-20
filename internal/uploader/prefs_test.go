package uploader

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"googleunlimited/third_party/gotohp/core"
)

func tempConfig(t *testing.T) string {
	t.Helper()
	cfg := filepath.Join(t.TempDir(), "gotohp.config")
	if err := LoadAccounts(cfg); err != nil {
		t.Fatal(err)
	}
	return cfg
}

func TestPrefsCreateConfig(t *testing.T) {
	cfg := tempConfig(t)
	if err := SavePrefs(Prefs{SetDateFromFilename: true, ParallelUploads: 3}); err != nil {
		t.Fatal(err)
	}
	if err := LoadAccounts(cfg); err != nil {
		t.Fatal(err)
	}
	if got := LoadPrefs(); got != (Prefs{SetDateFromFilename: true, ParallelUploads: 3}) {
		t.Fatalf("LoadPrefs() = %+v", got)
	}
	if runtime.GOOS != "windows" {
		st, err := os.Stat(cfg)
		if err != nil {
			t.Fatal(err)
		}
		if st.Mode().Perm() != 0o600 {
			t.Fatalf("config mode %v, want 0600", st.Mode().Perm())
		}
	}
}

func TestPrefsKeepCredentials(t *testing.T) {
	cfg := tempConfig(t)
	fake := "androidId=1&app=x&client_sig=x&Email=a%40b.c&Token=x&lang=en&service=x"
	if err := (&core.ConfigManager{}).AddCredentials(fake); err != nil {
		t.Fatal(err)
	}
	if err := SavePrefs(Prefs{DeleteAfterUpload: true, ParallelUploads: 3}); err != nil {
		t.Fatal(err)
	}
	if err := LoadAccounts(cfg); err != nil {
		t.Fatal(err)
	}
	emails, selected := Accounts()
	if len(emails) != 1 || emails[0] != "a@b.c" || selected != "a@b.c" {
		t.Fatalf("accounts = %v, selected %q", emails, selected)
	}
	if !LoadPrefs().DeleteAfterUpload {
		t.Fatal("DeleteAfterUpload not saved")
	}
}

func TestNewGotohpUsesDatePref(t *testing.T) {
	g := NewGotohp("", false, Prefs{SetDateFromFilename: true, DeleteAfterUpload: true})
	if !g.opts.SetDateFromFilename {
		t.Fatal("SetDateFromFilename not passed to uploads")
	}
	if g.opts.DeleteFromHost {
		t.Fatal("gotohp must never delete; the watcher does")
	}
}

func TestPrefsParallelUploads(t *testing.T) {
	cfg := tempConfig(t)
	if got := LoadPrefs().ParallelUploads; got != 3 {
		t.Fatalf("default parallel uploads = %d, want 3", got)
	}
	if err := SavePrefs(Prefs{ParallelUploads: 6}); err != nil {
		t.Fatal(err)
	}
	if err := LoadAccounts(cfg); err != nil {
		t.Fatal(err)
	}
	if got := LoadPrefs().ParallelUploads; got != 6 {
		t.Fatalf("saved parallel uploads = %d, want 6", got)
	}
	for _, bad := range []int{0, -1, 17} {
		if err := SavePrefs(Prefs{ParallelUploads: bad}); err == nil {
			t.Errorf("SavePrefs accepted %d parallel uploads", bad)
		}
	}
	if got := LoadPrefs().ParallelUploads; got != 6 {
		t.Fatalf("rejected value changed the setting to %d", got)
	}
}
