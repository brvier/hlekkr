package tui

import (
	"testing"

	"hlekkr/core/node"
)

// TestProblemWhere: a file is named after its folder, and alone when it is
// one of the device itself.
func TestProblemWhere(t *testing.T) {
	a := newApp(fixture())
	for _, c := range []struct {
		p    node.Problem
		want string
	}{
		{node.Problem{Folder: "docs", Name: "a.txt"}, " · docs/a.txt"},
		{node.Problem{Name: "state.json.bad"}, " · state.json.bad"},
		{node.Problem{Folder: "docs"}, " · docs"},
		{node.Problem{}, ""},
	} {
		if got := where(c.p, a); got != c.want {
			t.Errorf("%+v: %q, want %q", c.p, got, c.want)
		}
	}
}
