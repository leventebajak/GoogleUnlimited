package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"
	"time"

	"googleunlimited/internal/app"
	"googleunlimited/internal/engine"
	"googleunlimited/internal/instance"
	"googleunlimited/internal/secure"
	"googleunlimited/internal/store"
	"googleunlimited/internal/ui"
	"googleunlimited/internal/uploader"
)

// parseInterspersed lets flags come before or after positional arguments.
func parseInterspersed(fs *flag.FlagSet, args []string) ([]string, error) {
	var pos []string
	for {
		if err := fs.Parse(args); err != nil {
			return nil, err
		}
		args = fs.Args()
		if len(args) == 0 {
			return pos, nil
		}
		pos = append(pos, args[0])
		args = args[1:]
	}
}

// loadAccounts loads gotohp.config and makes sure an account is active
// (activating the first one if none is, as the scripts did).
func (c *cli) loadAccounts() (string, error) {
	if err := uploader.LoadAccounts(c.paths.Config); err != nil {
		return "", err
	}
	secure.OwnerOnly(c.paths.Config)
	emails, selected := uploader.Accounts()
	if selected == "" && len(emails) > 0 {
		c.con.Println(ui.Yellow, "  [Auto-Recovery] Activating Google Photos account: "+emails[0])
		if _, err := uploader.SelectAccount(emails[0]); err != nil {
			return "", err
		}
		selected = emails[0]
	}
	return selected, nil
}

func (c *cli) noAccountBox() {
	c.con.Println("", "")
	c.con.Println(ui.Red, "==========================================================")
	c.con.Println(ui.Yellow, "  ACTION REQUIRED: No Google Account Logged In!")
	c.con.Println(ui.Red, "==========================================================")
	c.con.Println(ui.White, "  Sign in to Google Photos first:")
	c.con.Println(ui.Gray, "    googleunlimited creds add")
	c.con.Println(ui.Gray, "  (it asks for the oauth_token cookie; see the README)")
	c.con.Println(ui.Red, "==========================================================")
	c.con.Println("", "")
}

func (c *cli) cmdRun(args []string, force bool) error {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	jobs := fs.Int("jobs", 3, "parallel uploads")
	fs.IntVar(jobs, "j", 3, "parallel uploads")
	album := fs.String("album", "", "album name")
	fs.StringVar(album, "a", "", "album name")
	account := fs.String("account", "", "account")
	forceFlag := fs.Bool("force-resync", false, "upload everything again")
	scanThreads := fs.Int("scan-threads", 0, "scan threads")
	deleteFlag := fs.Bool("delete", false, "delete local files after a verified upload")
	fs.BoolVar(deleteFlag, "d", false, "delete local files after a verified upload")
	fs.Bool("background", false, "internal: started by `start`")
	dirs, err := parseInterspersed(fs, args)
	if err != nil {
		return errExit(2)
	}
	force = force || *forceFlag
	jobsSet := false
	fs.Visit(func(f *flag.Flag) { jobsSet = jobsSet || f.Name == "jobs" || f.Name == "j" })
	if *jobs < 1 || *jobs > 16 {
		c.con.Printf(ui.Yellow, "  [WARN] Invalid --jobs value %d, using 3.", *jobs)
		*jobs = 3
	}

	var up uploader.Uploader
	deleteFromHost := false
	if f := testUploader(); f != nil {
		up = f
	} else {
		if *account != "" {
			if err := uploader.LoadAccounts(c.paths.Config); err != nil {
				return err
			}
			acc, err := uploader.SelectAccount(*account)
			if err != nil {
				return err
			}
			c.con.Println(ui.Cyan, "Setting active Google Photos account to: "+acc)
		}
		acc, err := c.loadAccounts()
		if err != nil {
			return err
		}
		if acc == "" {
			c.noAccountBox()
			return errExit(1)
		}
		c.con.Println(ui.Green, "  Active Account: "+acc)
		prefs := uploader.LoadPrefs()
		up = uploader.NewGotohp(acc, force, prefs)
		deleteFromHost = prefs.DeleteAfterUpload
		*jobs = jobsFor(jobsSet, *jobs, prefs)
		if prefs.SetDateFromFilename {
			c.con.Println(ui.Green, "  Dates from file names: ON")
		}
	}
	// --delete turns it on for this run; delete_from_host in gotohp.config always
	deleteFromHost = deleteFromHost || *deleteFlag

	lock, err := instance.Acquire(c.paths.Home, c.paths.Lock)
	if errors.Is(err, instance.ErrRunning) {
		c.con.Println(ui.Yellow, "Another instance is already running. Exiting.")
		return nil
	}
	if err != nil {
		return err
	}
	defer lock.Release()

	db, err := store.Open(c.paths.DB)
	if err != nil {
		return err
	}
	defer db.Close()

	watchDirs := app.WatchDirs(c.paths, dirs)
	c.banner(watchDirs, *jobs, deleteFromHost, *album)
	if len(watchDirs) == 0 {
		c.con.Println(ui.Red, "No watched folder exists. Add one with: googleunlimited dirs add <folder>")
		return errExit(1)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx = instance.StopRequests(ctx, c.paths.Home)

	eng := engine.New(engine.Config{
		Home: c.paths.Home, WatchDirs: watchDirs, Jobs: *jobs, ScanThreads: *scanThreads,
		Force: force, Album: *album, DeleteFromHost: deleteFromHost,
	}, db, up, c.con)
	return eng.Run(ctx)
}

// jobsFor is --jobs when given, otherwise the saved parallel uploads.
func jobsFor(flagSet bool, flagValue int, p uploader.Prefs) int {
	if flagSet {
		return flagValue
	}
	return p.ParallelUploads
}

func (c *cli) banner(dirs []string, jobs int, del bool, album string) {
	c.con.Println("", "")
	c.con.Println(ui.Cyan, "==========================================================")
	c.con.Println(ui.Green, "  *  Google Photos Auto-Sync ("+version+")")
	c.con.Println(ui.Yellow, "  Location: "+c.paths.Home)
	c.con.Println(ui.Gray, "  Database: "+c.paths.DB)
	c.con.Println(ui.Cyan, "==========================================================")
	c.con.Println(ui.Cyan, "  Watched Folders:")
	for _, d := range dirs {
		c.con.Println(ui.Gray, "    -> "+d)
	}
	c.con.Println(ui.Gray, fmt.Sprintf("  Parallel uploads: %d", jobs))
	if album != "" {
		c.con.Println(ui.Gray, "  Album: "+album)
	}
	if del {
		c.con.Println(ui.Yellow, "  Delete after upload is ON: each file is deleted from this computer once")
		c.con.Println(ui.Yellow, "  Google has it and it is recorded, unless it changed during the upload")
	}
	c.con.Println(ui.Cyan, "==========================================================")
	c.con.Println("", "")
}

// cmdStart launches `run` as a detached background process without a window.
func (c *cli) cmdStart(args []string) error {
	if pid := instance.Running(c.paths.Lock); pid != 0 {
		c.con.Println(ui.Yellow, fmt.Sprintf("The watcher is already running (PID %d).", pid))
		return nil
	}
	if testUploader() == nil {
		acc, err := c.loadAccounts()
		if err != nil {
			return err
		}
		if acc == "" {
			c.noAccountBox()
			return errExit(1)
		}
	}
	runArgs := append([]string{"--home", c.paths.Home, "run", "--background"}, args...)
	if err := spawnDetached(c.exe, runArgs, c.paths.Home); err != nil {
		return fmt.Errorf("could not start the watcher: %w", err)
	}
	for i := 0; i < 100; i++ {
		if pid := instance.Running(c.paths.Lock); pid != 0 {
			c.con.Println(ui.Green, fmt.Sprintf("[OK] Watcher started in the background (PID %d).", pid))
			c.con.Println(ui.Gray, "     Check on it with: googleunlimited status")
			return nil
		}
		time.Sleep(100 * time.Millisecond)
	}
	c.con.Println(ui.Red, "The watcher did not start. See: googleunlimited logs")
	return errExit(1)
}

func (c *cli) cmdStop() error {
	c.con.Println(ui.Cyan, "Stopping the Google Photos background watcher...")
	pid, err := instance.Stop(c.paths.Home, c.paths.Lock, 10*time.Second)
	if err != nil {
		return err
	}
	if pid == 0 {
		c.con.Println(ui.Yellow, "No active watcher was found running.")
		return nil
	}
	c.con.Println(ui.Green, fmt.Sprintf("[OK] Stopped the watcher (PID %d). Uploads in progress were ended with it.", pid))
	return nil
}
