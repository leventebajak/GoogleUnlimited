package main

import (
	"bufio"
	"fmt"
	"os"
	"strconv"
	"strings"

	"googleunlimited/internal/app"
	"googleunlimited/internal/ui"
)

func (c *cli) cmdDirs(args []string) error {
	if len(args) == 0 {
		if isTerminal() {
			return c.dirsMenu()
		}
		args = []string{"list"}
	}
	switch strings.ToLower(args[0]) {
	case "list", "ls":
		c.listDirs()
	case "add":
		if len(args) < 2 {
			return fmt.Errorf("usage: dirs add <folder>")
		}
		c.addDir(strings.Join(args[1:], " "))
	case "remove", "rm":
		if len(args) < 2 {
			return fmt.Errorf("usage: dirs remove <folder or number>")
		}
		if !c.removeDir(strings.Join(args[1:], " ")) {
			return errExit(1)
		}
	case "reset":
		os.Remove(c.paths.WatchDirs)
		c.con.Println(ui.Green, "[OK] Reset watch folders to the default photo folders.")
	default:
		return fmt.Errorf("unknown dirs command %q (list, add, remove, reset)", args[0])
	}
	return nil
}

func (c *cli) listDirs() {
	dirs, custom := app.Configured(c.paths)
	mode := "[Defaults]"
	if custom {
		mode = "[Customized]"
	}
	c.con.Println(ui.Cyan, "GoogleUnlimited Configured Watch Folders "+mode+":")
	for i, d := range dirs {
		note := ""
		if fi, err := os.Stat(d); err != nil || !fi.IsDir() {
			note = " (folder not found)"
		}
		c.con.Println("", fmt.Sprintf("  [%d] %s%s", i+1, d, note))
	}
	if len(dirs) == 0 {
		c.con.Println(ui.Red, "  (No folders configured.)")
	}
}

func (c *cli) addDir(dir string) {
	resolved := app.Resolve(dir)
	dirs, _ := app.Configured(c.paths)
	for _, d := range dirs {
		if app.SameDir(d, resolved) {
			c.con.Println(ui.Yellow, "[INFO] Folder is already in the watch list: "+resolved)
			return
		}
	}
	if err := app.WriteWatchFile(c.paths.WatchDirs, append(dirs, resolved)); err != nil {
		c.con.Println(ui.Red, "[ERROR] "+err.Error())
		return
	}
	c.con.Println(ui.Green, "[OK] Added folder to watch list: "+resolved)
	if fi, err := os.Stat(resolved); err != nil || !fi.IsDir() {
		c.con.Println(ui.Yellow, "     (the folder does not exist yet; it is watched once it does)")
	}
}

func (c *cli) removeDir(target string) bool {
	dirs, _ := app.Configured(c.paths)
	idx := -1
	if n, err := strconv.Atoi(strings.TrimSpace(target)); err == nil && n >= 1 && n <= len(dirs) {
		idx = n - 1
	} else {
		t := app.Resolve(target)
		for i, d := range dirs {
			if app.SameDir(d, t) || app.SameDir(d, strings.Trim(target, `"' `)) {
				idx = i
				break
			}
		}
	}
	if idx < 0 {
		c.con.Println(ui.Red, "[ERROR] Could not find folder to remove: "+target)
		return false
	}
	removed := dirs[idx]
	dirs = append(dirs[:idx], dirs[idx+1:]...)
	if err := app.WriteWatchFile(c.paths.WatchDirs, dirs); err != nil {
		c.con.Println(ui.Red, "[ERROR] "+err.Error())
		return false
	}
	c.con.Println(ui.Green, "[OK] Removed folder from watch list: "+removed)
	return true
}

var stdin = bufio.NewReader(os.Stdin)

func prompt(q string) string {
	fmt.Print(q)
	s, _ := stdin.ReadString('\n')
	return strings.TrimSpace(s)
}

func (c *cli) dirsMenu() error {
	for {
		dirs, custom := app.Configured(c.paths)
		mode := "[Defaults]"
		if custom {
			mode = "[Customized]"
		}
		header := []string{
			c.col(ui.Cyan, rule),
			c.col(ui.Green, "  *  Google Photos Backup Folders Manager"),
			c.col(ui.Gray, "  Config: "+c.paths.WatchDirs+" "+mode),
			c.col(ui.Cyan, rule),
			c.col(ui.Yellow, "Active Backup Folders:"),
		}
		if len(dirs) == 0 {
			header = append(header, c.col(ui.Red, "  (No folders configured! Choose an option below to add folders.)"))
		}
		for _, d := range dirs {
			note := ""
			if fi, err := os.Stat(d); err != nil || !fi.IsDir() {
				note = " (folder not found)"
			}
			header = append(header, "  - "+d+note)
		}
		header = append(header, "", c.col(ui.Cyan, "Quick-Toggle Standard Folders:"))

		std := app.StandardFolders()
		var items []ui.MenuItem
		for _, s := range std {
			if s.Path == "" {
				continue
			}
			on := false
			for _, d := range dirs {
				if app.SameDir(d, s.Path) {
					on = true
				}
			}
			state := "[OFF - Press " + s.Key + " to Add]"
			if on {
				state = "[ON  - Press " + s.Key + " to Remove]"
			}
			items = append(items, ui.MenuItem{
				Key:   rune(s.Key[0]),
				Label: fmt.Sprintf("[%s] %-9s : %s %s", s.Key, s.Label, s.Path, state),
			})
		}
		items = append(items,
			ui.MenuItem{Label: ""}, // spacer: the actions are their own group
			ui.MenuItem{Label: c.col(ui.Cyan, "Actions:")},
			ui.MenuItem{Key: 'T', Label: "[T] Type or paste a folder path"},
			ui.MenuItem{Key: 'R', Label: "[R] Remove a folder"},
			ui.MenuItem{Key: 'X', Label: "[X] Reset to the default photo folders"},
			ui.MenuItem{Key: '0', Label: "[0] Done / Back"},
		)

		choice := strings.ToUpper(c.pickCustom(header, items, "back"))
		switch choice {
		case "0", "":
			if choice == "0" {
				return nil
			}
		case "T":
			if p := strings.Trim(prompt("Enter or paste the full folder path: "), `"' `); p != "" {
				c.addDir(p)
				pause(1)
			}
		case "R":
			if p := strings.Trim(prompt("Full path of the folder to remove: "), `"' `); p != "" {
				c.removeDir(p)
				pause(1)
			}
		case "X":
			os.Remove(c.paths.WatchDirs)
			c.con.Println(ui.Green, "[OK] Reset to the default photo folders.")
			pause(1)
		default:
			for _, s := range std {
				if s.Key != choice || s.Path == "" {
					continue
				}
				on := false
				for _, d := range dirs {
					if app.SameDir(d, s.Path) {
						on = true
					}
				}
				if on {
					c.removeDir(s.Path)
				} else {
					c.addDir(s.Path)
				}
				pause(1)
			}
		}
	}
}
