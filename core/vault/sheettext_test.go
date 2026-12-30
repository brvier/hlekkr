package vault

import (
	"bytes"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	"hlekkr/core/identity"
	"hlekkr/core/protocol/pb"
)

// printedSheet is a sheet of a few folders and two nodes, with its text.
func printedSheet(t *testing.T, folders int) (*pb.RecoverySheet, string) {
	t.Helper()
	rng := rand.New(rand.NewPCG(1, uint64(folders)))
	random := func(n int) []byte {
		b := make([]byte, n)
		for i := range b {
			b[i] = byte(rng.Uint32())
		}
		return b
	}
	var fs []*pb.SheetFolder
	for i := range folders {
		f := &pb.SheetFolder{Id: fmt.Sprintf("folder-%x", random(3)), Label: "Dossier " + string(rune('A'+i))}
		for g := range 1 + i%2 {
			f.Keys = append(f.Keys, &pb.FolderKey{Generation: uint32(g + 1), Key: random(KeySize)})
		}
		fs = append(fs, f)
	}
	var nodes []*pb.SheetNode
	for i := range 2 {
		id := identity.ComputeID(random(32), random(32))
		nodes = append(nodes, &pb.SheetNode{DeviceId: id[:], Addresses: []string{fmt.Sprintf("192.168.1.%d:22100", 10+i)}})
	}
	s := NewSheet(random(32), fs, nodes, time.Unix(1798000000, 123456789))
	text, err := EncodeSheet(s)
	if err != nil {
		t.Fatal(err)
	}
	return s, text
}

// earlierSheet is the text of the same sheet as 0.14.4 and before print it,
// without a checksum.
func earlierSheet(t *testing.T, s *pb.RecoverySheet) string {
	t.Helper()
	b, err := marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	return strings.ToUpper(SheetPrefix) + sheetEncoding.EncodeToString(b)
}

// sameSheet reports whether a sheet read back holds what was printed.
func sameSheet(got *Sheet, s *pb.RecoverySheet) bool {
	c := proto.CloneOf(got.RecoverySheet)
	c.Check = nil
	return proto.Equal(c, s)
}

// TestMistypedCharacterIsPutRight: whatever the character of a sheet copied
// wrong, and whatever was typed for it, the sheet reads as it was printed.
func TestMistypedCharacterIsPutRight(t *testing.T) {
	s, text := printedSheet(t, 2)
	if got, err := DecodeSheet(text); err != nil || got.Corrected || !got.Checked() || !sameSheet(got, s) {
		t.Fatalf("sheet copied right: %+v, %v", got, err)
	}
	rng := rand.New(rand.NewPCG(2, 2))
	start := len(SheetPrefix)
	for i := start; i < len(text); i += 3 {
		// Another character of the sheet, or one that it cannot have.
		wrong := "ABCDEFGHIJKLMNOPQRSTUVWXYZ2345679é-"
		r := []rune(wrong)[rng.IntN(len([]rune(wrong)))]
		if string(r) == text[i:i+1] {
			continue
		}
		typed := SheetLayout(text[:i] + string(r) + text[i+1:])
		got, err := DecodeSheet(typed)
		if err != nil {
			t.Fatalf("character %d of %d, %q typed %q: %v", i-start+1, len(text)-start, text[i], r, err)
		}
		if !sameSheet(got, s) {
			t.Fatalf("character %d, %q typed %q: another sheet is read:\n%v\n%v", i-start+1, text[i], r, got, s)
		}
		// The last character may hold unused bits: nothing to put right then.
		if !got.Corrected && i < len(text)-1 {
			t.Errorf("character %d, %q typed %q: put right without a word", i-start+1, text[i], r)
		}
	}
}

// TestConfusedCharactersAreRead: 0, 1 and 8 are no characters of a sheet, and
// are read as the letters they look like, as many as there are.
func TestConfusedCharactersAreRead(t *testing.T) {
	s, text := printedSheet(t, 3)
	prefix, body, _ := strings.Cut(text, ":")
	typed := prefix + ":" + strings.NewReplacer("O", "0", "I", "1", "B", "8").Replace(body)
	if strings.Count(body, "O")+strings.Count(body, "I")+strings.Count(body, "B") < 10 {
		t.Fatal("the sheet has too few of these letters to tell")
	}
	if got, err := DecodeSheet(typed); err != nil || got.Corrected || !sameSheet(got, s) {
		t.Fatalf("%v, %v", got, err)
	}
}

// TestSheetBadlyCopiedIsRefused: with more than one mistake, no other sheet
// is read in place of the printed one.
func TestSheetBadlyCopiedIsRefused(t *testing.T) {
	s, text := printedSheet(t, 3)
	refused := func(what, typed string) {
		t.Helper()
		if got, err := DecodeSheet(typed); !errors.Is(err, ErrSheet) {
			t.Errorf("%s: %v, %v; want a refusal", what, got, err)
		}
	}
	start := len(SheetPrefix)
	other := func(c byte) string {
		if c == 'Q' {
			return "R"
		}
		return "Q"
	}
	rng := rand.New(rand.NewPCG(3, 3))
	for range 40 {
		i := start + rng.IntN(len(text)-start-40)
		j := i + 1 + rng.IntN(len(text)-i-20)
		refused(fmt.Sprintf("characters %d and %d wrong", i-start, j-start),
			text[:i]+other(text[i])+text[i+1:j]+other(text[j])+text[j+1:])
		refused(fmt.Sprintf("character %d missing", i-start), text[:i]+text[i+1:])
		refused(fmt.Sprintf("character %d typed twice", i-start), text[:i+1]+text[i:])
	}
	for missing := 2; missing < len(text)-start; missing++ {
		if missing > 20 && missing%7 != 0 {
			continue
		}
		cut := text[:len(text)-missing]
		if missing < 13 || missing > 16 {
			refused(fmt.Sprintf("the last %d characters missing", missing), cut)
			continue
		}
		// All that is missing is the checksum: the sheet is whole, but as
		// uncertain as one that never had any.
		if got, err := DecodeSheet(cut); err == nil && (got.Checked() || got.Corrected || !sameSheet(got, s)) {
			t.Errorf("the last %d characters missing: %v", missing, got)
		}
	}
	lines := strings.SplitAfter(SheetLayout(text), "\n")
	for i := 1; i < len(lines)-1; i++ {
		refused(fmt.Sprintf("line %d missing", i), strings.Join(slices.Delete(slices.Clone(lines), i, i+1), ""))
	}
}

// TestSheetCopiedWithWhatFollows: the text printed after a sheet is not part
// of it, even when its letters could be.
func TestSheetCopiedWithWhatFollows(t *testing.T) {
	for folders := 1; folders <= 8; folders++ {
		s, text := printedSheet(t, folders)
		for name, sheet := range map[string]string{"with a checksum": text, "without": earlierSheet(t, s)} {
			for _, after := range []string{
				"\n Le même texte en QR code (coupé ? élargissez le terminal)\n █▀▀▀█\n",
				"\n\nmoi@portable ~> ",
				"root@nas:~# ",
				"\n[moi@portable ~]$ ",
			} {
				got, err := DecodeSheet("Fiche de secours\nDossiers : docs\n\n" + SheetLayout(sheet) + after)
				if err != nil || got.Corrected || !sameSheet(got, s) {
					t.Errorf("%d folders, %s, followed by %q: %v, %v", folders, name, after, got, err)
				}
			}
		}
	}
}

// TestSheetOfAnEarlierVersion: a sheet printed without a checksum still
// restores, and is told apart. What its versions could not print is refused.
func TestSheetOfAnEarlierVersion(t *testing.T) {
	s, text := printedSheet(t, 2)
	earlier := earlierSheet(t, s)
	got, err := DecodeSheet(SheetLayout(earlier))
	if err != nil || got.Checked() || got.Corrected || !sameSheet(got, s) {
		t.Fatalf("%+v, %v", got, err)
	}
	// Those versions read the new sheets with a plain base32 and protobuf
	// decoder: the checksum is one more field, the last.
	if !strings.HasPrefix(text, earlier[:len(earlier)-1]) {
		t.Errorf("the checksum changes what precedes it:\n%s\n%s", earlier, text)
	}
	b, err := sheetEncoding.DecodeString(strings.TrimPrefix(text, strings.ToUpper(SheetPrefix)))
	if err != nil {
		t.Fatal(err)
	}
	if n := len(b) - 10; !bytes.Equal(b[n:n+2], []byte{0x2a, 8}) {
		t.Errorf("the sheet does not end with its checksum: %x", b[n:])
	}

	noKey := proto.CloneOf(s)
	noKey.Folders[1].Keys = nil
	noDate := proto.CloneOf(s)
	noDate.CreatedNs = 0
	unknown := proto.CloneOf(s)
	unknown.Folders[0].ProtoReflect().SetUnknown([]byte{0x3a, 0}) // field 7, empty
	for name, bad := range map[string]*pb.RecoverySheet{"folder without a key": noKey, "no date": noDate, "unknown field": unknown} {
		if got, err := DecodeSheet(earlierSheet(t, bad)); !errors.Is(err, ErrSheet) {
			t.Errorf("%s: %v, %v; want a refusal", name, got, err)
		}
	}
}

// TestSheetRefusalSaysWhereToLook: a group that lost or gained a character
// is named.
func TestSheetRefusalSaysWhereToLook(t *testing.T) {
	_, text := printedSheet(t, 3)
	groups := strings.Fields(SheetLayout(text))
	short := slices.Clone(groups)
	short[40] = short[40][:5]
	if _, err := DecodeSheet(strings.Join(short, " ")); err == nil || !strings.Contains(err.Error(), short[40]) {
		t.Errorf("a character missing in %q: %v", short[40], err)
	}
	long := slices.Clone(groups)
	long[7] += "A"
	if _, err := DecodeSheet(strings.ToLower(strings.Join(long, "\n"))); err == nil || !strings.Contains(strings.ToUpper(err.Error()), long[7]) {
		t.Errorf("a character too many in %q: %v", long[7], err)
	}
}
