package tui

import (
	"slices"
	"strings"
	"testing"

	"hlekkr/core/node"
)

// TestConflictWithoutItsFile: of a file that was deleted since, there is only
// the copy to keep. That is what is asked, from the folder as from the problem,
// and nothing offers the file that is not there any more.
func TestConflictWithoutItsFile(t *testing.T) {
	const alone, both = "note.conflict-ABCDEFG-20261206-120000.txt", "report.conflict-ABCDEFG-20261206-120000.txt"
	for from, open := range map[string]func(a *App){
		"the folder":  func(a *App) { goTo(t, a, entFolder, "docs-a1b2c"); press(a, "c", KeyEnter) },
		"the problem": func(a *App) { a.sel = 0; press(a, KeyEnter) },
	} {
		f := fixture()
		f.folders[0].Conflicts, f.folders[0].OriginalsGone = []string{alone, both}, []string{alone}
		f.status.Problems = []node.Problem{
			{Level: "warning", Kind: "conflict", Folder: "docs-a1b2c", Name: alone, Action: "resolve-conflict", OriginalGone: true},
			{Level: "warning", Kind: "conflict", Folder: "docs-a1b2c", Name: both, Action: "resolve-conflict"},
		}
		a := newApp(f)
		if s := oneLine(screen(a, 200, 24)); !strings.Contains(s, "Entrée : garder la copie") {
			t.Errorf("the only choice is not told:\n%s", s)
		}
		open(a)
		s := oneLine(screen(a, 200, 24))
		if len(f.calls) != 0 || !strings.Contains(s, alone) || !strings.Contains(s, "supprimé depuis") || strings.Contains(s, "l'original") {
			t.Errorf("from %s: requests %q, screen:\n%s", from, f.calls, s)
		}
		press(a, "o")
		if want := []string{`POST /conflicts/resolve {"folder":"docs-a1b2c","name":"` + alone + `","keep":"conflict"}`}; !slices.Equal(f.calls, want) {
			t.Errorf("from %s: requests %q", from, f.calls)
		}

		// The other one has its three versions to choose from.
		goTo(t, a, entFolder, "docs-a1b2c")
		press(a, "c", KeyDown, KeyEnter)
		if p, ok := a.modal.(*picker); !ok || len(p.options) != 3 || p.help != both {
			t.Errorf("the choice between two versions: %#v", a.modal)
		}
	}
}
