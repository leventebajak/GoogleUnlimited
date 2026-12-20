package ui

import (
	"bytes"
	"strings"
	"testing"
)

// Padding that only fills a row out to a fixed width must not get the row cut
// short with "..." on a narrower terminal.
func TestPanelIgnoresTrailingPadding(t *testing.T) {
	var buf bytes.Buffer
	c := &Console{out: &buf, tty: true} // width 100 when unknown
	c.Panel([]string{"  short row" + strings.Repeat(" ", 150)})
	if strings.Contains(buf.String(), "...") {
		t.Fatalf("padded row was cut: %q", buf.String())
	}
}

// A log line printed while the panel is up goes above it, and the panel is
// drawn again straight away instead of vanishing until the next refresh.
func TestPrintlnKeepsPanel(t *testing.T) {
	var buf bytes.Buffer
	c := &Console{out: &buf, tty: true}
	c.Panel([]string{"  status", "  [###---] row"})
	buf.Reset()
	c.Println("", "Uploaded a.jpg")
	out := buf.String()
	logAt := strings.Index(out, "Uploaded a.jpg")
	panelAt := strings.LastIndex(out, "[###---] row")
	if logAt < 0 || panelAt < logAt {
		t.Fatalf("panel not redrawn below the log line: %q", out)
	}
	if c.panelLines != 2 {
		t.Fatalf("panelLines = %d, want 2", c.panelLines)
	}
	c.ClearPanel()
	buf.Reset()
	c.Println("", "later")
	if strings.Contains(buf.String(), "row") {
		t.Fatalf("cleared panel came back: %q", buf.String())
	}
}
