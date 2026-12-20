package ui

import (
	"io"
	"strings"
	"testing"
)

func TestSelectSkipsNonSelectable(t *testing.T) {
	items := []MenuItem{
		{Key: '1', Label: "one"},
		{Label: ""},         // spacer
		{Label: "Actions:"}, // heading
		{Key: '2', Label: "two"},
	}
	con := NewPlainConsole(io.Discard)
	// Down from the first selectable skips the spacer and heading to "two".
	if k, ok := con.Select(nil, items, script(down, enter)); k != '2' || !ok {
		t.Errorf("down+enter = (%q,%v), want ('2',true)", k, ok)
	}
	// Up from the first wraps past the non-selectable rows to the last.
	if k, ok := con.Select(nil, items, script(up, enter)); k != '2' || !ok {
		t.Errorf("up+enter = (%q,%v), want ('2',true)", k, ok)
	}
}

func TestDrawMenuColours(t *testing.T) {
	var buf strings.Builder
	c := &Console{out: &buf, tty: true}
	items := []MenuItem{
		{Key: '1', Label: "[1] First", Desc: "the first thing"},
		{Key: '2', Label: "[2] Second"},
	}
	c.drawMenu([]string{"Menu"}, items, 0, 0)
	out := buf.String()
	if !strings.Contains(out, string(Reverse)+"> [1] First"+string(Reset)) {
		t.Errorf("selected row not highlighted:\n%q", out)
	}
	if !strings.Contains(out, string(Gray)+descIndent+"the first thing"+string(Reset)) {
		t.Errorf("description not greyed:\n%q", out)
	}
}

func TestMenuLines(t *testing.T) {
	header := []string{"  Title", ""}
	items := []MenuItem{
		{Key: '1', Label: "[1] First", Desc: "does the first thing"},
		{Key: '2', Label: "[2] Second"},
	}
	got := strings.Join(menuLines(header, items, 1), "\n")
	for _, want := range []string{"  Title", "  [1] First", "      does the first thing", "> [2] Second"} {
		if !strings.Contains(got, want) {
			t.Errorf("menuLines missing %q in:\n%s", want, got)
		}
	}
	if strings.Contains(got, "> [1] First") {
		t.Errorf("item 0 should not be marked selected:\n%s", got)
	}
}

// keyScript feeds one key press per Read, like a terminal delivering one burst
// of bytes per key in raw mode.
type keyScript struct {
	chunks [][]byte
	i      int
}

func (k *keyScript) Read(p []byte) (int, error) {
	if k.i >= len(k.chunks) {
		return 0, io.EOF
	}
	n := copy(p, k.chunks[k.i])
	k.i++
	return n, nil
}

func script(chunks ...[]byte) *keyScript { return &keyScript{chunks: chunks} }

var (
	up    = []byte{0x1b, '[', 'A'}
	down  = []byte{0x1b, '[', 'B'}
	enter = []byte{'\r'}
	esc   = []byte{0x1b}
)

func TestSelect(t *testing.T) {
	items := []MenuItem{
		{Key: '1', Label: "one"},
		{Key: '2', Label: "two"},
		{Key: '3', Label: "three"},
		{Key: '0', Label: "back"},
	}
	con := NewPlainConsole(io.Discard)

	cases := []struct {
		name    string
		in      *keyScript
		wantKey rune
		wantOK  bool
	}{
		{"down down enter", script(down, down, enter), '3', true},
		{"up wraps to last", script(up, enter), '0', true},
		{"enter on first", script(enter), '1', true},
		{"digit shortcut", script([]byte{'2'}), '2', true},
		{"esc leaves", script(esc), 0, false},
		{"q leaves", script([]byte{'q'}), 0, false},
		{"vim j then enter", script([]byte{'j'}, enter), '2', true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			gotKey, gotOK := con.Select([]string{"Menu"}, items, c.in)
			if gotKey != c.wantKey || gotOK != c.wantOK {
				t.Errorf("Select = (%q, %v), want (%q, %v)", gotKey, gotOK, c.wantKey, c.wantOK)
			}
		})
	}
}
