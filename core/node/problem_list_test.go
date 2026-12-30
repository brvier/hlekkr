package node

import (
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"hlekkr/core/config"
	"hlekkr/core/protocol/pb"
)

// TestThousandsOfFilesInError: the problems name the first files in error
// and the first conflicts of each folder, then say how many more there are.
// The folder itself lists them all.
func TestThousandsOfFilesInError(t *testing.T) {
	a := newTestNode(t, "alpha")
	const unreadable, conflicts = 3*maxSameProblems + 7, maxSameProblems + 2
	must(t, os.MkdirAll(a.folder, 0o755))
	for i := range unreadable {
		must(t, os.WriteFile(filepath.Join(a.folder, fmt.Sprintf("private%04d", i)), []byte("x"), 0))
	}
	for i := range conflicts {
		must(t, os.WriteFile(filepath.Join(a.folder, fmt.Sprintf("note%04d.conflict-ABCDEFG-20261205-144723.txt", i)), []byte("x"), 0o644))
	}
	few := filepath.Join(a.dir, "few")
	must(t, os.MkdirAll(few, 0o755))
	for i := range maxSameProblems + 1 {
		must(t, os.WriteFile(filepath.Join(few, fmt.Sprintf("private%04d", i)), []byte("x"), 0))
	}
	must(t, a.AddFolder(config.Folder{ID: "f", Path: a.folder}))
	must(t, a.AddFolder(config.Folder{ID: "g", Path: few}))
	waitFor(t, "every file looked at", 60*time.Second, func() bool {
		f, err := a.Folder("f")
		g, err2 := a.Folder("g")
		return err == nil && err2 == nil && len(f.Errors) == unreadable && len(f.Conflicts) == conflicts && len(g.Errors) == maxSameProblems+1
	})

	st := a.Status()
	check := func(folder, kind string, total int) {
		t.Helper()
		var names []string
		more := 0
		for _, p := range st.Problems {
			switch {
			case p.Folder != folder || p.Kind != kind:
			case more > 0:
				t.Errorf("%s of %s: %+v after what is left out", kind, folder, p)
			case p.Name != "":
				names = append(names, p.Name)
			default:
				more = p.More
				if p.Action != "" || !strings.HasPrefix(p.Message, fmt.Sprint(more, " more ")) {
					t.Errorf("%s of %s: %+v", kind, folder, p)
				}
			}
		}
		if len(names)+more != total || len(names) > maxSameProblems+1 || !slices.IsSorted(names) {
			t.Errorf("%s of %s: %d named and %d more, of %d", kind, folder, len(names), more, total)
		}
	}
	check("f", "file-error", unreadable)
	check("f", "conflict", conflicts)
	check("g", "file-error", maxSameProblems+1)
	if st.State != StateWarning {
		t.Errorf("state %s", st.State)
	}
}

// TestLeftOutProblemsAreCounted: the list sent to the other devices says how
// many problems it leaves out, those that stand for several included, and the
// device that gets it counts them all, whatever it leaves out itself.
func TestLeftOutProblemsAreCounted(t *testing.T) {
	var ps []Problem
	for i := range maxReportProblems + 9 {
		ps = append(ps, Problem{Level: StateWarning, Kind: "file-error", Folder: "f", Name: fmt.Sprint(i)})
	}
	ps = append(ps, Problem{Level: StateWarning, Kind: "file-error", Folder: "f", More: 5000})
	out := problemsToPB(ps)
	if last := out[len(out)-1]; len(out) != maxReportProblems || last.Kind != "problems-truncated" || !strings.HasPrefix(last.Message, "5010 more ") {
		t.Errorf("%d problems, the last one %+v", len(out), last)
	}
	for _, most := range []reportLimits{memberLimits, nodeLimits} {
		if got := problemsFromPB(out, most); len(got) != most.problems || CountProblems(got) != CountProblems(ps) {
			t.Errorf("%d problems received, which count for %d of %d", len(got), CountProblems(got), CountProblems(ps))
		}
	}
	// What one entry claims to stand for is bounded.
	if got := problemsFromPB([]*pb.Problem{{Kind: "file-error", More: math.MaxUint32}}, memberLimits); CountProblems(got) != maxMore {
		t.Errorf("one problem counts for %d", CountProblems(got))
	}
}

// TestProblemsKeepTheirOrder: the same problems come in the same order at
// each reading. An interface that is refreshed must not move, under the
// pointer, the button that acts on a folder.
func TestProblemsKeepTheirOrder(t *testing.T) {
	a, now := newTestNode(t, "alpha"), time.Now()
	for i := range 8 {
		id := fmt.Sprint("f", i)
		must(t, a.AddFolder(config.Folder{ID: id, Path: filepath.Join(a.dir, id)}))
		a.mu.Lock()
		a.keyRotation[id] = rotationNeed{Device: "D", Name: "phone", Since: now}
		a.mu.Unlock()
		a.addNotice(Problem{Level: StateWarning, Kind: "vault-tampered", Folder: id, Device: "D", Since: now})
		a.addNotice(Problem{Level: StateWarning, Kind: "vault-tampered", Folder: id, Device: "C", Since: now})
	}
	order := func() (out []string) {
		for _, p := range a.Status().Problems {
			out = append(out, p.Kind+" "+p.Folder+" "+p.Device)
		}
		return out
	}
	first := order()
	if len(first) != 24 {
		t.Fatalf("%d problems: %q", len(first), first)
	}
	for range 30 {
		if again := order(); !slices.Equal(again, first) {
			t.Fatalf("the problems moved:\n%q\n%q", first, again)
		}
	}
}
