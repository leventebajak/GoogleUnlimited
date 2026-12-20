package main

import (
	"fmt"
	"os"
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

// mainHeaderPlain is the title and status block shown above the main menu.
func mainHeaderPlain(s menuState) []string {
	watcher := "stopped"
	if s.Running {
		watcher = "running in the background"
	}
	account := s.Account
	if account == "" {
		account = "none — sign in under Google accounts"
	}
	return []string{
		"  Google Unlimited  " + s.Version,
		"  Watcher     " + watcher,
		"  Account     " + account,
		fmt.Sprintf("  Folders     %d watched", s.Folders),
		"  Auto-start  " + onOff(s.AutoStart),
		"",
	}
}

// mainMenuItems are the selectable choices of the main menu.
func mainMenuItems(s menuState) []ui.MenuItem {
	first := "[1] Start in the background"
	if s.Running {
		first = "[1] Stop the background watcher"
	}
	autostart := "[7] Turn auto-start on"
	if s.AutoStart {
		autostart = "[7] Turn auto-start off"
	}
	return []ui.MenuItem{
		{Key: '1', Label: first},
		{Key: '2', Label: "[2] Run in this window"},
		{Key: '3', Label: "[3] Backup status"},
		{Key: '4', Label: "[4] Activity log"},
		{Key: '5', Label: "[5] Watched folders"},
		{Key: '6', Label: "[6] Google accounts"},
		{Key: '7', Label: autostart},
		{Key: '8', Label: "[8] More: re-scan, preferences"},
		{Key: '0', Label: "[0] Exit"},
	}
}

// mainMenuLines is the numbered main menu used when stdin is not interactive.
func mainMenuLines(s menuState) []string {
	lines := mainHeaderPlain(s)
	for _, it := range mainMenuItems(s) {
		lines = append(lines, "  "+it.Label)
	}
	return lines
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

// headerLines colours a plain header block (and an "" line becomes a rule) the
// way printMenu does, for the interactive arrow menu, and appends a key hint.
func headerLines(plain []string, hint string) []string {
	out := []string{string(ui.Cyan) + rule + string(ui.Reset)}
	for i, l := range plain {
		switch {
		case l == "":
			out = append(out, string(ui.Cyan)+rule+string(ui.Reset))
		case i == 0:
			out = append(out, string(ui.Green)+l+string(ui.Reset))
		default:
			out = append(out, string(ui.Gray)+l+string(ui.Reset))
		}
	}
	return append(out, string(ui.Gray)+"  "+hint+string(ui.Reset))
}

const navHint = "Up/Down move   Enter select   Esc %s"

// pick returns the chosen item's shortcut key. On an interactive terminal it uses
// the arrow-key menu (Esc returns "0", i.e. exit or back); otherwise it prints
// the numbered menu and reads a typed choice.
func (c *cli) pick(plainLines, header []string, items []ui.MenuItem) string {
	if isTerminal() && c.con.IsTerminal() {
		clearScreen()
		if r, ok := c.con.Select(header, items, os.Stdin); ok {
			return string(r)
		}
		return "0"
	}
	c.printMenu(plainLines)
	return prompt("Select an option: ")
}

// col wraps s in colour on an interactive terminal and returns it unchanged
// otherwise, so a header built once suits both the arrow menu and the plain
// fallback. An empty colour returns s unchanged.
func (c *cli) col(color ui.Color, s string) string {
	if color == "" || !c.con.IsTerminal() {
		return s
	}
	return string(color) + s + string(ui.Reset)
}

// pickCustom shows a menu whose header lines are already coloured (via col). It
// returns the chosen item's shortcut; interactively it uses the arrow menu (Esc
// returns "0") and appends a key hint, otherwise it prints the header and items
// and reads a typed choice.
func (c *cli) pickCustom(header []string, items []ui.MenuItem, escLabel string) string {
	if isTerminal() && c.con.IsTerminal() {
		clearScreen()
		h := append(append([]string{}, header...), c.col(ui.Gray, "  "+fmt.Sprintf(navHint, escLabel)))
		if r, ok := c.con.Select(h, items, os.Stdin); ok {
			return string(r)
		}
		return "0"
	}
	clearScreen()
	for _, l := range header {
		c.con.Println("", l)
	}
	for _, it := range items {
		c.con.Println("", "  "+it.Label)
		if it.Desc != "" {
			c.con.Println(ui.Gray, "  "+it.Desc)
		}
	}
	return prompt("Select an option: ")
}

func (c *cli) menu() error {
	for {
		s := c.menuState()
		header := headerLines(mainHeaderPlain(s), fmt.Sprintf(navHint, "exit"))
		var err error
		switch c.pick(mainMenuLines(s), header, mainMenuItems(s)) {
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
			clearScreen()
			err = c.cmdStatus()
		case "4":
			clearScreen()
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

// moreMenuItems is the More menu: the saved preferences and the rare actions.
func moreMenuItems(p uploader.Prefs) []ui.MenuItem {
	return []ui.MenuItem{
		{Key: '1', Label: "[1] Set date from file name: " + onOff(p.SetDateFromFilename),
			Desc: "use dates like IMG_20240131_... instead of the file's modified time"},
		{Key: '2', Label: "[2] Delete after upload: " + onOff(p.DeleteAfterUpload),
			Desc: "remove local files once Google has them"},
		{Key: '3', Label: fmt.Sprintf("[3] Parallel uploads: %d", p.ParallelUploads),
			Desc: fmt.Sprintf("how many files upload at once (%d-%d)", uploader.MinParallel, uploader.MaxParallel)},
		{Key: '4', Label: "[4] Re-scan and upload everything again"},
		{Key: '0', Label: "[0] Back"},
	}
}

// moreMenuLines is the numbered More menu used when stdin is not interactive.
func moreMenuLines(p uploader.Prefs) []string {
	lines := []string{"  More"}
	for _, it := range moreMenuItems(p) {
		lines = append(lines, "  "+it.Label)
		if it.Desc != "" {
			lines = append(lines, "      "+it.Desc)
		}
	}
	return lines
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
		p := uploader.LoadPrefs()
		header := headerLines([]string{"  More"}, fmt.Sprintf(navHint, "back"))
		var err error
		switch choice := c.pick(moreMenuLines(p), header, moreMenuItems(p)); choice {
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
		default:
			continue
		}
		c.report(err)
		c.waitEnter()
	}
}
