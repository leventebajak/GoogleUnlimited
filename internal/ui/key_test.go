package ui

import "testing"

func TestDecodeKey(t *testing.T) {
	cases := []struct {
		name string
		in   []byte
		want Key
	}{
		{"up csi", []byte{0x1b, '[', 'A'}, Key{Kind: KeyUp}},
		{"down csi", []byte{0x1b, '[', 'B'}, Key{Kind: KeyDown}},
		{"up ss3", []byte{0x1b, 'O', 'A'}, Key{Kind: KeyUp}},
		{"down ss3", []byte{0x1b, 'O', 'B'}, Key{Kind: KeyDown}},
		{"enter cr", []byte{'\r'}, Key{Kind: KeyEnter}},
		{"enter lf", []byte{'\n'}, Key{Kind: KeyEnter}},
		{"esc alone", []byte{0x1b}, Key{Kind: KeyEsc}},
		{"ctrl-c", []byte{0x03}, Key{Kind: KeyEsc}},
		{"digit", []byte{'3'}, Key{Kind: KeyRune, Rune: '3'}},
		{"letter", []byte{'q'}, Key{Kind: KeyRune, Rune: 'q'}},
		{"empty", nil, Key{Kind: KeyNone}},
		{"left ignored", []byte{0x1b, '[', 'D'}, Key{Kind: KeyNone}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := DecodeKey(c.in); got != c.want {
				t.Errorf("DecodeKey(%v) = %+v, want %+v", c.in, got, c.want)
			}
		})
	}
}
