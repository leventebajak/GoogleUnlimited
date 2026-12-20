package main

import (
	"context"
	"flag"
	"fmt"
	"time"

	"googleunlimited/internal/instance"
	"googleunlimited/internal/service"
	"googleunlimited/internal/ui"
	"googleunlimited/internal/update"
)

func (c *cli) cmdEnable() error {
	acc, err := c.loadAccounts()
	if err != nil {
		return err
	}
	if acc == "" {
		c.con.Println(ui.Red, "[ERROR] No active Google account logged in!")
		c.con.Println("", "Sign in before enabling start on login:  googleunlimited creds add")
		return errExit(1)
	}
	r, err := service.Enable(c.exe, c.paths.Home)
	if err != nil {
		return err
	}
	c.con.Println("", "")
	c.con.Println(ui.Green, rule)
	c.con.Println(ui.Green, "  *  Auto-sync will start when you log in.")
	c.con.Println(ui.Green, rule)
	c.con.Println("", "Startup entry:   "+r.Path)
	for _, n := range r.Notes {
		c.con.Println("", n)
	}
	c.con.Println("", "View logs:       googleunlimited logs")
	c.con.Println("", "Disable anytime: googleunlimited disable")
	return nil
}

func (c *cli) cmdDisable() error {
	r, err := service.Disable()
	if err != nil {
		return err
	}
	c.con.Println(ui.Green, "[OK] Removed the startup entry: "+r.Path)
	c.con.Println(ui.Gray, "     A watcher that is running now keeps running; stop it with: googleunlimited stop")
	return nil
}

func (c *cli) cmdUpdate(args []string) error {
	fs := flag.NewFlagSet("update", flag.ContinueOnError)
	checkOnly := fs.Bool("check", false, "only check")
	yes := fs.Bool("yes", false, "do not ask")
	if err := fs.Parse(args); err != nil {
		return errExit(2)
	}
	if updateRepo == "" || version == "dev" {
		c.con.Println(ui.Yellow, "This copy was built from source, so it cannot update itself.")
		c.con.Println("", "Update the source (git pull) and rebuild:  go build ./cmd/googleunlimited")
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	c.con.Println(ui.Cyan, "Checking https://github.com/"+updateRepo+" for a new release...")
	rel, err := update.Check(ctx, updateRepo)
	if err != nil {
		return err
	}
	if !update.Newer(version, rel.Tag) {
		c.con.Println(ui.Green, "[OK] You have the latest version ("+version+").")
		return nil
	}
	c.con.Println(ui.Yellow, "New version available: "+rel.Tag+" (you have "+version+")")
	if *checkOnly {
		return nil
	}
	if !*yes {
		if !isTerminal() {
			c.con.Println("", "Run 'googleunlimited update --yes' to install it.")
			return nil
		}
		if !confirm("Install " + rel.Tag + " now? Your settings, accounts and upload history are kept.") {
			return nil
		}
	}
	c.con.Println(ui.Gray, "Downloading "+rel.Asset+" and checking its SHA-256...")
	bin, err := update.Download(ctx, rel)
	if err != nil {
		return err
	}
	wasRunning := instance.Running(c.paths.Lock) != 0
	if wasRunning {
		c.con.Println(ui.Gray, "Stopping the watcher for the update...")
		if _, err := instance.Stop(c.paths.Home, c.paths.Lock, 15*time.Second); err != nil {
			return err
		}
	}
	if err := update.Install(c.exe, bin); err != nil {
		return fmt.Errorf("install failed, the previous version is unchanged: %w", err)
	}
	c.con.Println(ui.Green, "[OK] Updated to "+rel.Tag+".")
	if wasRunning {
		if err := spawnDetached(c.exe, []string{"--home", c.paths.Home, "run", "--background"}, c.paths.Home); err != nil {
			c.con.Println(ui.Red, "Could not restart the watcher: "+err.Error()+" (run: googleunlimited start)")
		} else {
			c.con.Println(ui.Green, "[OK] Watcher restarted.")
		}
	}
	return nil
}

func clearScreen() {
	if isTerminal() {
		fmt.Print("\x1b[H\x1b[2J")
	}
}

func pause(seconds int) { time.Sleep(time.Duration(seconds) * time.Second) }

func (c *cli) waitEnter() {
	if isTerminal() {
		prompt("\nPress Enter to return to the menu...")
	}
}
