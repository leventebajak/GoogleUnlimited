package uploader

import (
	"fmt"

	"googleunlimited/third_party/gotohp/core"
)

// Prefs are the two gotohp.config preferences the watcher honours.
type Prefs struct {
	SetDateFromFilename bool // set_date_from_filename
	DeleteAfterUpload   bool // delete_from_host
}

// LoadPrefs reads the preferences from the config loaded by LoadAccounts.
func LoadPrefs() Prefs {
	s := (&core.ConfigManager{}).GetSettings()
	return Prefs{SetDateFromFilename: s.SetDateFromFilename, DeleteAfterUpload: s.DeleteFromHost}
}

// SavePrefs writes both preferences to gotohp.config and checks that they
// reached the file (gotohp's setters do not report write errors).
func SavePrefs(p Prefs) error {
	cm := &core.ConfigManager{}
	cm.SetSetDateFromFilename(p.SetDateFromFilename)
	cm.SetDeleteFromHost(p.DeleteAfterUpload)
	if err := core.LoadConfig(core.ConfigPath); err != nil {
		return err
	}
	if got := LoadPrefs(); got != p {
		return fmt.Errorf("could not save the preferences to %s", core.ConfigPath)
	}
	return nil
}
