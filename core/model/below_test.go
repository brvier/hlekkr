package model

import (
	"context"
	"maps"
	"strings"
	"testing"
)

// TestRestoreOfWhatIsBelowAFile: a device had a file under the name that another
// one gave to a directory, and the untrusted node keeps both. A new device gets
// the file, says what is in the way of the rest, and gets it too once the user
// has moved the file.
func TestRestoreOfWhatIsBelowAFile(t *testing.T) {
	key := mustKey(t, 1, 1)
	g := newGroup(t)
	had := map[string]string{"plans": "a file", "plans/house": "a file in a directory"}
	for _, name := range []string{"plans", "plans/house"} {
		s := g.add("with "+name, key)
		s.write(name, had[name])
		if _, err := s.eng.Scan(context.Background()); err != nil {
			t.Fatal(err)
		}
		s.connect(-1)
		for range 3 {
			g.deliver()
			if _, err := g.node.vf.Pull(context.Background(), g.node.m); err != nil {
				t.Fatal(err)
			}
		}
		s.disconnect()
	}
	g.trusted = nil
	c := g.add("new", key)
	c.connect(-1)
	g.settle()
	st, err := c.eng.Status()
	if err != nil || len(st.Errors) != 1 || !strings.Contains(st.Errors[0].Message, "parent plans is not a directory here: rename it") {
		t.Fatalf("the new device has %v, errors %v, %v", c.files(), st.Errors, err)
	}
	if err := c.fs.Rename("plans", "plans.txt"); err != nil {
		t.Fatal(err)
	}
	g.settle()
	want := map[string]string{"plans.txt": "a file", "plans/house": "a file in a directory"}
	if st, err := c.eng.Status(); err != nil || len(st.Errors) != 0 || !maps.Equal(c.files(), want) {
		t.Errorf("once the file is moved: %v, errors %v, %v", c.files(), st.Errors, err)
	}
}
