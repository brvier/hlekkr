package main

import (
	"strings"
	"testing"

	"hlekkr/core/node"
	"hlekkr/internal/fr"
)

// TestSheetThatOpensNothingYet: a sheet made while its nodes are away opens
// nothing for now, and the command says so, but not in what is printed: it will
// not be true for long. A daemon of version 0.14.4 does not tell.
func TestSheetThatOpensNothingYet(t *testing.T) {
	for _, c := range []struct {
		what      string
		connected []string
		said      bool
	}{{"no node connected", []string{}, true}, {"one connected", []string{idPi}, false}, {"an older daemon", nil, false}} {
		sheet := node.RecoverySheet{Text: testSheet(t), Folders: []string{"docs"}, Nodes: []string{idPi, idPixel}, Connected: c.connected}
		d := newFakeDaemon(t, map[string]any{"POST /recovery-sheet": sheet})
		out, _, err := d.run("recovery-sheet")
		if err != nil {
			t.Fatal(err)
		}
		if said := strings.Contains(d.notes.String(), fr.SheetUnreceived); said != c.said || strings.Contains(out, fr.SheetUnreceived) {
			t.Errorf("%s: aside, %q; in the sheet:\n%s", c.what, d.notes.String(), out)
		}
	}
}
