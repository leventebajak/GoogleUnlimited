package main

import (
	"fmt"
	"strings"

	"googleunlimited/internal/app"
	"googleunlimited/internal/instance"
	"googleunlimited/internal/service"
	"googleunlimited/internal/ui"
	"googleunlimited/internal/uploader"
)

// menuState is what the main menu shows in its header and which items it offers.
type menuState struct {
	Version   string
	Running   bool
	Account   string
	Folders   int
	AutoStart bool
}

// menuState reads the current state without changing anything (no account is
// auto-selected and no folder is created).
func (c *cli) menuState() menuState {
	s := menuState{
		Version:   version,
		Running:   instance.Running(c.paths.Lock) != 0,
		AutoStart: service.Enabled(),
	}
	if uploader.LoadAccounts(c.paths.Config) == nil {
		emails, selected := uploader.Accounts()
		s.Account = selected
		if s.Account == "" && len(emails) > 0 {
			s.Account = emails[0] // a run activates the first account
		}
	}
	dirs, _ := app.Configured(c.paths)
	s.Folders = len(dirs)
	return s
}

// mainMenuLines is the main menu: title, status header, then the choices.
func mainMenuLines(s menuState) []string {
	onOff := func(b bool) string {
		if b {
			return "on"
		}
		return "off"
	}
	watcher, first := "stopped", "[1] Start in the background"
	if s.Running {
		watcher, first = "running in the background", "[1] Stop the background watcher"
	}
	account := s.Account
	if account == "" {
		account = "none — sign in under Google accounts"
	}
	autostart := "[7] Turn auto-start on"
	if s.AutoStart {
		autostart = "[7] Turn auto-start off"
	}
	return []string{
		"  Google Unlimited  " + s.Version,
		"  Watcher     " + watcher,
		"  Account     " + account,
		fmt.Sprintf("  Folders     %d watched", s.Folders),
		"  Auto-start  " + onOff(s.AutoStart),
		"",
		"  " + first,
		"  [2] Run in this window",
		"  [3] Backup status",
		"  [4] Activity log",
		"  [5] Watched folders",
		"  [6] Google accounts",
		"  " + autostart,
		"  [8] More: re-scan, preferences, updates",
		"  [0] Exit",
	}
}

func (c *cli) printMenu(lines []string) {
	c.con.Println(ui.Cyan, rule)
	for i, l := range lines {
		switch {
		case i == 0:
			c.con.Println(ui.Green, l)
		case l == "":
			c.con.Println(ui.Cyan, rule)
		case strings.HasPrefix(l, "  ["):
			c.con.Println("", l)
		default:
			c.con.Println(ui.Gray, l)
		}
	}
	c.con.Println(ui.Cyan, rule)
}

func (c *cli) menu() error {
	for {
		clearScreen()
		c.printMenu(mainMenuLines(c.menuState()))
		var err error
		switch prompt("Select an option: ") {
		case "0", "q", "Q":
			return nil
		case "1":
			// re-check: the watcher may have stopped since the menu was drawn
			if instance.Running(c.paths.Lock) != 0 {
				err = c.cmdStop()
			} else {
				err = c.cmdStart(nil)
			}
		case "2":
			err = c.cmdRun(nil, false)
		case "3":
			err = c.cmdStatus()
		case "4":
			err = c.cmdLogs(nil)
		case "5":
			if err = c.cmdDirs(nil); err == nil {
				continue
			}
		case "6":
			if err = c.cmdCreds(nil); err == nil {
				continue
			}
		case "7":
			if service.Enabled() {
				err = c.cmdDisable()
			} else {
				err = c.cmdEnable()
			}
		case "8":
			if err = c.moreMenu(); err == nil {
				continue
			}
		default:
			continue
		}
		c.report(err)
		c.waitEnter()
	}
}

func (c *cli) report(err error) {
	if err == nil {
		return
	}
	if _, ok := err.(errExit); !ok {
		c.con.Println(ui.Red, "Error: "+err.Error())
	}
}

// moreMenu is filled in with the More menu.
func (c *cli) moreMenu() error { return nil }
