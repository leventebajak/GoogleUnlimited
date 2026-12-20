package ui

// KeyKind classifies a key press read from the terminal.
type KeyKind int

const (
	KeyNone KeyKind = iota
	KeyUp
	KeyDown
	KeyEnter
	KeyEsc
	KeyRune // a printable key; the rune is in Key.Rune
)

// Key is one decoded key press.
type Key struct {
	Kind KeyKind
	Rune rune
}

// DecodeKey interprets the bytes delivered by a single raw-mode read as one key
// press. Arrow keys arrive as CSI (ESC [ A) or SS3 (ESC O A) sequences; a lone
// ESC is the Escape key. Only the keys the menus use are recognised; anything
// else is KeyNone or a KeyRune.
func DecodeKey(b []byte) Key {
	if len(b) == 0 {
		return Key{Kind: KeyNone}
	}
	switch b[0] {
	case 0x1b: // ESC
		if len(b) >= 3 && (b[1] == '[' || b[1] == 'O') {
			switch b[2] {
			case 'A':
				return Key{Kind: KeyUp}
			case 'B':
				return Key{Kind: KeyDown}
			}
			return Key{Kind: KeyNone} // other arrows / sequences: ignore
		}
		return Key{Kind: KeyEsc}
	case '\r', '\n':
		return Key{Kind: KeyEnter}
	case 0x03: // Ctrl-C, treated as Escape so the menu can leave
		return Key{Kind: KeyEsc}
	}
	return Key{Kind: KeyRune, Rune: rune(b[0])}
}
