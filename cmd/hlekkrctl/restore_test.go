package main

import (
	"bytes"
	"strings"
	"testing"

	"hlekkr/core/node"
)

// TestRestoreNotes: a sheet that was put right, or that nothing can check, is
// said to be so in plain French, with the folders the restoration left alone.
func TestRestoreNotes(t *testing.T) {
	var out bytes.Buffer
	c := &cli{out: &output{w: &out}}
	c.restoreNotes(node.RestoreResult{Present: []string{"docs"}, Warnings: []string{"sheet-corrected", "sheet-unchecked"}})
	for _, want := range []string{"docs : déjà sur cet appareil", "Attention : un caractère mal recopié", "pas de somme de contrôle"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("%q is missing from:\n%s", want, &out)
		}
	}
	out.Reset()
	if c.restoreNotes(node.RestoreResult{Folders: map[string]string{"docs": "/r/Docs"}}); out.Len() != 0 {
		t.Errorf("nothing to say, and yet: %s", &out)
	}
}
