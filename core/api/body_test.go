package api

import (
	"fmt"
	"path/filepath"
	"testing"

	"hlekkr/core/config"
)

// TestBodyThatIsNotUTF8: decoded as it is, a text would lose the bytes that
// JSON cannot carry. The folder would have another label than the one given, a
// pattern would leave out other files, and the answer to a conflict would be
// about another file.
func TestBodyThatIsNotUTF8(t *testing.T) {
	n := newNode(t, config.Folder{ID: "f", Path: filepath.Join(t.TempDir(), "f")})
	h := Handler(n)
	dir := t.TempDir()
	for name, r := range map[string][2]string{
		"label":    {"/folders", fmt.Sprintf(`{"id":"g","path":%q,"label":"%s"}`, filepath.Join(dir, "g"), "caf\xe9")},
		"pattern":  {"/folders", fmt.Sprintf(`{"id":"h","path":%q,"ignore":["%s"]}`, filepath.Join(dir, "h"), "caf\xe9*")},
		"conflict": {"/conflicts/resolve", fmt.Sprintf(`{"folder":"f","name":"%s","keep":"both"}`, "caf\xe9.conflict-ABCDEFG-20261206-120000.txt")},
	} {
		if code, body := ask(t, h, "POST", r[0], r[1]); code != 400 {
			t.Errorf("%s: %d %s, want a refusal", name, code, body)
		}
	}
	if fs := n.Folders(); len(fs) != 1 {
		t.Errorf("a refused request added a folder: %+v", fs)
	}
}
