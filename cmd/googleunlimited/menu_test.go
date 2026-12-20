package main

import (
	"io"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"googleunlimited/internal/ui"
	"googleunlimited/internal/uploader"
)

func mustContain(t *testing.T, text string, want ...string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(text, w) {
			t.Errorf("missing %q in:\n%s", w, text)
		}
	}
}

func TestMainMenuStopped(t *testing.T) {
	text := strings.Join(mainMenuLines(menuState{Account: "a@b.c", Folders: 3}), "\n")
	mustContain(t, text,
		"Watcher     stopped",
		"Account     a@b.c",
		"Folders     3 watched",
		"Auto-start  off",
		"[1] Start in the background",
		"[7] Turn auto-start on",
		"[8] More")
}

func TestMainMenuRunning(t *testing.T) {
	text := strings.Join(mainMenuLines(menuState{Running: true, AutoStart: true, Account: "a@b.c", Folders: 1}), "\n")
	mustContain(t, text,
		"running in the background",
		"[1] Stop the background watcher",
		"[7] Turn auto-start off",
		"Auto-start  on",
		"Folders     1 watched")
}

func TestMainMenuNoAccount(t *testing.T) {
	text := strings.Join(mainMenuLines(menuState{}), "\n")
	mustContain(t, text, "Account     none — sign in under Google accounts")
}

func TestMainMenuSingleDigits(t *testing.T) {
	twoDigits := regexp.MustCompile(`\[\d\d\]`)
	for _, s := range []menuState{{}, {Running: true, AutoStart: true}} {
		for _, l := range mainMenuLines(s) {
			if twoDigits.MatchString(l) {
				t.Errorf("two-digit choice: %q", l)
			}
		}
	}
}

func TestMoreMenuLines(t *testing.T) {
	text := strings.Join(moreMenuLines(uploader.Prefs{SetDateFromFilename: true}), "\n")
	mustContain(t, text,
		"[1] Set date from file name: on",
		"use dates like IMG_20240131_",
		"[2] Delete after upload: off",
		"remove local files once Google has them",
		"[3] Re-scan and upload everything again",
		"[4] Check for updates",
		"[0] Back")
}

func prefsCLI(t *testing.T) *cli {
	t.Helper()
	if err := uploader.LoadAccounts(filepath.Join(t.TempDir(), "gotohp.config")); err != nil {
		t.Fatal(err)
	}
	return &cli{con: ui.NewPlainConsole(io.Discard)}
}

func TestToggleDeleteNeedsConfirm(t *testing.T) {
	c := prefsCLI(t)
	asked := ""
	p, err := c.togglePref(uploader.Prefs{}, 2, func(q string) bool { asked = q; return false })
	if err != nil {
		t.Fatal(err)
	}
	if asked == "" || p.DeleteAfterUpload || uploader.LoadPrefs().DeleteAfterUpload {
		t.Fatalf("declined confirmation still turned delete on (asked %q)", asked)
	}
	p, err = c.togglePref(p, 2, func(string) bool { return true })
	if err != nil {
		t.Fatal(err)
	}
	if !p.DeleteAfterUpload || !uploader.LoadPrefs().DeleteAfterUpload {
		t.Fatal("confirmed delete was not saved")
	}
	// turning it off needs no confirmation
	p, err = c.togglePref(p, 2, nil)
	if err != nil || p.DeleteAfterUpload || uploader.LoadPrefs().DeleteAfterUpload {
		t.Fatalf("turning delete off failed: %v", err)
	}
}

func TestToggleDate(t *testing.T) {
	c := prefsCLI(t)
	p, err := c.togglePref(uploader.Prefs{}, 1, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !p.SetDateFromFilename || !uploader.LoadPrefs().SetDateFromFilename {
		t.Fatal("date preference not saved")
	}
}
