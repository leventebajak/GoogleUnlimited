package ui

import (
	"fmt"
	"io"
	"os"
	"strings"
	"sync"

	"golang.org/x/term"
)

// Console writes permanent lines and an in-place panel. Without a terminal it
// writes plain lines and no colour.
type Console struct {
	mu         sync.Mutex
	out        io.Writer
	tty        bool
	panelLines int
	panel      []string // last panel drawn, redrawn after each permanent line
}

// NewConsole wraps f; colour and the panel are used when f is a terminal.
func NewConsole(f *os.File) *Console {
	tty := term.IsTerminal(int(f.Fd()))
	if tty {
		tty = enableVT(f)
	}
	return &Console{out: f, tty: tty}
}

// NewPlainConsole writes plain text to w (tests, logs).
func NewPlainConsole(w io.Writer) *Console { return &Console{out: w} }

// IsTerminal reports whether the panel and colours are used.
func (c *Console) IsTerminal() bool { return c.tty }

// termSize is the terminal's columns and rows (0 when unknown); a variable so
// tests can pretend to be a small terminal.
var termSize = func(c *Console) (int, int) {
	if f, ok := c.out.(*os.File); ok && c.tty {
		if w, h, err := term.GetSize(int(f.Fd())); err == nil {
			return w, h
		}
	}
	return 0, 0
}

// Width is the terminal width (100 when unknown).
func (c *Console) Width() int {
	if w, _ := termSize(c); w > 0 {
		return w
	}
	return 100
}

func (c *Console) paint(col Color, s string) string {
	if !c.tty || col == "" {
		return s
	}
	return string(col) + s + string(Reset)
}

// Println prints a permanent line in colour, above the panel.
func (c *Console) Println(col Color, s string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.clearLocked()
	fmt.Fprintln(c.out, c.paint(col, s))
	c.drawLocked()
}

// Printf is Println with formatting.
func (c *Console) Printf(col Color, format string, a ...any) {
	c.Println(col, fmt.Sprintf(format, a...))
}

func (c *Console) clearLocked() {
	if c.panelLines <= 0 {
		return
	}
	var b strings.Builder
	b.WriteString("\r\x1b[2K")
	for i := 1; i < c.panelLines; i++ {
		b.WriteString("\x1b[1A\x1b[2K")
	}
	b.WriteString("\r")
	io.WriteString(c.out, b.String())
	c.panelLines = 0
}

// ClearPanel removes the panel.
func (c *Console) ClearPanel() {
	c.mu.Lock()
	c.clearLocked()
	c.panel = nil
	c.mu.Unlock()
}

// Panel redraws the panel in place (terminal only).
func (c *Console) Panel(lines []string) {
	if !c.tty {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.clearLocked()
	c.panel = append(c.panel[:0], lines...)
	c.drawLocked()
}

func (c *Console) drawLocked() {
	if len(c.panel) == 0 {
		return
	}
	w := c.Width() - 1
	if w < 40 {
		w = 40
	}
	rows := c.panel
	// a panel taller than the terminal cannot be erased; keep the top part
	if _, h := termSize(c); h > 1 && len(rows) > h-1 {
		rows = rows[:h-1]
	}
	out := make([]string, len(rows))
	for i, l := range rows {
		l = strings.TrimRight(l, " ") // padding must not cause a cut
		if r := []rune(l); len(r) > w {
			l = string(r[:w-3]) + "..."
		}
		out[i] = l
	}
	io.WriteString(c.out, strings.Join(out, "\n"))
	c.panelLines = len(out)
}
