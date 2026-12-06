package tui

import "unicode/utf8"

// KeyCode names a key that is not a printable character.
type KeyCode int

const (
	KeyRune KeyCode = iota
	KeyUp
	KeyDown
	KeyLeft
	KeyRight
	KeyHome
	KeyEnd
	KeyPgUp
	KeyPgDn
	KeyEnter
	KeyEsc
	KeyTab
	KeyBackspace
	KeyDelete
	KeyCtrlC
	KeyCtrlU
)

// Key is one key press: a code, or KeyRune and the character typed.
type Key struct {
	Code KeyCode
	Rune rune
}

// sequences are the escape sequences of the keys used, without the escape:
// CSI ("[") and, in application cursor mode, SS3 ("O").
var sequences = map[string]KeyCode{
	"[A": KeyUp, "[B": KeyDown, "[C": KeyRight, "[D": KeyLeft,
	"OA": KeyUp, "OB": KeyDown, "OC": KeyRight, "OD": KeyLeft,
	"[H": KeyHome, "[F": KeyEnd, "OH": KeyHome, "OF": KeyEnd,
	"[1~": KeyHome, "[4~": KeyEnd, "[7~": KeyHome, "[8~": KeyEnd,
	"[5~": KeyPgUp, "[6~": KeyPgDn, "[3~": KeyDelete,
}

// maxSequence bounds an escape sequence kept for the next read.
const maxSequence = 16

// parseKeys decodes what the terminal sent. An escape before anything but
// "[" or "O" is the Escape key (Alt and a key: the key follows); an unknown
// sequence is dropped whole. rest is what may be the start of a sequence
// cut between two reads, a lone escape included: the caller puts it before
// the next read, or counts a lone escape as the Escape key after a while.
func parseKeys(b []byte) (keys []Key, rest []byte) {
	var out []Key
	for len(b) > 0 {
		c := b[0]
		switch {
		case c == 0x1b:
			if len(b) == 1 {
				return out, b
			}
			if b[1] != '[' && b[1] != 'O' {
				out = append(out, Key{Code: KeyEsc})
				b = b[1:]
				continue
			}
			// The sequence ends at its final byte, 0x40 to 0x7e.
			end := 2
			for end < len(b) && (b[end] < 0x40 || b[end] > 0x7e) {
				end++
			}
			if end >= len(b) {
				if len(b) > maxSequence {
					return out, nil
				}
				return out, b
			}
			if code, ok := sequences[string(b[1:end+1])]; ok {
				out = append(out, Key{Code: code})
			}
			b = b[end+1:]
			continue
		case c == '\r' || c == '\n':
			out = append(out, Key{Code: KeyEnter})
		case c == '\t':
			out = append(out, Key{Code: KeyTab})
		case c == 0x7f || c == 0x08:
			out = append(out, Key{Code: KeyBackspace})
		case c == 0x03:
			out = append(out, Key{Code: KeyCtrlC})
		case c == 0x15:
			out = append(out, Key{Code: KeyCtrlU})
		case c < 0x20:
			// Other control keys mean nothing here.
		default:
			r, n := utf8.DecodeRune(b)
			if r != utf8.RuneError || n > 1 {
				out = append(out, Key{Code: KeyRune, Rune: r})
			}
			b = b[n:]
			continue
		}
		b = b[1:]
	}
	return out, nil
}
