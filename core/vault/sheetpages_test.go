package vault

import (
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"hlekkr/core/brand"
)

// feet are what a page has below the last line of a sheet, or above the first
// one of the next page, by what printed it.
var feet = map[string]string{
	"the phone":            "Fiche de secours, page 1 sur 2.",
	"the desktop":          "Fiche de secours du 28/12/2026 10:00, page 1 sur 2.",
	"a number at the end":  "Fiche de secours, page 1 sur 2",
	"brackets":             "Fiche de secours (page 1 sur 2)",
	"capitals and a digit": "PAGE 2",
	"a number":             "2",
	"a number and dashes":  "- 2 -",
	"letters only":         "Fiche de secours",
	"a browser":            "https://nas.local/fiche.txt     1/2\n\f29/12/2026 06:30     fiche.txt",
	"an editor":            "fiche.txt     Page 1 of 2",
}

// sheetRows lays a sheet out in lines of n groups, the prefix on the first one.
func sheetRows(text string, n int) []string {
	prefix, body, _ := strings.Cut(text, ":")
	rows := []string{prefix + ":"}
	for row := range slices.Chunk(strings.Fields(SheetLayout(":" + body))[1:], n) {
		rows = append(rows, strings.Join(row, " "))
	}
	return rows
}

// twoPages is the copy of a sheet printed on two pages: the second one starts
// with the line at, after foot, which ends the text as well.
func twoPages(rows []string, at int, foot string) string {
	return "Fiche de secours\nDossiers : docs\n\n" + strings.Join(rows[:at], "\n") + "\n" + foot +
		strings.Join(rows[at:], "\n") + "\n" + strings.Repeat("-", 55) + "\n" + foot
}

// TestSheetPrintedOnSeveralPages: a page may end after any line of a sheet.
// What stands at its foot, or at the head of the next one, is not part of it.
func TestSheetPrintedOnSeveralPages(t *testing.T) {
	names := map[string]string{"the name of the program": brand.DisplayName, "a file name": strings.ToLower(brand.DisplayName) + "-fiche.txt"}
	for name, foot := range feet {
		names[name] = foot
	}
	for _, folders := range []int{1, 2, 6} {
		s, text := printedSheet(t, folders)
		for _, groups := range []int{4, 7, 8} {
			rows := sheetRows(text, groups)
			for name, foot := range names {
				for at := 1; at <= len(rows); at++ {
					next := []string{"\n", "\n\f", "\r\n"}[at%3]
					got, err := DecodeSheet(twoPages(rows, at, foot+next))
					if err != nil || got.Corrected || !got.Checked() || !sameSheet(got, s) {
						t.Fatalf("%d folders, %d groups per line, %s before line %d of %d: %v, %v", folders, groups, name, at, len(rows)-1, got, err)
					}
				}
			}
		}
	}
}

// TestPagesJoinedByTheViewer: some viewers put nothing between two pages when
// all of a document is copied. The line that follows the foot of a page is
// then the end of a longer one.
func TestPagesJoinedByTheViewer(t *testing.T) {
	for _, folders := range []int{1, 2, 6} {
		s, text := printedSheet(t, folders)
		for _, groups := range []int{4, 7, 8} {
			rows := sheetRows(text, groups)
			for _, name := range []string{"the phone", "the desktop"} {
				for at := 1; at <= len(rows); at++ {
					got, err := DecodeSheet(twoPages(rows, at, feet[name]))
					if err != nil || got.Corrected || !sameSheet(got, s) {
						t.Fatalf("%d folders, %d groups per line, %s before line %d of %d: %v, %v", folders, groups, name, at, len(rows)-1, got, err)
					}
				}
			}
		}
	}
}

// TestMistypedCharacterNearAFoot: one wrong character is put right on the lines
// above and below the foot of a page, and on the last one.
func TestMistypedCharacterNearAFoot(t *testing.T) {
	s, text := printedSheet(t, 1)
	rows := sheetRows(text, 8)
	for name, foot := range feet {
		for at := 1; at < len(rows); at++ {
			for _, line := range []int{max(at-1, 1), at, len(rows) - 1} {
				// Another character of the sheet, or one that it cannot have.
				wrong, place := []string{"Q", "é", "-"}[(at+line)%3], 7*(at%len(strings.Fields(rows[line])))
				if rows[line][place:place+1] == wrong {
					continue
				}
				typed := slices.Clone(rows)
				typed[line] = rows[line][:place] + wrong + rows[line][place+1:]
				got, err := DecodeSheet(twoPages(typed, at, foot+"\n"))
				if err != nil || !got.Corrected || !sameSheet(got, s) {
					t.Errorf("%s before line %d, %q typed at %d of line %d: %v, %v", name, at, wrong, place, line, got, err)
				}
			}
		}
	}
}

// TestBadCopyOfSeveralPages: with more than one mistake, a sheet is refused
// wherever the foot of a page falls. It does not pass for one that never had a
// checksum either.
func TestBadCopyOfSeveralPages(t *testing.T) {
	rng := rand.New(rand.NewPCG(5, 5))
	for _, folders := range []int{1, 3} {
		s, text := printedSheet(t, folders)
		rows := sheetRows(text, 8)
		for name, foot := range feet {
			for at := 1; at < len(rows); at++ {
				if at%2 == 0 {
					typed := slices.Clone(rows)
					for _, line := range rng.Perm(len(rows) - 1)[:2] {
						line++
						place := 7 * rng.IntN(len(strings.Fields(rows[line])))
						wrong := "Q"
						if rows[line][place:place+1] == wrong {
							wrong = "R"
						}
						typed[line] = rows[line][:place] + wrong + rows[line][place+1:]
					}
					if got, err := DecodeSheet(twoPages(typed, at, foot+"\n")); !errors.Is(err, ErrSheet) {
						t.Errorf("%d folders, two wrong characters, %s before line %d: %v, %v; want a refusal", folders, name, at, got, err)
					}
					continue
				}
				missing := 1 + rng.IntN(len(rows)-1)
				got, err := DecodeSheet(twoPages(slices.Delete(slices.Clone(rows), missing, missing+1), at, foot+"\n"))
				// The last line may have the checksum and nothing else: the
				// sheet is whole then, but as uncertain as one that never had any.
				if err == nil && (got.Checked() || got.Corrected || missing < len(rows)-1 || !sameSheet(got, s)) {
					t.Errorf("%d folders, line %d missing, %s before line %d: %v; want a refusal", folders, missing, name, at, got)
				}
			}
		}
	}
}

// TestSheetWithoutChecksumOnSeveralPages: nothing proves what is read of a
// sheet printed by 0.14.4 or before. It is read across the pages all the same,
// but a line that could be one of the sheet, badly copied, is not left out.
func TestSheetWithoutChecksumOnSeveralPages(t *testing.T) {
	for _, folders := range []int{1, 3} {
		s, _ := printedSheet(t, folders)
		rows := sheetRows(earlierSheet(t, s), 8)
		for name, foot := range feet {
			for at := 1; at <= len(rows); at++ {
				if got, err := DecodeSheet(twoPages(rows, at, foot+"\n")); err != nil || got.Corrected || got.Checked() || !sameSheet(got, s) {
					t.Errorf("%d folders, %s before line %d: %v, %v", folders, name, at, got, err)
				}
				line := min(at, len(rows)-1)
				row := rows[line]
				for what, bad := range map[string]string{
					"a character too many": "A" + row, "a character that it cannot have": "-" + row[1:],
					"a group missing": strings.TrimSpace(row[min(6, len(row)):]), "nothing": "",
				} {
					typed := slices.Clone(rows)
					typed[line] = bad
					got, err := DecodeSheet(twoPages(typed, at, foot+"\n"))
					if err == nil {
						got.CreatedNs = s.CreatedNs // the end of the last line: a wrong date changes nothing
						if !sameSheet(got, s) {
							t.Errorf("%d folders, %s on line %d, %s before it: another sheet is read: %v", folders, what, line, name, got)
						}
					}
				}
			}
		}
	}
}

// TestSheetTypedInOneGo: neither the spaces nor the line breaks are needed.
func TestSheetTypedInOneGo(t *testing.T) {
	for _, folders := range []int{1, 2, 6} {
		s, text := printedSheet(t, folders)
		for name, typed := range map[string]string{
			"without a space":    text,
			"in small letters":   strings.ToLower(text),
			"in one line":        strings.Join(sheetRows(text, 8), " "),
			"one group per line": strings.Join(sheetRows(text, 1), "\n"),
			"cut anywhere":       text[:7] + "\n" + text[7:101] + "\n" + text[101:222] + "\n" + text[222:],
			"with a mistake":     text[:90] + "!" + text[91:],
			"without a checksum": earlierSheet(t, s),
		} {
			if got, err := DecodeSheet(typed); err != nil || !sameSheet(got, s) {
				t.Errorf("%d folders, %s: %v, %v", folders, name, got, err)
			}
		}
	}
}

// TestRefusalNamesNoFoot: the group to look at is one of the sheet, never a
// word or a number of the page.
func TestRefusalNamesNoFoot(t *testing.T) {
	_, text := printedSheet(t, 1)
	rows := sheetRows(text, 8)
	for name, foot := range feet {
		for at := 1; at < len(rows); at++ {
			line := min(at, len(rows)-2)
			short := rows[line][22:27]
			typed := slices.Clone(rows)
			typed[line] = rows[line][:21] + rows[line][22:]
			if _, err := DecodeSheet(twoPages(typed, at, foot+"\n")); err == nil || !strings.Contains(err.Error(), fmt.Sprintf("the group %s has 5 characters", short)) {
				t.Errorf("%s before line %d, a character missing in %s: %v", name, at, short, err)
			}
			// A whole line is missing: no group is wrong.
			typed = slices.Delete(slices.Clone(rows), line, line+1)
			if _, err := DecodeSheet(twoPages(typed, line, foot+"\n")); err == nil || strings.Contains(err.Error(), "the group") {
				t.Errorf("%s, line %d missing: %v", name, line, err)
			}
		}
	}
}

// TestLongTexts: a sheet of many pages, and the longest texts that can be sent
// in its place.
func TestLongTexts(t *testing.T) {
	s, text := printedSheet(t, 200)
	var pages strings.Builder
	for i, row := range sheetRows(text, 8) {
		if pages.WriteString(row + "\n"); i%50 == 49 {
			pages.WriteString("Fiche de secours\n" + feet["the phone"] + "\n\f")
		}
	}
	if got, err := DecodeSheet(pages.String()); err != nil || !sameSheet(got, s) {
		t.Errorf("%d folders: %v", len(s.Folders), err)
	}
	row := sheetRows(text, 8)[1]
	for name, junk := range map[string]string{
		"short lines": strings.Repeat("ABC\n", 1<<18), "empty lines": strings.Repeat("\n", 1<<20),
		"lines of a sheet": strings.Repeat(row+"\n", 1<<14), "one line": strings.Repeat("A", 1<<20),
	} {
		if got, err := DecodeSheet(SheetPrefix + "\n" + junk); !errors.Is(err, ErrSheet) {
			t.Errorf("%s: %v, %v", name, got, err)
		}
	}
}
