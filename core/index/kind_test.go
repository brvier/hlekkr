package index_test

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"hlekkr/core/fsys"
	"hlekkr/core/index"
	"hlekkr/core/vault"
)

// TestIsIndex: the index of a folder and the entries of a vault are told
// apart, even once each was opened by mistake as the other.
func TestIsIndex(t *testing.T) {
	dir := t.TempDir()
	blocks, err := fsys.NewBasicFS(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	asIndex := func(path string) error {
		db, err := index.Open(path, index.Options{})
		if err == nil {
			err = db.Close()
		}
		return err
	}
	asVault := func(path string) error {
		st, err := vault.OpenStore("f", path, blocks, index.Options{})
		if err == nil {
			err = st.Close()
		}
		return err
	}
	for _, c := range []struct {
		name            string
		owner, stranger func(string) error
		want            bool
	}{
		{"index", asIndex, asVault, true},
		{"vault", asVault, asIndex, false},
	} {
		path := filepath.Join(dir, c.name+".db")
		if err := c.owner(path); err != nil {
			t.Fatal(err)
		}
		for _, when := range []string{"new", "after a mistake"} {
			if got, err := index.IsIndex(path); err != nil || got != c.want {
				t.Errorf("%s, %s: %v, %v", c.name, when, got, err)
			}
			if err := c.stranger(path); err == nil {
				t.Fatalf("%s: opened as the other", c.name)
			}
		}
	}

	missing := filepath.Join(dir, "missing.db")
	if got, err := index.IsIndex(missing); got || err == nil {
		t.Errorf("missing: %v, %v", got, err)
	}
	if _, err := os.Stat(missing); !errors.Is(err, fs.ErrNotExist) {
		t.Error("created by the question")
	}
	broken := filepath.Join(dir, "broken.db")
	if err := os.WriteFile(broken, []byte("this is not a database, but it was one before the disk failed"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := index.IsIndex(broken); got || err == nil {
		t.Errorf("broken: %v, %v", got, err)
	}
}
