// Command googleunlimited watches folders and backs up new photos and videos to
// Google Photos. It replaces WatchAndUpload.ps1 / GoogleUnlimited.bat (Windows)
// and google-unlimited.sh (Linux, macOS) and keeps their files and database.
package main

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"

	"golang.org/x/term"

	"googleunlimited/internal/app"
	"googleunlimited/internal/redact"
	"googleunlimited/internal/ui"
	"googleunlimited/internal/update"
)

// Set at build time with -ldflags "-X main.version=... -X main.updateRepo=owner/name".
var (
	version    = "dev"
	updateRepo = ""
)

// errExit carries an exit code without printing anything more.
type errExit int

func (e errExit) Error() string { return fmt.Sprintf("exit %d", int(e)) }

type cli struct {
	paths app.Paths
	con   *ui.Console
	exe   string
}

func main() {
	code := 0
	if err := realMain(os.Args[1:]); err != nil {
		var ee errExit
		if errors.As(err, &ee) {
			code = int(ee)
		} else {
			fmt.Fprintln(os.Stderr, "Error:", redact.Error(err))
			code = 1
		}
	}
	os.Exit(code)
}

func realMain(args []string) error {
	global := flag.NewFlagSet("googleunlimited", flag.ContinueOnError)
	homeFlag := global.String("home", "", "install folder (default: the folder of this program)")
	global.Usage = func() { printHelp() }
	if err := global.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return errExit(2)
	}
	home, err := app.ResolveHome(*homeFlag)
	if err != nil {
		return err
	}
	exe, _ := os.Executable()
	update.CleanupOld(exe)
	c := &cli{paths: app.For(home), con: ui.NewConsole(os.Stdout), exe: exe}

	rest := global.Args()
	if len(rest) == 0 {
		if term.IsTerminal(int(os.Stdin.Fd())) {
			return c.menu()
		}
		printHelp()
		return nil
	}
	cmd, cargs := strings.ToLower(rest[0]), rest[1:]
	switch cmd {
	case "run", "watch":
		return c.cmdRun(cargs, false)
	case "resync":
		return c.cmdRun(cargs, true)
	case "start", "silent":
		return c.cmdStart(cargs)
	case "stop":
		return c.cmdStop()
	case "status":
		return c.cmdStatus()
	case "logs":
		return c.cmdLogs(cargs)
	case "dirs", "folders":
		return c.cmdDirs(cargs)
	case "creds", "account", "accounts":
		return c.cmdCreds(cargs)
	case "enable":
		return c.cmdEnable()
	case "disable":
		return c.cmdDisable()
	case "update":
		return c.cmdUpdate(cargs)
	case "menu":
		return c.menu()
	case "version", "--version", "-v":
		fmt.Printf("googleunlimited %s (%s)\n", version, buildInfo())
		return nil
	case "help", "-h", "--help":
		printHelp()
		return nil
	default:
		fmt.Fprintf(os.Stderr, "Unknown command %q.\n\n", rest[0])
		printHelp()
		return errExit(2)
	}
}

func printHelp() {
	fmt.Print(`GoogleUnlimited - back up photos and videos to Google Photos

Usage: googleunlimited [--home DIR] <command> [options]

Running it without a command (or double-clicking it) opens the menu.

Watcher
  run [dirs...]          Run the watcher in this window (live progress panel)
      --jobs N             parallel uploads (1-16; default: the saved setting, 3)
      --album NAME         also add uploads to this album
      --account EMAIL      use this account (and make it the active one)
      --force-resync       upload every file again, even if recorded
      --delete, -d         delete each file from this computer after its upload
                           is verified and recorded (kept if it changed meanwhile)
      --scan-threads N     folder scanning threads (default: CPU cores, 2-8)
  start                  Start the watcher in the background (no window)
  stop                   Stop the background watcher (running uploads end with it)
  resync [dirs...]       Same as: run --force-resync
  status                 Backup totals, live activity and failed files
  logs [-n N]            Recent activity log (default 30 entries)

Setup
  dirs [list|add DIR|remove DIR|N|reset]   Watched folders (no argument: manager)
  creds [list|add [-]|set EMAIL|remove EMAIL]  Google accounts
  enable | disable       Start the watcher when you log in (or stop doing so)
  update [--check] [--yes]  Install the latest release (checksum-verified)
  version | help
`)
}

func buildInfo() string {
	if updateRepo == "" {
		return "built from source"
	}
	return "release of " + updateRepo
}

// confirm asks a yes/no question on the terminal (false without one).
func confirm(q string) bool {
	if !term.IsTerminal(int(os.Stdin.Fd())) {
		return false
	}
	fmt.Print(q + " [y/N] ")
	var s string
	fmt.Scanln(&s)
	s = strings.ToLower(strings.TrimSpace(s))
	return s == "y" || s == "yes"
}
