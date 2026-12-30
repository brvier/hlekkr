package vault

import (
	"bytes"
	"crypto/sha256"
	"encoding/base32"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"

	"hlekkr/core/brand"
	"hlekkr/core/identity"
	"hlekkr/core/protocol/pb"
)

// The text of a recovery sheet (docs/CRYPTO.md §6.7): printed, then typed
// back by hand on the day everything else is lost.

// SheetPrefix starts the text of a recovery sheet.
const SheetPrefix = brand.RecoveryPrefix + ":"

const (
	base32Alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZ234567"

	// groupSize is how many characters are printed between two spaces.
	groupSize = 6

	// checksumSize is the size of a sheet's checksum, the first bytes of a
	// SHA-256.
	checksumSize = 8

	// maxRepair bounds, in bytes, the sheets in which a wrong character is
	// looked for: the time it takes grows with the square of the size.
	maxRepair = 8 << 10

	// maxEnds bounds the lines that are tried as the last one of a sheet: those
	// that stand at the foot and at the head of its pages are among them.
	maxEnds = 32

	// odd stands for a character that is not base32.
	odd = "?"
)

var (
	sheetEncoding = base32.StdEncoding.WithPadding(base32.NoPadding)

	// checksumTag precedes the checksum in the serialized sheet: the number
	// and type of the field RecoverySheet.check, and its size.
	checksumTag = append(protowire.AppendTag(nil, 5, protowire.BytesType), checksumSize)

	// typedPrefix finds the prefix of a sheet, whatever its case and the blanks
	// in it.
	typedPrefix = regexp.MustCompile("(?i)" + strings.Join(strings.Split(SheetPrefix, ""), `[\s\v\x{85}\pZ\p{Cf}]*`))
)

// EncodeSheet returns the text of a sheet, upper case so that a QR code can
// use its compact alphanumeric mode.
func EncodeSheet(s *pb.RecoverySheet) (string, error) {
	s = proto.CloneOf(s)
	s.Check = nil
	b, err := marshal(s)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(b)
	b = append(append(b, checksumTag...), sum[:checksumSize]...)
	return strings.ToUpper(SheetPrefix) + sheetEncoding.EncodeToString(b), nil
}

// SheetLayout lays a sheet's text out for printing and retyping: groups of
// six characters, eight groups per line (spaces and case do not matter when
// typed back). The command-line client and the terminal interface show it.
func SheetLayout(text string) string {
	prefix, body, _ := strings.Cut(text, ":")
	var b strings.Builder
	b.WriteString(prefix + ":\n")
	for i := 0; i < len(body); i += groupSize {
		b.WriteString(body[i:min(i+groupSize, len(body))])
		switch {
		case i+groupSize >= len(body):
			b.WriteString("\n")
		case (i/groupSize)%8 == 7:
			b.WriteString("\n")
		default:
			b.WriteString(" ")
		}
	}
	return b.String()
}

// Sheet is a recovery sheet read back from its text.
type Sheet struct {
	*pb.RecoverySheet
	// Corrected: one character of the text was wrong, and was put right.
	Corrected bool
}

// Checked reports whether the sheet has a checksum. One printed by 0.14.4 or
// before has none: a wrong character in one of its keys goes unnoticed.
func (s *Sheet) Checked() bool { return len(s.Check) > 0 }

// ErrSheet reports an unreadable recovery sheet.
var ErrSheet = errors.New("invalid recovery sheet")

// DecodeSheet reads a sheet's text, scanned or typed back. Case, spaces, line
// breaks and what stands before and after the sheet do not matter, nor what its
// pages have at their foot and at their head. One wrong character is put right;
// a text with more mistakes is refused.
func DecodeSheet(text string) (*Sheet, error) {
	at := typedPrefix.FindStringIndex(text)
	if at == nil {
		return nil, fmt.Errorf("%w: %s not found", ErrSheet, SheetPrefix)
	}
	lines := sheetLines(text[at[1]:])
	ways := readings(lines)
	for _, r := range ways {
		if whole := checkedSheet(unpack(r.chars)); whole != nil {
			return parseSheet(whole)
		}
	}
	for i, r := range ways {
		if slices.ContainsFunc(ways[:i], r.within) {
			continue
		}
		if whole := repairedSheet(r.chars, r.rest); whole != nil {
			s, err := parseSheet(whole)
			if err != nil {
				return nil, err
			}
			s.Corrected = true
			return s, nil
		}
	}
	if s := uncheckedReading(ways); s != nil {
		return s, nil
	}
	if g := oddGroup(lines); g != "" {
		return nil, fmt.Errorf("%w: not copied as it was printed: the group %s has %d characters, not %d", ErrSheet, g, len(g), groupSize)
	}
	return nil, fmt.Errorf("%w: not copied as it was printed: more than one character is wrong, or some are missing", ErrSheet)
}

// sheetLines cuts a text into lines, in the form in which a sheet is looked
// for: upper case, nothing that does not show, the digits that base32 does not
// have read as the letters they are taken for, odd for any other character.
func sheetLines(text string) []string {
	return strings.Split(strings.Map(func(r rune) rune {
		switch r = unicode.ToUpper(r); {
		case strings.ContainsRune("\n\v\f\r\u0085\u2028\u2029", r):
			return '\n'
		case unicode.IsSpace(r):
			return ' '
		case unicode.Is(unicode.Cf, r):
			return -1
		case r == '0':
			return 'O'
		case r == '1':
			return 'I'
		case r == '8':
			return 'B'
		case !strings.ContainsRune(base32Alphabet, r):
			return rune(odd[0])
		}
		return r
	}, text), "\n")
}

// reading is one way to read the characters of a sheet in a text.
type reading struct {
	chars string // up to the first odd one
	rest  string // from that one on
	// ends are the places in chars where a line that may be the last one ends.
	ends []int
	// all: no line that looks like one of the sheet is left out.
	all bool
}

// within reports whether o has all that can be found in r.
func (r reading) within(o reading) bool {
	return strings.HasPrefix(o.chars, r.chars) && (r.rest == "" || r.rest == o.rest && r.chars == o.chars)
}

// readings returns the ways to read a sheet in the lines that follow its
// prefix. First, all of them as they come, however they are cut. Then, for a
// copy of whole pages, those of the length that most have, without what stands
// between them at the foot of a page and at the head of the next one. The last
// line of a sheet is shorter: any line left out may be that one.
//
// Some viewers join the pages of a copy: the line after a foot is then the end
// of a longer one. And a line may have an odd character in it, the one that was
// mistyped: such lines are first left out, as a foot is, then taken.
func readings(lines []string) []reading {
	joined, like := make([]string, len(lines)), make([]int, len(lines))
	total, stop, ends := 0, len(lines), make([]int, len(lines))
	for i, l := range lines {
		joined[i] = strings.ReplaceAll(l, " ", "")
		ends[i] = ends[max(i-1, 0)] + len(joined[i])
		if likeSheet(l) {
			like[i] = 1
			total++
		}
		if strings.Contains(l, odd) {
			stop = min(stop, i)
		}
	}
	chars, rest := base32Run(strings.Join(joined, ""))
	ways := []reading{{chars, rest, ends, !slices.Contains(like[stop:], 1)}}

	usual := usualLength(joined)
	for wrong := range 2 {
		var taken strings.Builder
		in, tried := 0, 0
		add := func(last string, like int) {
			chars, rest := base32Run(taken.String() + last)
			ways = append(ways, reading{chars, rest, []int{len(chars)}, wrong == 0 && in+like == total})
		}
		for i, l := range joined {
			if l != "" && (len(l) != usual || strings.Contains(l, odd)) {
				if tried++; tried > maxEnds {
					break
				}
				if strings.Count(l, odd) <= wrong {
					add(l, like[i])
				}
				if after := l[strings.LastIndex(l, odd)+1:]; after != l {
					add(after, 0)
				}
			}
			if at := len(l) - usual; at >= 0 && strings.Count(l[at:], odd) <= wrong {
				taken.WriteString(l[at:])
				if at == 0 {
					in += like[i]
				}
			}
		}
		add("", 0)
	}
	return ways
}

// usualLength is the length that most lines of a text have, those that are
// only made of base32.
func usualLength(lines []string) int {
	usual, chars := 0, map[int]int{}
	for _, l := range lines {
		if n := len(l); !strings.Contains(l, odd) {
			if chars[n] += n; chars[n] > chars[usual] {
				usual = n
			}
		}
	}
	return usual
}

// likeSheet reports whether a line looks like one of a sheet, well copied or
// not: groups of six characters make most of it, or longer ones when spaces are
// missing.
func likeSheet(line string) bool {
	groups, all := 0, 0
	for _, word := range strings.Fields(line) {
		all += len(word)
		if len(word) >= groupSize && !strings.Contains(word, odd) {
			groups += len(word)
		}
	}
	return 2*groups > all
}

// base32Run splits s at its first odd character.
func base32Run(s string) (run, rest string) {
	if i := strings.Index(s, odd); i >= 0 {
		return s[:i], s[i:]
	}
	return s, ""
}

// unpack decodes base32 characters. The last bits, when they do not make a
// byte, are dropped: the text may go on after the sheet.
func unpack(chars string) []byte {
	b := make([]byte, 0, len(chars)*5/8)
	var bits uint64
	left := 0
	for i := range len(chars) {
		bits = bits<<5 | uint64(strings.IndexByte(base32Alphabet, chars[i]))
		if left += 5; left >= 8 {
			left -= 8
			b = append(b, byte(bits>>left))
		}
	}
	return b
}

// checkedSheet returns the sheet at the start of b, up to the checksum that is
// right for what precedes it; nil without one.
func checkedSheet(b []byte) []byte {
	sum := sha256.New()
	for n := 0; ; n++ {
		i := bytes.Index(b[n:], checksumTag)
		if i < 0 {
			return nil
		}
		sum.Write(b[n : n+i])
		n += i
		end := n + len(checksumTag) + checksumSize
		if end > len(b) {
			return nil
		}
		if bytes.HasPrefix(sum.Sum(nil), b[end-checksumSize:end]) {
			return b[:end]
		}
		sum.Write(b[n : n+1])
	}
}

// repairedSheet returns the sheet that comes out of a text without a right
// checksum when one of its characters is replaced; nil if there is none, or
// if there are several. chars is the text up to its first odd character, which
// starts rest and may be the wrong one.
func repairedSheet(chars, rest string) []byte {
	var found []byte
	several := false
	replace := func(b []byte, char int) {
		// Its five bits are in the two bytes from at.
		at, shift := char*5/8, 11-char*5%8
		flip := func(v uint16) {
			for i, x := range []byte{byte(v >> 8), byte(v)} {
				if at+i < len(b) {
					b[at+i] ^= x
				}
			}
		}
		tagged := bytes.Contains(b, checksumTag)
		for v := range uint16(32) {
			flip(v << shift)
			// Where there was no checksum at all, as in most of the readings
			// that are wrong, only the bytes just changed can make one.
			if tagged || bytes.Contains(b[max(at-1, 0):min(at+3, len(b))], checksumTag) {
				if s := checkedSheet(b); s != nil && !bytes.Equal(s, found) {
					several = found != nil
					found = bytes.Clone(s)
				}
			}
			flip(v << shift)
		}
	}
	if b := unpack(chars); len(b) <= maxRepair {
		for i := range len(chars) {
			replace(b, i)
		}
	}
	if rest != "" {
		after, _ := base32Run(rest[len(odd):])
		if b := unpack(chars + "A" + after); len(b) <= maxRepair {
			replace(b, len(chars))
		}
	}
	if several {
		return nil
	}
	return found
}

// uncheckedReading returns the sheet that was printed without a checksum, nil if
// there is none. Nothing proves that it is read right: it has to end where a
// line does, no line may be left out that looks like one of the sheet, and only
// one sheet may come out of all the readings.
func uncheckedReading(ways []reading) *Sheet {
	found := map[string]*Sheet{}
	for _, r := range ways {
		whole := uncheckedSheet(unpack(r.chars))
		typed := sheetEncoding.EncodeToString(whole)
		if !r.all || !strings.HasPrefix(r.chars, typed) || !slices.Contains(r.ends, len(typed)) {
			continue
		}
		if s, err := parseSheet(whole); err == nil {
			found[string(whole)] = s
		}
	}
	for _, s := range found {
		if len(found) == 1 {
			return s
		}
	}
	return nil
}

// uncheckedSheet returns the sheet at the start of b when it was printed
// without a checksum: it ends with its date. A few letters may follow, taken
// from the text printed after it, but no checksum, which would be a wrong one,
// or cut short.
func uncheckedSheet(b []byte) []byte {
	for n := 0; n < len(b); {
		field, _, size := protowire.ConsumeField(b[n:])
		if size < 0 {
			return nil
		}
		n += size
		if field == 4 {
			if after := b[n:]; bytes.HasPrefix(after, checksumTag) || len(after) >= len(checksumTag)+checksumSize {
				return nil
			}
			return b[:n]
		}
	}
	return nil
}

func parseSheet(b []byte) (*Sheet, error) {
	s := &Sheet{RecoverySheet: &pb.RecoverySheet{}}
	if err := proto.Unmarshal(b, s.RecoverySheet); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrSheet, err)
	}
	if len(s.Secret) != secretSize {
		return nil, fmt.Errorf("%w: no restoration secret", ErrSheet)
	}
	messages := []protoreflect.ProtoMessage{s.RecoverySheet}
	for _, f := range s.Folders {
		if len(f.Keys) == 0 {
			return nil, fmt.Errorf("%w: folder %s has no key", ErrSheet, f.Id)
		}
		messages = append(messages, f)
		for _, k := range f.Keys {
			if _, err := NewKey(f.Id, k.Generation, k.Key); err != nil {
				return nil, fmt.Errorf("%w: folder %s: %v", ErrSheet, f.Id, err)
			}
			messages = append(messages, k)
		}
	}
	for _, n := range s.Nodes {
		if _, err := identity.DeviceIDFromBytes(n.DeviceId); err != nil {
			return nil, fmt.Errorf("%w: %v", ErrSheet, err)
		}
		messages = append(messages, n)
	}
	for _, m := range messages {
		// With a checksum, it is a field of a later version. Without, no
		// version printed one: a character is wrong.
		if !s.Checked() && len(m.ProtoReflect().GetUnknown()) > 0 {
			return nil, fmt.Errorf("%w: undecoded field", ErrSheet)
		}
	}
	return s, nil
}

// oddGroup finds, in a text typed back in groups as it was printed, the first
// one that lost or gained a character; "" if there is none.
func oddGroup(lines []string) string {
	var groups []string
	single := usualLength(lines) == groupSize
	for _, l := range lines {
		if single || likeSheet(l) { // not the foot of a page
			groups = append(groups, strings.Fields(l)...)
		}
	}
	for i := 0; i+1 < len(groups); i++ {
		if strings.Contains(groups[i], odd) {
			return ""
		}
		if len(groups[i]) != groupSize && len(groups[i+1]) == groupSize {
			return groups[i]
		}
	}
	return ""
}
