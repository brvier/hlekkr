package pairing

import (
	"fmt"
	"strings"

	"rsc.io/qr"
)

// quietZone is the blank border required around a QR code, in modules.
const quietZone = 4

// QR is a QR code as a square matrix of modules, quiet zone included.
type QR struct {
	Size int `json:"size"`
	// Rows has one string per row, '1' for a dark module, '0' for a light
	// one: the format the Omarchy panels already render.
	Rows []string `json:"rows"`
}

// EncodeQR encodes text with medium error correction, or low when it does not
// fit otherwise.
func EncodeQR(text string) (QR, error) {
	c, err := qr.Encode(text, qr.M)
	if err != nil {
		c, err = qr.Encode(text, qr.L)
	}
	if err != nil {
		return QR{}, fmt.Errorf("QR code: %w", err)
	}
	size := c.Size + 2*quietZone
	q := QR{Size: size, Rows: make([]string, size)}
	var sb strings.Builder
	for y := range size {
		sb.Reset()
		for x := range size {
			if c.Black(x-quietZone, y-quietZone) {
				sb.WriteByte('1')
			} else {
				sb.WriteByte('0')
			}
		}
		q.Rows[y] = sb.String()
	}
	return q, nil
}

func (q QR) dark(x, y int) bool {
	return y >= 0 && y < q.Size && x >= 0 && x < q.Size && q.Rows[y][x] == '1'
}

// SVG renders the code, one unit per module.
func (q QR) SVG() string {
	var sb strings.Builder
	fmt.Fprintf(&sb, `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 %d %d" shape-rendering="crispEdges">`, q.Size, q.Size)
	fmt.Fprintf(&sb, `<rect width="%d" height="%d" fill="#fff"/><path fill="#000" d="`, q.Size, q.Size)
	for y := range q.Size {
		for x := 0; x < q.Size; {
			if !q.dark(x, y) {
				x++
				continue
			}
			start := x
			for x < q.Size && q.dark(x, y) {
				x++
			}
			fmt.Fprintf(&sb, "M%d %dh%dv1h-%dz", start, y, x-start, x-start)
		}
	}
	sb.WriteString(`"/></svg>`)
	return sb.String()
}

// Terminal renders the code with Unicode half blocks, two rows per line,
// dark modules drawn in the terminal's background color so that it scans on
// a dark terminal (light text on dark background).
func (q QR) Terminal() string {
	var sb strings.Builder
	for y := 0; y < q.Size; y += 2 {
		for x := range q.Size {
			top, bottom := q.dark(x, y), q.dark(x, y+1)
			switch {
			case !top && !bottom:
				sb.WriteString("█")
			case !top && bottom:
				sb.WriteString("▀")
			case top && !bottom:
				sb.WriteString("▄")
			default:
				sb.WriteString(" ")
			}
		}
		sb.WriteByte('\n')
	}
	return sb.String()
}
