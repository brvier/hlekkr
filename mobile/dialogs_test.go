package mobile

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestAndroidDialogsScroll: on a phone lying down, or with large letters, what
// a dialog says or offers may be longer than the screen, which cuts what does
// not scroll: its last choices could not be reached. A field alone always fits.
func TestAndroidDialogsScroll(t *testing.T) {
	files, err := filepath.Glob(appSource + "ui/*.kt")
	if err != nil {
		t.Fatal(err)
	}
	dialogs := 0
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, after := range strings.Split(string(b), "AlertDialog(\n")[1:] {
			dialogs++
			arguments := enclosed(after, '(', ')')
			_, text, _ := strings.Cut(arguments, " text = {")
			if text = enclosed(text, '{', '}'); !strings.Contains(text, "verticalScroll(") && !strings.Contains(text, "TextField(") {
				t.Errorf("%s: what this dialog shows does not scroll: %s", filepath.Base(f), strings.Join(strings.Fields(text), " "))
			}
		}
	}
	if dialogs < 3 {
		t.Errorf("%d dialogs found", dialogs)
	}
}
