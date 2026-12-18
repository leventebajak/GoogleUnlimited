// Package state is watcher_state.json: what the running watcher is doing,
// rewritten every 2 seconds for the status command. The field names are those
// the PowerShell and bash versions write.
package state

import (
	"encoding/json"
	"os"
	"path/filepath"
	"time"

	"googleunlimited/internal/secure"
)

type Scan struct {
	Active  bool `json:"active"`
	Checked int  `json:"checked"`
	New     int  `json:"new"`
}

type Backlog struct {
	Active           bool  `json:"active"`
	QueuedFiles      int   `json:"queued_files"`
	DoneFiles        int   `json:"done_files"`
	QueuedBytes      int64 `json:"queued_bytes"`
	DoneBytes        int64 `json:"done_bytes"`
	Uploaded         int   `json:"uploaded"`
	AlreadyInLibrary int   `json:"already_in_library"`
	Failed           int   `json:"failed"`
	Waiting          int   `json:"waiting"`
	ETASeconds       *int  `json:"eta_s"`
}

type Upload struct {
	Name       string `json:"name"`
	Files      int    `json:"files"`
	Phase      string `json:"phase"`
	SentBytes  int64  `json:"sent_bytes"`
	TotalBytes int64  `json:"total_bytes"`
	SpeedBps   int64  `json:"speed_bps"`
	ElapsedS   int    `json:"elapsed_s"`
}

type State struct {
	PID           int      `json:"pid"`
	StartedAt     string   `json:"started_at"`
	UpdatedAt     string   `json:"updated_at"`
	Phase         string   `json:"phase"`
	Scan          Scan     `json:"scan"`
	Backlog       Backlog  `json:"backlog"`
	Uploads       []Upload `json:"uploads"`
	RetryQueue    int      `json:"retry_queue"`
	ParallelSlots int      `json:"parallel_slots"`
}

// Write replaces the file atomically (write a temp file, then rename).
func Write(path string, s *State) error {
	s.UpdatedAt = time.Now().Format(time.RFC3339Nano)
	if s.Uploads == nil {
		s.Uploads = []Upload{}
	}
	b, err := json.Marshal(s)
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	secure.OwnerOnly(tmp)
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

// Read loads the file, retrying briefly if it is being replaced.
func Read(path string) (*State, error) {
	var lastErr error
	for i := 0; i < 3; i++ {
		b, err := os.ReadFile(path)
		if err == nil {
			var s State
			if err = json.Unmarshal(b, &s); err == nil {
				return &s, nil
			}
		}
		lastErr = err
		time.Sleep(100 * time.Millisecond)
	}
	return nil, lastErr
}

// Age is how long ago the state was written.
func (s *State) Age() time.Duration {
	t, err := time.Parse(time.RFC3339Nano, s.UpdatedAt)
	if err != nil {
		return 0
	}
	return time.Since(t)
}

// Path returns watcher_state.json in the install folder.
func Path(home string) string { return filepath.Join(home, "watcher_state.json") }
