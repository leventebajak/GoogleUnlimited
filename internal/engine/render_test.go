package engine

import (
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"googleunlimited/internal/uploader"
)

func testJob(slot int, name string, size, sent int64, speed float64, phase string) *job {
	j := &job{e: &entry{name: name, size: size}, slot: slot, speed: speed}
	j.sent.Store(sent)
	j.phase.Store(phase)
	return j
}

// Every upload row has the same width, whatever its size, speed or phase, so
// the columns stay put while the numbers change.
func TestJobLineFixedWidth(t *testing.T) {
	jobs := []*job{
		testJob(0, "a.jpg", 900, 10, 0, uploader.PhaseChecking),
		testJob(0, "a-much-longer-file-name-than-fits-here.mp4", 3<<30, 1<<30, 25<<20, uploader.PhaseUploading),
		testJob(0, "b.png", 5<<20, 1<<20, 2048, uploader.PhaseUploading),
		testJob(0, "c.heic", 2<<20, 2<<20, 0, uploader.PhaseFinishing),
		testJob(0, "d.mov", 700<<20, 3<<20, 120<<10, uploader.PhaseUploading),
	}
	want := utf8.RuneCountInString(jobLine(jobs[0]))
	for _, j := range jobs {
		l := jobLine(j)
		if n := utf8.RuneCountInString(l); n != want {
			t.Errorf("width %d, want %d: %q", n, want, l)
		}
	}
}

// The panel shows one row per upload slot, idle ones included, so its height
// does not change as uploads start and finish.
func TestSlotLinesFixedHeight(t *testing.T) {
	one := map[int]*job{1: testJob(1, "x.jpg", 100<<10, 50<<10, 0, uploader.PhaseUploading)}
	lines := slotLines(3, one)
	if len(lines) != 3 {
		t.Fatalf("%d rows for 3 slots: %q", len(lines), lines)
	}
	if !strings.Contains(lines[1], "x.jpg") {
		t.Errorf("slot 1 row should show its file: %q", lines[1])
	}
	for _, i := range []int{0, 2} {
		if !strings.Contains(lines[i], "waiting") {
			t.Errorf("idle slot %d should say waiting: %q", i, lines[i])
		}
		if utf8.RuneCountInString(lines[i]) != utf8.RuneCountInString(lines[1]) {
			t.Errorf("idle row width differs: %q vs %q", lines[i], lines[1])
		}
	}
	if got := len(slotLines(3, nil)); got != 3 {
		t.Fatalf("no jobs: %d rows, want 3", got)
	}
}

// Between two uploads (one finished, the next still waiting in the queue) the
// panel stays up instead of vanishing and coming back.
func TestPanelStaysWhileFilesWait(t *testing.T) {
	now := time.Now()
	e := &Engine{jobs: map[int]*job{}, Now: func() time.Time { return now }}
	if e.panelVisible(false) {
		t.Fatal("idle watcher should show no panel")
	}
	// a file still being copied in is re-checked later; the panel stays up
	e.queue = []*request{{path: "copying.mov", notBefore: now.Add(2 * time.Second)}}
	if !e.panelVisible(false) {
		t.Fatal("panel hidden while a file is still being written")
	}
	e.queue = []*request{{path: "next.jpg"}}
	if !e.panelVisible(false) {
		t.Fatal("panel hidden while a file waits to upload")
	}
	e.queue = nil
	e.jobs[0] = testJob(0, "a.jpg", 10, 1, 0, uploader.PhaseUploading)
	if !e.panelVisible(false) {
		t.Fatal("panel hidden during an upload")
	}
	delete(e.jobs, 0)
	if !e.panelVisible(true) {
		t.Fatal("panel hidden during a scan")
	}
}
