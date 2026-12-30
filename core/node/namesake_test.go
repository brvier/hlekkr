package node

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"hlekkr/core/config"
)

// TestIDsThatDifferByCase: an index is named after the ID of its folder. On a
// disk that ignores case, two IDs that differ by case only name one index, and
// the files of a folder would go to the devices of the other: only one of the two
// runs. On any other disk they are two folders.
func TestIDsThatDifferByCase(t *testing.T) {
	a := newTestNode(t, "alpha")
	one := ignoresCase(filepath.Dir(a.dbPath("")))
	t.Logf("the disk ignores case: %v", one)
	private := config.Folder{ID: "Docs", Path: filepath.Join(a.dir, "private")}
	must(t, os.MkdirAll(private.Path, 0o700))
	must(t, os.WriteFile(filepath.Join(private.Path, "secret.txt"), nil, 0o600))
	a.put(t, "report.txt")
	must(t, a.AddFolder(config.Folder{ID: "docs", Path: a.folder}))
	if err := a.AddFolder(private); (err != nil) != one {
		t.Fatalf("added: %v", err)
	}
	files := func(id string) (names []string) {
		r, err := a.runner(id)
		if err != nil {
			return nil
		}
		entries, err := r.db.LocalSince(0, 100)
		must(t, err)
		for _, e := range entries {
			names = append(names, e.Name)
		}
		return names
	}
	runs := func(when, id, file string) {
		t.Helper()
		waitFor(t, when+": the scan of "+id, 30*time.Second, func() bool { return len(files(id)) > 0 })
		if got := files(id); !slices.Equal(got, []string{file}) {
			t.Fatalf("%s: %s has %q", when, id, got)
		}
	}
	refused := func(when, id string) {
		t.Helper()
		waitFor(t, when+": "+id+" refused", 10*time.Second, func() bool {
			return strings.Contains(problemOf(a, "folder-error", id), "differ by case only")
		})
	}
	runs("first", "docs", "report.txt")
	if !one {
		runs("first", "Docs", "secret.txt")
		must(t, a.RemoveFolder("docs"))
		runs("alone", "Docs", "secret.txt")
		return
	}
	checkNotAdded(t, a, "Docs")

	// Written by hand in config.toml, even before the other one: the index has
	// the name of its folder.
	a = restarted(t, a, func(c *config.Config) { c.Folders = append([]config.Folder{private}, c.Folders...) })
	runs("written by hand", "docs", "report.txt")
	refused("written by hand", "Docs")
	must(t, a.RemoveFolder("Docs"))
	if !exists(a.dbPath("docs")) {
		t.Fatal("the index of the other folder is gone")
	}

	// The one that runs is removed: the other one starts, with nothing of it.
	a = restarted(t, a, func(c *config.Config) { c.Folders = append(c.Folders, private) })
	runs("both again", "docs", "report.txt")
	refused("both again", "Docs")
	must(t, a.RemoveFolder("docs"))
	a.tryAgain("Docs")
	runs("the first removed", "Docs", "secret.txt")

	// Both there before any index is: the first of the configuration runs.
	for range 3 {
		a.Stop()
		must(t, os.RemoveAll(filepath.Dir(a.dbPath(""))))
		a = restarted(t, a, func(c *config.Config) {
			c.Folders = []config.Folder{{ID: "docs", Path: a.folder}, private}
		})
		runs("no index yet", "docs", "report.txt")
		refused("no index yet", "Docs")
	}
}
