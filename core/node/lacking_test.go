package node

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"hlekkr/core/identity"
	"hlekkr/core/index"
	"hlekkr/core/protocol/pb"
)

// TestLackedBy: the search goes on from the last file found, and says that
// nothing is lacking only after the whole index.
func TestLackedBy(t *testing.T) {
	n := newTestNode(t, "phone")
	r, pc, _ := bareFolder(t, n)
	var all []*pb.FileInfo
	for i := range 3 * filesPageMax {
		all = append(all, photo(fmt.Sprintf("%04d", i), 1))
	}
	r.record(t, all, pc, all[:2000]...)
	expect := func(when, want string) {
		t.Helper()
		if got, err := n.lackedBy(r, []taker{{id: pc}}); err != nil || got != want {
			t.Errorf("%s: %q, %v; want %q", when, got, err, want)
		}
	}
	expect("a third is missing", "2000")
	expect("the same is still missing", "2000")
	r.record(t, []*pb.FileInfo{photo("0500", 2)}, pc, all[2000:2700]...)
	expect("the search goes on from there", "2700")
	r.record(t, nil, pc, all[2700:]...)
	expect("back to what changed before", "0500")
	r.record(t, nil, pc, photo("0500", 2))
	expect("nothing is missing", "")
	read := r.lack.at
	expect("nothing changed", "")
	if r.lack.at != read {
		t.Error("the index was read again although nothing changed")
	}
	r.record(t, []*pb.FileInfo{photo("0100", 2)}, pc)
	expect("a file changed", "0100")
	if got, err := n.lackedBy(r, nil); err != nil || got != "" {
		t.Errorf("nobody takes anything: %q, %v", got, err)
	}
}

// TestTakes: what a device said of a file tells whether it is to receive the
// one that is here.
func TestTakes(t *testing.T) {
	dev := identity.DeviceID{1}
	at := func(version uint64, change func(fi *pb.FileInfo)) *pb.FileInfo {
		fi := photo("f", version)
		if change != nil {
			change(fi)
		}
		return fi
	}
	invalid := func(fi *pb.FileInfo) { fi.Invalid = true }
	for name, c := range map[string]struct {
		theirs              *pb.FileInfo
		takes, onlyReceives bool // what it does, and if its folder only receives
	}{
		"has never heard of it":                   {nil, true, true},
		"has it":                                  {at(2, nil), false, false},
		"has an older one":                        {at(1, nil), true, true},
		"has a later one":                         {at(3, nil), false, false},
		"has deleted it since":                    {at(3, func(fi *pb.FileInfo) { fi.Deleted, fi.Blocks = true, nil }), false, false},
		"keeps another under this very version":   {at(2, invalid), false, false},
		"does not say what it has since an older": {at(1, invalid), false, true},
		"has nothing there any more":              {&pb.FileInfo{Name: "f", Deleted: true, Invalid: true}, true, true},
	} {
		e := index.LocalRemotes{Local: at(2, nil), Remotes: []index.RemoteEntry{{Device: identity.DeviceID{2}, File: at(2, nil)}}}
		if c.theirs != nil {
			e.Remotes = append(e.Remotes, index.RemoteEntry{Device: dev, File: c.theirs})
		}
		if got := (taker{dev, false}).takes(e); got != c.takes {
			t.Errorf("a device that %s: takes it %v", name, got)
		}
		if got := (taker{dev, true}).takes(e); got != c.onlyReceives {
			t.Errorf("a device that only receives and %s: takes it %v", name, got)
		}
	}
}

// TestExchangedOnceForTheSameIndex: a background synchronization asks every
// second whether it is over, for minutes: a large index is not read each
// time.
func TestExchangedOnceForTheSameIndex(t *testing.T) {
	a, b := newTestNode(t, "alpha"), newTestNode(t, "beta")
	link(t, a, b)
	must(t, os.WriteFile(filepath.Join(a.folder, "one"), []byte("1"), 0o644))
	waitFor(t, "the first file exchanged", 30*time.Second, func() bool {
		return readFile(filepath.Join(b.folder, "one")) == "1" && a.Exchanged().Done
	})
	r, err := a.runner("f")
	must(t, err)
	var many []*pb.FileInfo
	for i := range 5000 {
		many = append(many, photo(fmt.Sprintf("many%04d", i), 1))
	}
	r.record(t, many, b.ID(), many...)
	// A scan may be under way, or start: the index is not read meanwhile.
	var once time.Duration
	waitFor(t, "the index read", 30*time.Second, func() bool {
		start := time.Now()
		ex := a.Exchanged()
		once = time.Since(start)
		return ex.Done
	})
	start := time.Now()
	for range 100 {
		if ex := a.Exchanged(); !ex.Done && ex.Reason != "f: scanning" {
			t.Fatalf("no longer over: %+v", ex)
		}
	}
	if took := time.Since(start); took > 20*once {
		t.Errorf("asked 100 times in %v, %v for the first time: the index is read each time", took, once)
	}
}
