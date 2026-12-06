package tui

import (
	"strings"
	"unicode"

	"golang.org/x/text/width"
)

// style is a set of terminal attributes.
type style uint8

const (
	bold style = 1 << iota
	dim
	reverse
	red
	green
)

// span is text in one style.
type span struct {
	text string
	st   style
}

// row is a line of the screen: its spans, and the style of the padding
// that fills it to the screen's width (a selected row is reversed to the
// end).
type row struct {
	spans []span
	fill  style
}

func line(s string, st style) row { return row{spans: []span{{s, st}}} }

func (r row) add(s string, st style) row {
	r.spans = append(r.spans, span{s, st})
	return r
}

// sgr is the escape sequence that sets st, from the default attributes.
func sgr(st style) string {
	codes := "0"
	for _, a := range []struct {
		s    style
		code string
	}{{bold, ";1"}, {dim, ";2"}, {reverse, ";7"}, {red, ";31"}, {green, ";32"}} {
		if st&a.s != 0 {
			codes += a.code
		}
	}
	return "\x1b[" + codes + "m"
}

// clean replaces what a terminal would act on, in text that comes from
// elsewhere (names, paths, messages of other devices): control characters,
// and the bidirectional controls that reorder what is shown.
func clean(r rune) rune {
	switch {
	case r < 0x20, r >= 0x7f && r < 0xa0:
		return '?'
	case r >= 0x202a && r <= 0x202e, r >= 0x2066 && r <= 0x2069, r == 0x200e, r == 0x200f, r == 0x061c:
		return '?'
	}
	return r
}

// runeWidth is the number of columns a terminal gives r.
func runeWidth(r rune) int {
	if unicode.In(r, unicode.Mn, unicode.Me, unicode.Cf) {
		return 0
	}
	switch width.LookupRune(r).Kind() {
	case width.EastAsianWide, width.EastAsianFullwidth:
		return 2
	}
	return 1
}

// textWidth is the number of columns s takes once cleaned.
func textWidth(s string) int {
	n := 0
	for _, r := range s {
		n += runeWidth(clean(r))
	}
	return n
}

// render lays r out on exactly w columns: cut with an ellipsis when too
// long, padded in the fill style otherwise.
func (r row) render(w int) string {
	if w <= 0 {
		return ""
	}
	total := 0
	for _, sp := range r.spans {
		total += textWidth(sp.text)
	}
	limit := w
	if total > w {
		limit = w - 1
	}
	var sb strings.Builder
	used := 0
	st := style(0)
spans:
	for _, sp := range r.spans {
		st = sp.st
		sb.WriteString(sgr(st))
		for _, c := range sp.text {
			c = clean(c)
			cw := runeWidth(c)
			if used+cw > limit {
				break spans
			}
			sb.WriteRune(c)
			used += cw
		}
	}
	if total > w {
		sb.WriteString("…")
		used++
	}
	if used < w {
		sb.WriteString(sgr(r.fill))
		sb.WriteString(strings.Repeat(" ", w-used))
	}
	sb.WriteString("\x1b[0m")
	return sb.String()
}

// wrap breaks s into lines of at most w columns, at spaces when it can.
func wrap(s string, w int) []string {
	if w <= 0 {
		return nil
	}
	var out []string
	for _, para := range strings.Split(s, "\n") {
		start := len(out)
		cur, curW := "", 0
		for _, word := range words(para) {
			ww := textWidth(word)
			for ww > w {
				// A word longer than the line: cut it.
				if cur != "" {
					out = append(out, cur)
					cur, curW = "", 0
				}
				head, rest := cutWidth(word, w)
				out = append(out, head)
				word, ww = rest, textWidth(rest)
			}
			switch {
			case word == "":
				// Cut to its end.
			case cur == "":
				cur, curW = word, ww
			case curW+1+ww <= w:
				cur, curW = cur+" "+word, curW+1+ww
			default:
				out = append(out, cur)
				cur, curW = word, ww
			}
		}
		// An empty paragraph keeps its line.
		if cur != "" || len(out) == start {
			out = append(out, cur)
		}
	}
	return out
}

// cutWidth splits s after at most w columns, and after its first character
// at least, so that wrapping always moves on.
func cutWidth(s string, w int) (string, string) {
	used := 0
	for i, r := range s {
		cw := runeWidth(clean(r))
		if used+cw > w && i > 0 {
			return s[:i], s[i:]
		}
		used += cw
	}
	return s, ""
}

// words splits text at spaces, keeping French quotes and the high
// punctuation that a space precedes with their word: a line never starts
// with "»" or ":", nor ends with "«".
func words(s string) []string {
	var out []string
	glue := false
	for _, w := range strings.Fields(s) {
		switch {
		case glue && len(out) > 0:
			out[len(out)-1] += "\u00a0" + w
		case len(out) > 0 && (w == "»" || w == ":" || w == ";" || w == "!" || w == "?"):
			out[len(out)-1] += "\u00a0" + w
		default:
			out = append(out, w)
		}
		glue = w == "«"
	}
	return out
}
