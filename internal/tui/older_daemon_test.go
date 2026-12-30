package tui

import (
	"testing"

	"hlekkr/core/node"
	"hlekkr/internal/fr"
)

// TestOlderDaemonConfirmsNothing: a daemon from before the last update applies
// every deletion that waits, whatever the number shown here.
func TestOlderDaemonConfirmsNothing(t *testing.T) {
	f := fixture()
	f.status.API = 0
	f.status.Problems = []node.Problem{{Level: "error", Kind: "mass-deletion", Folder: "notes", Action: "confirm-deletions"}}
	for name, open := range map[string]func(a *App){
		"folder":  func(a *App) { goTo(t, a, entFolder, "notes"); press(a, "d") },
		"problem": func(a *App) { goTo(t, a, entProblem, problemKey(f.status.Problems[0])); press(a, KeyEnter) },
	} {
		a := newApp(f)
		open(a)
		press(a, "o")
		if len(f.calls) != 0 || a.modal != nil || a.err != fr.OlderDaemon {
			t.Errorf("%s: requests %q, modal %T, says %q", name, f.calls, a.modal, a.err)
		}
		f.calls = nil
	}
}
