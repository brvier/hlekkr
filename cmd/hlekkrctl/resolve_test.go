package main

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"hlekkr/core/brand"
	"hlekkr/core/engine"
	"hlekkr/core/node"
)

// TestConflictsTellWhatIsThere: a file that is still to come from another device
// was not deleted.
func TestConflictsTellWhatIsThere(t *testing.T) {
	d := newFakeDaemon(t, map[string]any{"GET /folders/docs/conflicts": []node.Conflict{
		{ConflictInfo: engine.ConflictInfo{Original: "here.txt", OriginalExists: true}, OriginalBy: "beta"},
		{ConflictInfo: engine.ConflictInfo{Original: "gone.txt"}, OriginalGone: true},
		{ConflictInfo: engine.ConflictInfo{Original: "to come.txt"}},
	}})
	var out strings.Builder
	if err := run([]string{"--socket", d.sock, "conflicts", "docs"}, strings.NewReader(""), &out, io.Discard); err != nil {
		t.Fatal(err)
	}
	for name, said := range map[string]string{"here.txt": "par beta", "gone.txt": "supprimé depuis", "to come.txt": "absent de cet appareil"} {
		_, about, _ := strings.Cut(out.String(), name+"\n")
		if line, _, _ := strings.Cut(about, "\n"); !strings.Contains(line, said) {
			t.Errorf("%s: %q does not say %q", name, line, said)
		}
	}
}

// TestResolveTellsWhatBecomesOfEach: the answer sends to the trash for a version
// that is there, and gives the name under which the copy is kept.
func TestResolveTellsWhatBecomesOfEach(t *testing.T) {
	s := newStation(t, "alpha")
	suffix := brand.ConflictMarker + "ABCDEFG-20260101-120000.txt"
	for _, name := range []string{"original", "conflict", "both"} {
		s.write(name+".txt", "mine")
		s.write(name+suffix, "theirs")
	}
	s.ctl("folder", "add", "f", s.folder)
	s.until("the conflicts are listed", func() bool { return len(s.state().Conflicts) == 3 })
	trashed := func() (n int) {
		filepath.WalkDir(filepath.Join(s.folder, brand.ReservedDir, "trash"), func(_ string, d os.DirEntry, err error) error {
			if err == nil && !d.IsDir() {
				n++
			}
			return nil
		})
		return n
	}
	for choice, name := range map[string]string{
		"original": "original.txt",
		"conflict": "conflict.txt",
		"both":     "both." + strings.TrimPrefix(suffix, brand.ConflictMarker),
	} {
		before := trashed()
		said := s.ctl("resolve", "f", "--keep", choice, "--", choice+suffix)
		if discarded := trashed() > before; strings.Contains(said, "corbeille") != discarded || !strings.Contains(said, " "+name) {
			t.Errorf("--keep %s, something in the trash: %v, kept as %s: %q", choice, discarded, name, said)
		}
	}
}

// TestStatusTellsThatOnlyTheCopyIsLeft: the file of a conflict may have been
// deleted since. The command leaves the choice to the user, and the state says
// which conflicts have only the copy to keep.
func TestStatusTellsThatOnlyTheCopyIsLeft(t *testing.T) {
	const alone = "il n'en reste que cette copie"
	s := newStation(t, "alpha")
	suffix := brand.ConflictMarker + "ABCDEFG-20260101-120000.txt"
	s.write("deleted"+suffix, "theirs")
	s.write("report.txt", "mine")
	s.write("report"+suffix, "theirs")
	s.ctl("folder", "add", "f", s.folder)
	s.until("the three files are known", func() bool { f := s.state(); return f.LocalFiles == 3 && len(f.Conflicts) == 2 })

	out := s.ctl("status")
	deleted, report := strings.Index(out, "f/deleted"+suffix), strings.Index(out, "f/report"+suffix)
	if deleted < 0 || report < deleted {
		t.Fatalf("the two conflicts, in order: %s", out)
	}
	if !strings.Contains(out[deleted:report], alone) || strings.Contains(out[report:], alone) {
		t.Errorf("which conflict has only its copy left: %s", out)
	}
}
