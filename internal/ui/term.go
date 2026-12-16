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

// Width is the terminal width (100 when unknown).
func (c *Console) Width() int {
	if f, ok := c.out.(*os.File); ok && c.tty {
		if w, _, err := term.GetSize(int(f.Fd())); err == nil && w > 0 {
			return w
		}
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
	if len(lines) == 0 {
		return
	}
	w := c.Width() - 1
	if w < 40 {
		w = 40
	}
	for i, l := range lines {
		if len([]rune(l)) > w {
			r := []rune(l)
			lines[i] = string(r[:w-3]) + "..."
		}
	}
	io.WriteString(c.out, strings.Join(lines, "\n"))
	c.panelLines = len(lines)
}
