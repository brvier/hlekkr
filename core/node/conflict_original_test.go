package node

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"hlekkr/core/config"
	"hlekkr/core/engine"
	"hlekkr/core/protocol/pb"
)

// withoutOriginal lists the conflict copies whose original is gone: as the
// state of the folder says it, and as the problems do.
func withoutOriginal(t *testing.T, a *tnode, folder string) (state, problems []string) {
	t.Helper()
	f, err := a.Folder(folder)
	must(t, err)
	for _, p := range a.Status().Problems {
		if p.OriginalGone {
			if p.Kind != "conflict" || p.Folder != folder {
				t.Errorf("an original is gone, for %+v", p)
			}
			problems = append(problems, p.Name)
		}
	}
	return f.OriginalsGone, problems
}

// TestConflictWithoutOriginal: a copy whose original was deleted since is the
// only version left. The state says which ones, so that no interface offers to
// keep what is not there any more.
func TestConflictWithoutOriginal(t *testing.T) {
	a := newTestNode(t, "alpha")
	const note, memo = "note.conflict-ABCDEFG-20261205-144723.txt", "sub/memo.conflict-ABCDEFG-20261205-144723-0123abcd.txt"
	// The name of this copy tells only the start of the one of its original.
	long := strings.Repeat("x", 240) + ".txt"
	shortened := engine.ConflictName(long, &pb.FileInfo{ModifiedBy: 1, ModifiedNs: 1})
	must(t, os.MkdirAll(filepath.Join(a.folder, "sub"), 0o755))
	for _, name := range []string{"note.txt", note, "sub/memo.txt", memo, long, shortened} {
		must(t, os.WriteFile(filepath.Join(a.folder, name), []byte(name), 0o644))
	}
	must(t, a.AddFolder(config.Folder{ID: "f", Path: a.folder}))
	conflicts := func() int {
		f, err := a.Folder("f")
		must(t, err)
		return len(f.Conflicts)
	}
	waitFor(t, "the conflicts", time.Minute, func() bool { return conflicts() == 3 })
	if state, problems := withoutOriginal(t, a, "f"); len(state)+len(problems) != 0 {
		t.Errorf("every original is there, and the state says that some are gone: %q, %q", state, problems)
	}
	f, err := a.Folder("f")
	must(t, err)
	if b, err := json.Marshal([]any{f, a.Status()}); err != nil || strings.Contains(string(b), "originalGone") || !strings.Contains(string(b), `"originalsGone":[]`) {
		t.Errorf("nothing is gone, and the answer does not say so (%v): %s", err, b)
	}

	must(t, os.Remove(filepath.Join(a.folder, "sub/memo.txt")))
	must(t, a.Rescan("f"))
	waitFor(t, "one original gone", time.Minute, func() bool {
		state, problems := withoutOriginal(t, a, "f")
		return slices.Equal(state, []string{memo}) && slices.Equal(problems, []string{memo})
	})
	// What the state says is what a choice meets.
	if _, err := a.ResolveConflict("f", memo, engine.KeepOriginal); err == nil {
		t.Error("the original that is gone is kept")
	}
	kept, err := a.ResolveConflict("f", memo, engine.KeepConflict)
	if err != nil || kept != "sub/memo.txt" {
		t.Errorf("the copy is not kept under the name of its original: %q, %v", kept, err)
	}
	waitFor(t, "the conflict settled", time.Minute, func() bool { return conflicts() == 2 })
	if state, problems := withoutOriginal(t, a, "f"); len(state)+len(problems) != 0 {
		t.Errorf("once settled: %q, %q", state, problems)
	}
}

// TestConflictWhoseOriginalIsToCome: a device that receives a folder may have
// the copy before the original, here one that is too large for mobile data. That
// one was not deleted: nothing says that the copy is the only version left.
func TestConflictWhoseOriginalIsToCome(t *testing.T) {
	a, phone := newTestNode(t, "alpha"), newTestNode(t, "phone")
	must(t, phone.SetNetwork(NetworkMetered, nil))
	const copied, other = "film.conflict-ABCDEFG-20261205-144723.txt", "film.conflict-ABCDEFG-20261206-144723.txt"
	must(t, os.MkdirAll(a.folder, 0o755))
	must(t, os.WriteFile(filepath.Join(a.folder, "film.txt"), make([]byte, 5000), 0o644))
	for _, name := range []string{copied, other} {
		must(t, os.WriteFile(filepath.Join(a.folder, name), []byte("small"), 0o644))
	}
	shareBetween(t, a, phone, config.Folder{MobileMaxFileSize: 1000})
	waitFor(t, "the copies alone", time.Minute, func() bool {
		f, err := phone.Folder("f")
		return err == nil && slices.Equal(f.Conflicts, []string{copied, other}) && f.HeldFiles == 1
	})
	// Keeping both does not need the original.
	if kept, err := phone.ResolveConflict("f", other, engine.KeepBoth); err != nil || readFile(filepath.Join(phone.folder, kept)) != "small" {
		t.Errorf("the copy kept as %q: %v", kept, err)
	}
	waitFor(t, "one conflict left", time.Minute, func() bool { list, err := phone.Conflicts("f"); return err == nil && len(list) == 1 })
	listed := func() Conflict {
		list, err := phone.Conflicts("f")
		must(t, err)
		if len(list) != 1 {
			t.Fatalf("the conflicts: %+v", list)
		}
		return list[0]
	}
	state, problems := withoutOriginal(t, phone, "f")
	if c := listed(); len(state)+len(problems) != 0 || c.OriginalGone || c.OriginalExists {
		t.Errorf("the original waits for another network, and is said to be gone, or here: %q, %q, %+v", state, problems, c)
	}

	must(t, phone.SetNetwork(NetworkUnmetered, nil))
	waitFor(t, "the original", time.Minute, func() bool { return listed().OriginalExists })
	must(t, os.Remove(filepath.Join(a.folder, "film.txt")))
	must(t, a.Rescan("f"))
	waitFor(t, "the original deleted elsewhere", time.Minute, func() bool {
		state, problems := withoutOriginal(t, phone, "f")
		return slices.Equal(state, []string{copied}) && slices.Equal(problems, []string{copied})
	})
	if c := listed(); !c.OriginalGone || c.OriginalExists {
		t.Errorf("the original was deleted: %+v", c)
	}
}

// TestGone: a file that this device does not have is gone when every version
// that is not older than another one is a deletion.
func TestGone(t *testing.T) {
	r, pc, away := bareFolder(t, newTestNode(t, "phone"))
	live := func(name string, version ...uint64) *pb.FileInfo {
		fi := photo(name, version[0])
		for i, v := range version[1:] {
			fi.Version.Counters = append(fi.Version.Counters, &pb.Counter{Id: 8 + uint64(i), Value: v})
		}
		return fi
	}
	deleted := func(fi *pb.FileInfo) *pb.FileInfo {
		return &pb.FileInfo{Name: fi.Name, Type: fi.Type, Deleted: true, Version: fi.Version}
	}
	excluded := func(fi *pb.FileInfo) *pb.FileInfo { fi.Invalid = true; return fi }
	r.record(t, []*pb.FileInfo{
		live("here", 1), excluded(live("excluded here", 1)),
		deleted(live("deleted", 2)), deleted(live("made again", 2)), deleted(live("changed meanwhile", 2)),
		{Name: "to be received again", Deleted: true, Invalid: true},
	}, pc,
		live("deleted", 1), live("made again", 2, 1), live("changed meanwhile", 1, 1), live("to be received again", 1),
		live("to come", 1), live("deleted since", 1), excluded(live("kept by another for itself", 1)))
	r.record(t, nil, away, deleted(live("deleted since", 2)), deleted(live("never here", 2)))
	for name, gone := range map[string]bool{
		"here": false, "excluded here": false,
		"deleted": true, "made again": false, "changed meanwhile": false, "to be received again": false,
		"to come": false, "deleted since": true, "kept by another for itself": true, "never here": true, "unknown": true,
	} {
		if r.gone(name) != gone {
			t.Errorf("%s: gone is not %v", name, gone)
		}
	}
}

// TestManyConflictsWithoutOriginal: each copy that is listed by its name costs
// a look at the index, and no other one: the state is read often.
func TestManyConflictsWithoutOriginal(t *testing.T) {
	a := newTestNode(t, "alpha")
	const conflicts = 2 * maxSameProblems
	must(t, os.MkdirAll(a.folder, 0o755))
	for i := range conflicts {
		must(t, os.WriteFile(filepath.Join(a.folder, fmt.Sprintf("note%04d.conflict-ABCDEFG-20261205-144723.txt", i)), []byte("x"), 0o644))
	}
	must(t, a.AddFolder(config.Folder{ID: "f", Path: a.folder}))
	waitFor(t, "the conflicts", time.Minute, func() bool {
		f, err := a.Folder("f")
		return err == nil && len(f.Conflicts) == conflicts
	})
	state, problems := withoutOriginal(t, a, "f")
	named := 0
	for _, p := range a.Status().Problems {
		if p.Kind == "conflict" && p.Name != "" {
			named++
		}
	}
	if len(problems) != named || named < maxSameProblems {
		t.Errorf("%d conflicts are listed by name, and %d of them without an original", named, len(problems))
	}
	if len(state) != maxSameProblems+1 || !slices.Equal(state[:named], problems) {
		t.Errorf("the state of the folder looks at %d conflicts, %d being listed", len(state), named)
	}
}
