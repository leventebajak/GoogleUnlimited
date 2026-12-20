package engine

import (
	"fmt"
	"os"
	"sort"
	"strings"

	"googleunlimited/internal/state"
	"googleunlimited/internal/ui"
	"googleunlimited/internal/uploader"
)

const barWidth = 14

// sample updates each job's speed from the bytes sent since the last sample.
func (e *Engine) sample() {
	now := e.Now()
	for _, j := range e.jobs {
		dt := now.Sub(j.lastSample).Seconds()
		if dt < 0.5 {
			continue
		}
		sent := j.sent.Load()
		inst := float64(sent-j.lastSent) / dt
		if j.speed == 0 {
			j.speed = inst
		} else {
			j.speed = 0.6*j.speed + 0.4*inst
		}
		j.lastSent, j.lastSample = sent, now
	}
}

func (e *Engine) sortedJobs() []*job {
	out := make([]*job, 0, len(e.jobs))
	for _, j := range e.jobs {
		out = append(out, j)
	}
	sort.Slice(out, func(a, b int) bool { return out[a].slot < out[b].slot })
	return out
}

func phaseOf(j *job) string {
	if p, ok := j.phase.Load().(string); ok {
		return p
	}
	return uploader.PhaseChecking
}

// Column widths of an upload row, fixed so the panel does not jump around.
const (
	nameWidth   = 28
	detailWidth = 47 // "999.99 GB / 999.99 GB  99.9 MB/s  ~99h 59m left"
)

func fit(s string, w int) string {
	r := []rune(s)
	if len(r) > w {
		return string(r[:w-3]) + "..."
	}
	return fmt.Sprintf("%-*s", w, s)
}

func row(bar, pct, name, detail string) string {
	return fmt.Sprintf("  [%s] %4s  %s  %s", bar, pct, fit(name, nameWidth), fit(detail, detailWidth))
}

func jobLine(j *job) string {
	total := float64(j.e.size)
	if total < 1 {
		total = 1
	}
	sent := float64(j.sent.Load())
	ratio := sent / total
	if ratio > 1 {
		ratio = 1
	}
	filled := int(ratio * barWidth)
	bar := strings.Repeat("#", filled) + strings.Repeat("-", barWidth-filled)
	var detail string
	switch phaseOf(j) {
	case uploader.PhaseChecking:
		detail = "checking library..."
	case uploader.PhaseFinishing:
		detail = "finishing..."
	default:
		detail = fmt.Sprintf("%9s / %-9s", ui.Bytes(sent), ui.Bytes(total))
		if j.speed > ui.KB {
			detail += fmt.Sprintf("  %11s  %s", ui.Bytes(j.speed)+"/s", ui.Remaining((total-sent)/j.speed))
		}
	}
	return row(bar, fmt.Sprintf("%.0f%%", ratio*100), j.e.name, detail)
}

// slotLines is one row per upload slot, idle slots included, so the panel
// keeps its height while uploads start and finish.
func slotLines(slots int, jobs map[int]*job) []string {
	lines := make([]string, slots)
	for i := range lines {
		if j := jobs[i]; j != nil {
			lines[i] = jobLine(j)
		} else {
			lines[i] = row(strings.Repeat(" ", barWidth), "", "waiting for a file", "")
		}
	}
	return lines
}

func (e *Engine) backlog() (doneBytes, allBytes int64, speed float64) {
	var activeSent int64
	for _, j := range e.jobs {
		activeSent += j.sent.Load()
		if j.speed > 0 {
			speed += j.speed
		}
	}
	doneBytes = e.stats.DoneBytes + activeSent
	allBytes = e.stats.QueuedBytes
	if doneBytes > allBytes {
		allBytes = doneBytes
	}
	return
}

func (e *Engine) backlogLine() string {
	done, all, speed := e.backlog()
	line := fmt.Sprintf("  Uploading %d of %d files | %s of %s", e.stats.DoneFiles, e.stats.QueuedFiles, ui.Bytes(float64(done)), ui.Bytes(float64(all)))
	if left := all - done; speed > ui.KB && left > 0 {
		line += " | " + ui.Remaining(float64(left)/speed)
	}
	if n := len(e.queue); n > 0 {
		line += fmt.Sprintf(" | %d waiting", n)
	}
	return line
}

// panelVisible: while uploading, scanning or with a file ready to go next, so
// the panel does not vanish between two uploads.
func (e *Engine) panelVisible(scanning bool) bool {
	if len(e.jobs) > 0 || scanning {
		return true
	}
	now := e.Now()
	for _, r := range e.queue {
		if !r.notBefore.After(now) {
			return true
		}
	}
	return false
}

// render draws the live panel (terminal) or a plain progress line every 15 s.
func (e *Engine) render(force bool) {
	now := e.Now()
	if !force && now.Sub(e.lastPanel) < PanelInterval {
		return
	}
	e.lastPanel = now
	e.sample()

	scanning := e.scanActive && e.scanner.Checked.Load() > 0
	if !e.panelVisible(scanning) {
		e.con.ClearPanel()
		return
	}
	// always one status line plus one row per slot: a steady panel
	status := e.backlogLine()
	if scanning {
		status = fmt.Sprintf("  Scanning: %d files checked, %d new so far |%s", e.scanner.Checked.Load(), e.scanner.Found.Load(), strings.TrimPrefix(status, " "))
	}
	lines := append([]string{status}, slotLines(e.slots, e.jobs)...)
	if e.con.IsTerminal() {
		e.con.Panel(lines)
		return
	}
	if now.Sub(e.lastPlain) >= PlainInterval && len(lines) > 0 {
		e.lastPlain = now
		e.con.Println("", strings.TrimSpace(lines[0]))
	}
}

// writeState mirrors the watcher's activity to watcher_state.json every 2 s.
func (e *Engine) writeState(force bool) {
	now := e.Now()
	if !force && now.Sub(e.lastState) < StateInterval {
		return
	}
	e.lastState = now
	done, all, speed := e.backlog()
	busy := e.busy()
	st := &state.State{
		PID:       os.Getpid(),
		StartedAt: e.startedAt.Format("2006-01-02T15:04:05.0000000Z07:00"),
		Phase:     e.phase,
		Scan: state.Scan{
			Active:  e.scanActive,
			Checked: int(e.scanner.Checked.Load()),
			New:     int(e.scanner.Found.Load()),
		},
		Backlog: state.Backlog{
			Active:           busy,
			QueuedFiles:      e.stats.QueuedFiles,
			DoneFiles:        e.stats.DoneFiles,
			QueuedBytes:      e.stats.QueuedBytes,
			DoneBytes:        done,
			Uploaded:         e.stats.Uploaded,
			AlreadyInLibrary: e.stats.AlreadyInLibrary,
			Failed:           e.stats.Failed,
			Waiting:          len(e.queue),
		},
		RetryQueue:    len(e.retry),
		ParallelSlots: e.slots,
	}
	if left := all - done; busy && speed > ui.KB && left > 0 {
		eta := int(float64(left) / speed)
		st.Backlog.ETASeconds = &eta
	}
	for _, j := range e.sortedJobs() {
		st.Uploads = append(st.Uploads, state.Upload{
			Name: j.e.name, Files: 1, Phase: phaseOf(j),
			SentBytes: j.sent.Load(), TotalBytes: j.e.size,
			SpeedBps: int64(j.speed), ElapsedS: int(now.Sub(j.started).Seconds()),
		})
	}
	_ = state.Write(e.StatePath, st)
}
