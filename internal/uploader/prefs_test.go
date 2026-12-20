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
	if err := SavePrefs(Prefs{SetDateFromFilename: true}); err != nil {
		t.Fatal(err)
	}
	if err := LoadAccounts(cfg); err != nil {
		t.Fatal(err)
	}
	if got := LoadPrefs(); got != (Prefs{SetDateFromFilename: true}) {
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
	if err := SavePrefs(Prefs{DeleteAfterUpload: true}); err != nil {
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
