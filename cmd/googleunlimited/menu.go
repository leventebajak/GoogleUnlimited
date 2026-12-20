package main

import (
	"fmt"
	"strconv"
	"strings"

	"googleunlimited/internal/app"
	"googleunlimited/internal/instance"
	"googleunlimited/internal/secure"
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
			clearScreen()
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

func onOff(b bool) string {
	if b {
		return "on"
	}
	return "off"
}

// moreMenuLines is the More menu: the two saved preferences and rare actions.
func moreMenuLines(p uploader.Prefs) []string {
	return []string{
		"  More",
		"  [1] Set date from file name: " + onOff(p.SetDateFromFilename),
		"      use dates like IMG_20240131_... instead of the file's modified time",
		"  [2] Delete after upload: " + onOff(p.DeleteAfterUpload),
		"      remove local files once Google has them",
		fmt.Sprintf("  [3] Parallel uploads: %d", p.ParallelUploads),
		fmt.Sprintf("      how many files upload at once (%d-%d)", uploader.MinParallel, uploader.MaxParallel),
		"  [4] Re-scan and upload everything again",
		"  [5] Check for updates",
		"  [0] Back",
	}
}

// togglePref flips preference which (1 = date from file name, 2 = delete
// after upload) and saves it. Turning deletion on needs ask to say yes.
func (c *cli) togglePref(p uploader.Prefs, which int, ask func(string) bool) (uploader.Prefs, error) {
	switch which {
	case 1:
		p.SetDateFromFilename = !p.SetDateFromFilename
	case 2:
		if !p.DeleteAfterUpload && !ask("Delete local files once Google Photos has them?") {
			return p, nil
		}
		p.DeleteAfterUpload = !p.DeleteAfterUpload
	default:
		return p, nil
	}
	return p, uploader.SavePrefs(p)
}

// setParallel saves the number of parallel uploads typed by the user.
func (c *cli) setParallel(p uploader.Prefs, input string) (uploader.Prefs, error) {
	n, err := strconv.Atoi(strings.TrimSpace(input))
	if err != nil || n < uploader.MinParallel || n > uploader.MaxParallel {
		return p, fmt.Errorf("enter a number from %d to %d", uploader.MinParallel, uploader.MaxParallel)
	}
	p.ParallelUploads = n
	return p, uploader.SavePrefs(p)
}

func (c *cli) moreMenu() error {
	if err := uploader.LoadAccounts(c.paths.Config); err != nil {
		return err
	}
	for {
		clearScreen()
		p := uploader.LoadPrefs()
		c.printMenu(moreMenuLines(p))
		var err error
		switch choice := prompt("Select an option: "); choice {
		case "0", "q", "Q", "":
			return nil
		case "1", "2", "3":
			var np uploader.Prefs
			if choice == "3" {
				np, err = c.setParallel(p, prompt(fmt.Sprintf("Parallel uploads (%d-%d): ", uploader.MinParallel, uploader.MaxParallel)))
			} else {
				np, err = c.togglePref(p, int(choice[0]-'0'), confirm)
			}
			secure.OwnerOnly(c.paths.Config)
			if err != nil {
				break
			}
			if np == p || instance.Running(c.paths.Lock) == 0 {
				continue
			}
			c.con.Println(ui.Yellow, "The running watcher picks this up when it next starts.")
			if !confirm("Restart it now?") {
				continue
			}
			if err = c.cmdStop(); err == nil {
				err = c.cmdStart(nil)
			}
		case "4":
			if confirm("Upload every file in the watched folders again, even ones already backed up?") {
				err = c.cmdRun(nil, true)
			}
		case "5":
			err = c.cmdUpdate(nil)
		default:
			continue
		}
		c.report(err)
		c.waitEnter()
	}
}
