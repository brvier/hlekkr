package tui

import (
	"slices"
	"strings"
	"testing"

	"hlekkr/core/node"
)

// TestGivingUpANodeAsksFirst: when the interface opens on "restauration en
// attente", Enter must not cost the files that this node alone keeps: it asks,
// and says so. A daemon of version 0.14.4 calls it a warning to clear.
func TestGivingUpANodeAsksFirst(t *testing.T) {
	for _, action := range []string{"give-up-node", "dismiss"} {
		f := fixture()
		f.status.Problems = []node.Problem{{Level: "warning", Kind: "restore-pending", Device: "PIHUB", Action: action, Message: "not accepted yet"}}
		a := newApp(f)
		if frame := oneLine(screen(a, 200, 24)); !strings.Contains(frame, "Entrée : ne plus attendre ce nœud") {
			t.Errorf("%s: the choice is not told:\n%s", action, frame)
		}
		press(a, KeyEnter)
		frame := oneLine(screen(a, 200, 24))
		if len(f.calls) != 0 || !strings.Contains(frame, "Ne plus attendre pi ? Les fichiers que lui seul garde ne reviendront pas : il faudra présenter de nouveau la fiche de secours.") {
			t.Fatalf("%s: requests %q, screen:\n%s", action, f.calls, frame)
		}
		press(a, KeyEsc)
		press(a, KeyEnter, "n")
		if len(f.calls) != 0 {
			t.Errorf("%s: refused, and requests %q", action, f.calls)
		}
		press(a, KeyEnter, "o")
		if want := []string{`POST /problems/dismiss {"kind":"restore-pending","device":"PIHUB"}`}; !slices.Equal(f.calls, want) || a.msg != "pi n'est plus attendu." {
			t.Errorf("%s: requests %q, message %q", action, f.calls, a.msg)
		}
	}
}
