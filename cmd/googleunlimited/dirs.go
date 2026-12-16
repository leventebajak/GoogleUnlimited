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
		clearScreen()
		dirs, custom := app.Configured(c.paths)
		mode := "[Defaults]"
		if custom {
			mode = "[Customized]"
		}
		c.con.Println(ui.Cyan, rule)
		c.con.Println(ui.Green, "  *  Google Photos Backup Folders Manager")
		c.con.Println(ui.Gray, "  Config: "+c.paths.WatchDirs+" "+mode)
		c.con.Println(ui.Cyan, rule)
		c.con.Println(ui.Yellow, "Active Backup Folders:")
		if len(dirs) == 0 {
			c.con.Println(ui.Red, "  (No folders configured! Choose an option below to add folders.)")
		}
		for i, d := range dirs {
			note := ""
			if fi, err := os.Stat(d); err != nil || !fi.IsDir() {
				note = " (folder not found)"
			}
			c.con.Println("", fmt.Sprintf("  [%d] %s%s", i+1, d, note))
		}
		c.con.Println("", "")
		c.con.Println(ui.Cyan, "Quick-Toggle Standard Folders:")
		std := app.StandardFolders()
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
			col := ui.Gray
			if on {
				state, col = "[ON  - Press "+s.Key+" to Remove]", ui.Green
			}
			c.con.Println(col, fmt.Sprintf("  [%s] %-9s : %s %s", s.Key, s.Label, s.Path, state))
		}
		c.con.Println("", "")
		c.con.Println(ui.Cyan, "Actions:")
		c.con.Println("", "  [T] Type or paste a folder path")
		c.con.Println("", "  [R] Remove a folder by number")
		c.con.Println("", "  [X] Reset to the default photo folders")
		c.con.Println(ui.Green, "  [0] Done / Back")
		c.con.Println(ui.Cyan, rule)
		choice := strings.ToUpper(prompt("Select an option: "))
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
			if n := prompt(fmt.Sprintf("Number of the folder to remove [1-%d]: ", len(dirs))); n != "" {
				c.removeDir(n)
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
