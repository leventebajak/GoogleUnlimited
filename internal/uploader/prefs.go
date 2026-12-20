package uploader

import (
	"fmt"

	"googleunlimited/third_party/gotohp/core"
)

// Prefs are the gotohp.config preferences the watcher honours.
type Prefs struct {
	SetDateFromFilename bool // set_date_from_filename
	DeleteAfterUpload   bool // delete_from_host
	ParallelUploads     int  // upload_threads, 1-16
}

// Parallel upload limits; out-of-range saved values read as the default.
const (
	MinParallel     = 1
	MaxParallel     = 16
	DefaultParallel = 3
)

// LoadPrefs reads the preferences from the config loaded by LoadAccounts.
func LoadPrefs() Prefs {
	s := (&core.ConfigManager{}).GetSettings()
	n := s.UploadThreads
	if n < MinParallel || n > MaxParallel {
		n = DefaultParallel
	}
	return Prefs{SetDateFromFilename: s.SetDateFromFilename, DeleteAfterUpload: s.DeleteFromHost, ParallelUploads: n}
}

// SavePrefs writes the preferences to gotohp.config and checks that they
// reached the file (gotohp's setters do not report write errors).
func SavePrefs(p Prefs) error {
	if p.ParallelUploads < MinParallel || p.ParallelUploads > MaxParallel {
		return fmt.Errorf("parallel uploads must be %d-%d", MinParallel, MaxParallel)
	}
	if core.ConfigPath == "" {
		return fmt.Errorf("no config loaded") // LoadAccounts first
	}
	// start from the file as it is now: another window may have changed it
	if err := core.LoadConfig(core.ConfigPath); err != nil {
		return err
	}
	// write only what changed, so untouched values (such as an upload_threads
	// outside 1-16 set in gotohp's own app) stay as they are
	cur := LoadPrefs()
	cm := &core.ConfigManager{}
	if p.ParallelUploads != cur.ParallelUploads {
		cm.SetUploadThreads(p.ParallelUploads)
	}
	if p.SetDateFromFilename != cur.SetDateFromFilename {
		cm.SetSetDateFromFilename(p.SetDateFromFilename)
	}
	if p.DeleteAfterUpload != cur.DeleteAfterUpload {
		cm.SetDeleteFromHost(p.DeleteAfterUpload)
	}
	if err := core.LoadConfig(core.ConfigPath); err != nil {
		return err
	}
	if got := LoadPrefs(); got != p {
		return fmt.Errorf("could not save the preferences to %s", core.ConfigPath)
	}
	return nil
}
