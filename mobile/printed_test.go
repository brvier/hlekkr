package mobile

import (
	"bytes"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"hlekkr/core/protocol/pb"
	"hlekkr/core/vault"
)

// TestPrintedSheetIsReadBack: the core reads a sheet in a copy of all the pages
// that the app or the desktop application prints, with what they write at the
// foot of each, even where the viewer joins two pages without a break.
func TestPrintedSheetIsReadBack(t *testing.T) {
	feet := map[string]string{"the app": appStrings(t)["sheet_page"]}
	for _, lang := range []string{"fr", "en"} {
		var texts map[string]any
		b, err := os.ReadFile("../desktop/src/i18n/" + lang + ".json")
		if err == nil {
			err = json.Unmarshal(b, &texts)
		}
		if err != nil {
			t.Fatal(err)
		}
		feet["the desktop application, "+lang], _ = texts["sheet.page"].(string)
	}
	key := &pb.FolderKey{Generation: 1, Key: bytes.Repeat([]byte{7}, vault.KeySize)}
	text, err := vault.EncodeSheet(vault.NewSheet(bytes.Repeat([]byte{9}, 32), []*pb.SheetFolder{{Id: "photos", Label: "Photos", Keys: []*pb.FolderKey{key}},
		{Id: "docs", Label: "Documents", Keys: []*pb.FolderKey{key}}}, nil, time.Now()))
	if err != nil {
		t.Fatal(err)
	}
	rows := strings.Split(strings.TrimSpace(vault.SheetLayout(text)), "\n")
	for name, foot := range feet {
		if !strings.Contains(foot, "page") {
			t.Fatalf("%s: no foot of a page: %q", name, foot)
		}
		foot = strings.NewReplacer("%1$s", "Fiche de secours", "%2$d", "1", "%3$d", "2", "%1", "28/12/2026 10:00", "%2", "1", "%3", "2").Replace(foot)
		for at := 1; at < len(rows); at++ {
			for _, next := range []string{"", "\n", "\f"} {
				got, err := vault.DecodeSheet(strings.Join(rows[:at], "\n") + "\n" + foot + next + strings.Join(rows[at:], "\n") + "\n" + foot)
				if err != nil || got.Corrected || len(got.Folders) != 2 {
					t.Errorf("%s: %q, then %q before line %d of %d: %v, %v", name, foot, next, at, len(rows)-1, got, err)
				}
			}
		}
	}
}
