//go:build windows

package service

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/go-ole/go-ole"
	"github.com/go-ole/go-ole/oleutil"
)

func TestWriteShortcut(t *testing.T) {
	dir := t.TempDir()
	lnk := filepath.Join(dir, "GoogleUnlimited.lnk")
	target := filepath.Join(dir, "my install", "googleunlimited.exe")
	os.MkdirAll(filepath.Dir(target), 0o755)
	os.WriteFile(target, []byte("x"), 0o755)
	if err := writeShortcut(lnk, target, "start", filepath.Dir(target)); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(lnk); err != nil {
		t.Fatal(err)
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	ole.CoInitializeEx(0, ole.COINIT_APARTMENTTHREADED)
	defer ole.CoUninitialize()
	u, _ := oleutil.CreateObject("WScript.Shell")
	defer u.Release()
	sh, _ := u.QueryInterface(ole.IID_IDispatch)
	defer sh.Release()
	v, err := oleutil.CallMethod(sh, "CreateShortcut", lnk)
	if err != nil {
		t.Fatal(err)
	}
	sc := v.ToIDispatch()
	defer sc.Release()
	tp, _ := oleutil.GetProperty(sc, "TargetPath")
	args, _ := oleutil.GetProperty(sc, "Arguments")
	a, errA := os.Stat(tp.ToString())
	b, _ := os.Stat(target)
	if errA != nil || !os.SameFile(a, b) || args.ToString() != "start" {
		t.Fatalf("shortcut: %q %q", tp.ToString(), args.ToString())
	}
}
