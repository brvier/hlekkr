package tui

import (
	"bytes"
	"slices"
	"unicode/utf8"
)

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
	KeyPaste
)

// Key is one key press: a code, or KeyRune and the character typed. A text
// that the terminal says was pasted is one too: KeyPaste and the text.
type Key struct {
	Code KeyCode
	Rune rune
	Text string
}

// text tells whether the key is a pasted text, or could be a part of one.
func (k Key) text() bool {
	return k.Code == KeyRune || k.Code == KeyEnter || k.Code == KeyTab || k.Code == KeyPaste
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
// sequence is dropped whole. rest is what may be the start of a sequence, or
// of a character, cut between two reads, a lone escape included: the caller
// puts it before the next read.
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
			if !utf8.FullRune(b) {
				return out, b
			}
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

// What a terminal sends around a pasted text, once asked to (bracketed paste).
const (
	pasteStart = "\x1b[200~"
	pasteEnd   = "\x1b[201~"
)

// maxPaste is, in bytes, how much of a pasted text is kept at least. It is
// more than a prompt takes, which refuses what is too long instead of cutting
// it.
const maxPaste = 64 << 10

// keyReader turns what a terminal sends, read by read, into keys.
type keyReader struct {
	rest    []byte // a sequence or a character that is not complete
	pasting bool
	pasted  []byte
}

// read decodes b, which follows what was read before.
func (r *keyReader) read(b []byte) (keys []Key) {
	b, r.rest = slices.Concat(r.rest, b), nil
	for {
		if !r.pasting {
			typed, after, start := bytes.Cut(b, []byte(pasteStart))
			ks, rest := parseKeys(typed)
			keys = append(keys, ks...)
			if !start {
				r.rest = rest
				return keys
			}
			b, r.pasting = after, true
		}
		text, after, end := bytes.Cut(b, []byte(pasteEnd))
		if !end {
			text = text[:len(text)-startOf(pasteEnd, text)]
			r.rest = b[len(text):]
			if bytes.IndexByte(text, 0x03) >= 0 {
				// No end in sight: Ctrl-C still leaves.
				keys = append(keys, Key{Code: KeyCtrlC})
			}
		}
		if len(r.pasted) < maxPaste {
			r.pasted = append(r.pasted, text...)
		}
		if !end {
			return keys
		}
		keys = append(keys, Key{Code: KeyPaste, Text: string(r.pasted)})
		b, r.pasting, r.pasted = after, false, nil
	}
}

// startOf returns how many bytes at the end of b may be the start of mark,
// the rest of it being in the next read.
func startOf(mark string, b []byte) int {
	n := min(len(mark)-1, len(b))
	for ; n > 0 && !bytes.HasSuffix(b, []byte(mark[:n])); n-- {
	}
	return n
}

// escaped tells whether all that is left is an escape: the Escape key, unless
// the rest of a sequence follows it soon.
func (r *keyReader) escaped() bool { return !r.pasting && string(r.rest) == "\x1b" }

// escape no longer waits for the rest of a sequence.
func (r *keyReader) escape() []Key {
	r.rest = nil
	return []Key{{Code: KeyEsc}}
}
