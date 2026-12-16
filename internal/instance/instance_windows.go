//go:build windows

package instance

import (
	"context"
	"errors"
	"os"
	"runtime"
	"strings"

	"golang.org/x/sys/windows"
)

// The locked byte lies far beyond the PID text: Windows locks are mandatory, and
// `status`/`stop` must still be able to read the PID.
const lockOffset = 1 << 20

func lockFile(f *os.File) error {
	ol := windows.Overlapped{Offset: lockOffset}
	return windows.LockFileEx(windows.Handle(f.Fd()), windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY, 0, 1, 0, &ol)
}

func unlockFile(f *os.File) error {
	ol := windows.Overlapped{Offset: lockOffset}
	return windows.UnlockFileEx(windows.Handle(f.Fd()), 0, 1, 0, &ol)
}

// cleanBase is how WatchAndUpload.ps1 turns the install path into an object name.
func cleanBase(home string) string {
	return strings.NewReplacer(`\`, "_", ":", "", " ", "_").Replace(strings.ToLower(strings.TrimRight(home, `\`)))
}

func legacyMutexName(home string) string { return `Local\GoogleUnlimited_Watcher_` + cleanBase(home) }
func stopEventName(home string) string   { return `Local\GoogleUnlimited_Stop_` + cleanBase(home) }

// legacyRunning: the PowerShell watcher holds its mutex; we find out when we
// try to take it in holdLegacy, so nothing to check here.
func legacyRunning(string) string { return "" }

// holdLegacy takes the PowerShell watcher's mutex for as long as this watcher
// runs. A mutex belongs to an OS thread, so it is taken and held on a locked
// thread until release is called.
func holdLegacy(home string) (func(), error) {
	name, err := windows.UTF16PtrFromString(legacyMutexName(home))
	if err != nil {
		return nil, err
	}
	result := make(chan error, 1)
	done := make(chan struct{})
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		h, err := windows.CreateMutex(nil, false, name)
		if err != nil && !errors.Is(err, windows.ERROR_ALREADY_EXISTS) {
			result <- err
			return
		}
		ev, _ := windows.WaitForSingleObject(h, 1000)
		if ev != windows.WAIT_OBJECT_0 && ev != windows.WAIT_ABANDONED {
			windows.CloseHandle(h)
			result <- errors.New("the PowerShell watcher (WatchAndUpload.ps1) is running for this folder; stop it first with: GoogleUnlimited.bat stop")
			return
		}
		result <- nil
		<-done
		windows.ReleaseMutex(h)
		windows.CloseHandle(h)
	}()
	if err := <-result; err != nil {
		return nil, err
	}
	return func() { close(done) }, nil
}

func requestStop(home string, _ int) error {
	name, err := windows.UTF16PtrFromString(stopEventName(home))
	if err != nil {
		return err
	}
	h, err := windows.OpenEvent(windows.EVENT_MODIFY_STATE, false, name)
	if err != nil {
		return nil // no event (yet): Stop falls back to ending the process
	}
	defer windows.CloseHandle(h)
	return windows.SetEvent(h)
}

func kill(pid int) error {
	h, err := windows.OpenProcess(windows.PROCESS_TERMINATE, false, uint32(pid))
	if err != nil {
		return err
	}
	defer windows.CloseHandle(h)
	return windows.TerminateProcess(h, 1)
}

// stopRequests creates the named stop event and cancels the context when set.
func stopRequests(parent context.Context, home string) context.Context {
	name, err := windows.UTF16PtrFromString(stopEventName(home))
	if err != nil {
		return parent
	}
	ev, err := windows.CreateEvent(nil, 1, 0, name)
	if err != nil {
		return parent
	}
	quit, _ := windows.CreateEvent(nil, 1, 0, nil)
	ctx, cancel := context.WithCancel(parent)
	go func() {
		<-ctx.Done()
		windows.SetEvent(quit)
	}()
	go func() {
		defer windows.CloseHandle(ev)
		defer windows.CloseHandle(quit)
		r, _ := windows.WaitForMultipleObjects([]windows.Handle{ev, quit}, false, windows.INFINITE)
		if r == windows.WAIT_OBJECT_0 {
			cancel()
		}
	}()
	return ctx
}
