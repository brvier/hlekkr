// Package safe makes text that comes from elsewhere (names, paths and
// messages of other devices) harmless where it is shown or pasted.
package safe

import "strings"

// Rune replaces what a terminal would act on: control characters, and the
// bidirectional controls that reorder what is shown.
func Rune(r rune) rune {
	switch {
	case r < 0x20, r >= 0x7f && r < 0xa0:
		return '?'
	case r >= 0x202a && r <= 0x202e, r >= 0x2066 && r <= 0x2069, r == 0x200e, r == 0x200f, r == 0x061c:
		return '?'
	}
	return r
}

// Text is s with each of its characters passed through Rune: one line,
// which only shows characters.
func Text(s string) string { return strings.Map(Rune, s) }

// ShellWord writes s as one word of a shell command: as it is when nothing in
// it is special, else between single quotes, where only the quote is.
func ShellWord(s string) string {
	plain := func(r rune) bool {
		return r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("._-/:@%+,", r)
	}
	if s != "" && strings.IndexFunc(s, func(r rune) bool { return !plain(r) }) < 0 {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
