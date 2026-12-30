package tui

import (
	"strings"
	"testing"

	"hlekkr/core/node"
	"hlekkr/internal/fr"
)

// TestSheetThatOpensNothingYet: made while its nodes are away, a sheet opens
// nothing until one of them is back. A daemon of version 0.14.4 does not tell.
func TestSheetThatOpensNothingYet(t *testing.T) {
	for _, c := range []struct {
		what      string
		connected []string
		said      bool
	}{{"no node connected", []string{}, true}, {"one connected", []string{"pi"}, false}, {"an older daemon", nil, false}} {
		a := newApp(fixture())
		a.open(&sheetView{sheet: node.RecoverySheet{Text: "HLEKKR-RECOVERY-V1:ABCDEF", Folders: []string{"docs"}, Nodes: []string{"pi", "vps"}, Connected: c.connected}})
		if frame := oneLine(screen(a, 250, 40)); strings.Contains(frame, fr.SheetUnreceived) != c.said {
			t.Errorf("%s:\n%s", c.what, frame)
		}
	}
}
