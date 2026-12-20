package ui

import (
	"io"
	"os"
	"strings"
	"unicode"

	"golang.org/x/term"
)

// MenuItem is one selectable row of a Select menu. Key is both the one-key
// shortcut and the value Select returns when the row is chosen; Label is the
// visible text; Desc is an optional dimmer second line.
type MenuItem struct {
	Key   rune
	Label string
	Desc  string
}

// descIndent prefixes an item's description line; drawMenu greys lines with it.
const descIndent = "      "

// menuLines renders the menu as plain text: the header, then each item. The
// selected item is marked with "> ", the rest with "  ".
func menuLines(header []string, items []MenuItem, selected int) []string {
	out := append([]string{}, header...)
	for i, it := range items {
		marker := "  "
		if i == selected {
			marker = "> "
		}
		out = append(out, marker+it.Label)
		if it.Desc != "" {
			out = append(out, descIndent+it.Desc)
		}
	}
	return out
}

// Select shows an interactive, arrow-key menu and returns the chosen item's Key
// with ok true. ok is false when the user leaves with Esc, q, or Ctrl-C. Up/Down
// (or k/j) move the highlight, Enter chooses, and an item's shortcut rune chooses
// it directly. It reads key presses from in, putting it in raw mode for the
// duration when it is a terminal.
func (c *Console) Select(header []string, items []MenuItem, in io.Reader) (rune, bool) {
	if len(items) == 0 {
		return 0, false
	}
	if f, ok := in.(*os.File); ok && term.IsTerminal(int(f.Fd())) {
		if old, err := term.MakeRaw(int(f.Fd())); err == nil {
			defer term.Restore(int(f.Fd()), old)
		}
	}
	sel, prev := 0, 0
	buf := make([]byte, 16)
	for {
		prev = c.drawMenu(header, items, sel, prev)
		n, err := in.Read(buf)
		if err != nil {
			return 0, false
		}
		switch k := DecodeKey(buf[:n]); k.Kind {
		case KeyUp:
			sel = (sel - 1 + len(items)) % len(items)
		case KeyDown:
			sel = (sel + 1) % len(items)
		case KeyEnter:
			return items[sel].Key, true
		case KeyEsc:
			return 0, false
		case KeyRune:
			// a defined shortcut wins; otherwise j/k move and q leaves
			if it, ok := matchShortcut(items, k.Rune); ok {
				return it, true
			}
			switch k.Rune {
			case 'k', 'K':
				sel = (sel - 1 + len(items)) % len(items)
			case 'j', 'J':
				sel = (sel + 1) % len(items)
			case 'q', 'Q':
				return 0, false
			}
		}
	}
}

// matchShortcut returns the item whose Key equals r (ignoring case) and true.
func matchShortcut(items []MenuItem, r rune) (rune, bool) {
	for _, it := range items {
		if unicode.ToLower(it.Key) == unicode.ToLower(r) {
			return it.Key, true
		}
	}
	return 0, false
}

// drawMenu paints the menu in place: it moves the cursor up over the prev lines,
// then rewrites every line (clearing each first). It returns the line count.
// Raw mode disables newline translation, so lines are joined with CRLF.
func (c *Console) drawMenu(header []string, items []MenuItem, sel, prev int) int {
	lines := menuLines(header, items, sel)
	var b strings.Builder
	b.WriteString("\r")
	for i := 1; i < prev; i++ {
		b.WriteString("\x1b[1A")
	}
	for i, l := range lines {
		switch {
		case c.tty && strings.HasPrefix(l, "> "):
			l = string(Reverse) + l + string(Reset)
		case c.tty && strings.HasPrefix(l, descIndent):
			l = string(Gray) + l + string(Reset)
		}
		b.WriteString("\x1b[2K")
		b.WriteString(l)
		if i < len(lines)-1 {
			b.WriteString("\r\n")
		}
	}
	io.WriteString(c.out, b.String())
	return len(lines)
}
