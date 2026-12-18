//go:build windows

package service

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"

	"github.com/go-ole/go-ole"
	"github.com/go-ole/go-ole/oleutil"
	"golang.org/x/sys/windows"
)

const shortcutName = "GoogleUnlimited.lnk"

// ShortcutPath is the Startup-folder shortcut.
func ShortcutPath() (string, error) {
	dir, err := windows.KnownFolderPath(windows.FOLDERID_Startup, 0)
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, shortcutName), nil
}

// Enable writes the Startup shortcut: `<exe> start`, minimised, in home.
func Enable(exe, home string) (Result, error) {
	path, err := ShortcutPath()
	if err != nil {
		return Result{}, err
	}
	if err := writeShortcut(path, exe, "start", home); err != nil {
		return Result{}, err
	}
	return Result{Path: path}, nil
}

// Disable removes the Startup shortcut.
func Disable() (Result, error) {
	path, err := ShortcutPath()
	if err != nil {
		return Result{}, err
	}
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return Result{}, err
	}
	return Result{Path: path}, nil
}

// Enabled reports whether the shortcut exists.
func Enabled() bool {
	p, err := ShortcutPath()
	if err != nil {
		return false
	}
	_, err = os.Stat(p)
	return err == nil
}

func writeShortcut(path, target, args, workDir string) (err error) {
	// COM objects belong to the OS thread that initialised COM
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if err := ole.CoInitializeEx(0, ole.COINIT_APARTMENTTHREADED); err != nil {
		if oe, ok := err.(*ole.OleError); !ok || oe.Code() != 1 { // S_FALSE: already initialised
			return err
		}
	}
	defer ole.CoUninitialize()
	unknown, err := oleutil.CreateObject("WScript.Shell")
	if err != nil {
		return fmt.Errorf("create shell object: %w", err)
	}
	defer unknown.Release()
	shell, err := unknown.QueryInterface(ole.IID_IDispatch)
	if err != nil {
		return err
	}
	defer shell.Release()
	v, err := oleutil.CallMethod(shell, "CreateShortcut", path)
	if err != nil {
		return err
	}
	sc := v.ToIDispatch()
	defer sc.Release()
	// Order matters: the shell resolves TargetPath, so set it first
	props := []struct {
		name string
		val  any
	}{
		{"TargetPath", target},
		{"Arguments", args},
		{"WorkingDirectory", workDir},
		{"Description", "Google Photos Unlimited Auto-Sync Watcher"},
		{"WindowStyle", 7}, // minimised: the program detaches and closes its window
	}
	for _, p := range props {
		if _, err := oleutil.PutProperty(sc, p.name, p.val); err != nil {
			return fmt.Errorf("set %s: %w", p.name, err)
		}
	}
	_, err = oleutil.CallMethod(sc, "Save")
	return err
}
