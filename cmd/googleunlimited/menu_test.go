package main

import (
	"regexp"
	"strings"
	"testing"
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
