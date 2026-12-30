package main

import (
	"strings"
	"testing"

	"hlekkr/core/brand"
	"hlekkr/core/model"
	"hlekkr/core/node"
)

// TestIdentifierIsOneWord: the identifier of a folder may come from another
// device. In a line to paste into a shell it is one word, whatever it holds.
func TestIdentifierIsOneWord(t *testing.T) {
	const id, word = "docs; touch pwned", "'docs; touch pwned'"
	d := newFakeDaemon(t, map[string]any{
		"GET /status": node.Status{
			Offered:  []model.OfferedFolder{{ID: id, Label: "Docs", Device: idPi}},
			Problems: []node.Problem{{Level: "warning", Kind: "key-rotation", Folder: id, Action: "rotate-key"}},
		},
		"DELETE /folders/" + id: map[string]bool{"ok": true, "ignored": true},
	})
	for _, tc := range []struct {
		args []string
		want []string
	}{
		{[]string{"status"}, []string{"folder add " + word + " CHEMIN", "folder ignore " + word, "rotate-key " + word}},
		{[]string{"folder", "remove", id}, []string{"folder add " + word}},
	} {
		out, _, err := d.run(tc.args...)
		if err != nil {
			t.Fatal(err)
		}
		for _, want := range tc.want {
			if !strings.Contains(out, want) {
				t.Errorf("%q: no %q in:\n%s", tc.args, want, out)
			}
		}
		if strings.Contains(out, brand.CLIName+" folder add docs;") {
			t.Errorf("%q: the shell would run something:\n%s", tc.args, out)
		}
	}
}
