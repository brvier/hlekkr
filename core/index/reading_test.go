package index

import (
	"slices"
	"testing"
	"time"

	"hlekkr/core/identity"
	"hlekkr/core/protocol/pb"
)

// TestNeedPage: the needed names that a device announced come page by page,
// with the entries of all devices, without the deletions, which are counted
// apart.
func TestNeedPage(t *testing.T) {
	d, _ := openTest(t)
	a, b := identity.DeviceID{1}, identity.DeviceID{2}
	d.put(t, a, "a", nil, nil, &pb.FileInfo{Name: "1"}, &pb.FileInfo{Name: "2"}, &pb.FileInfo{Name: "3"}, &pb.FileInfo{Name: "4"}, &pb.FileInfo{Name: "5"})
	d.put(t, b, "b", nil, nil, &pb.FileInfo{Name: "2"}, &pb.FileInfo{Name: "6"})
	err := d.Update(func(tx *Tx) error {
		if err := tx.PutLocal(&pb.FileInfo{Name: "2", Size: 7}); err != nil {
			return err
		}
		for name, need := range map[string]*Need{"1": {}, "2": {}, "3": {Deletion: true}, "5": {}, "6": {}} {
			if err := tx.SetNeed(name, need); err != nil {
				return err
			}
		}
		return tx.PutSealedRefs(b, []SealedRef{{Name: "2", KeyID: []byte("key"), Version: &pb.Vector{}}}) // b is an untrusted node
	})
	if err != nil {
		t.Fatal(err)
	}
	names := func(devices []identity.DeviceID, limit int) (names []string) {
		for after := ""; ; {
			page, err := d.NeedPage(devices, after, limit)
			if err != nil {
				t.Fatal(err)
			}
			if len(page) == 0 {
				return names
			}
			for _, e := range page {
				names = append(names, e.Name)
				if e.Name == "2" && (len(e.Remotes) != 2 || e.Remotes[0].Sealed || !e.Remotes[1].Sealed || e.Local == nil || e.Local.Size != 7) ||
					e.Name != "2" && e.Local != nil {
					t.Errorf("entry %+v", e)
				}
			}
			after = page[len(page)-1].Name
		}
	}
	for _, limit := range []int{1, 2, 100} {
		if got := names([]identity.DeviceID{a}, limit); !slices.Equal(got, []string{"1", "2", "5"}) {
			t.Errorf("announced by a, %d by %d: %v", limit, limit, got)
		}
		if got := names([]identity.DeviceID{b, a}, limit); !slices.Equal(got, []string{"1", "2", "5", "6"}) {
			t.Errorf("announced by one of them, %d by %d: %v", limit, limit, got)
		}
	}
	if got := names(nil, 10); got != nil {
		t.Errorf("announced by nobody: %v", got)
	}
	for _, c := range []struct {
		aside map[string]bool
		due   int
	}{{nil, 1}, {map[string]bool{"1": true, "x": true}, 1}, {map[string]bool{"1": true, "3": true}, 0}} {
		if got, err := d.DeletionsDue(c.aside); err != nil || got != c.due {
			t.Errorf("%d deletions due without %v, %v; want %d", got, c.aside, err, c.due)
		}
	}
}

// TestChanges: the count moves with every write, and with nothing else.
func TestChanges(t *testing.T) {
	d, _ := openTest(t)
	count := func() int64 {
		t.Helper()
		n, err := d.Changes()
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	dev := identity.DeviceID{1}
	last := count()
	for what, write := range map[string]func() error{
		"a local entry":   func() error { return d.Update(func(tx *Tx) error { return tx.PutLocal(&pb.FileInfo{Name: "x"}) }) },
		"a remote entry":  func() error { d.put(t, dev, "i", nil, nil, &pb.FileInfo{Name: "x"}); return nil },
		"a value":         func() error { return d.SetMeta("key", []byte("v")) },
		"an entry unsent": func() error { return d.SetUnsent(dev, "x", "too large", time.Now()) },
	} {
		if err := write(); err != nil {
			t.Fatal(err)
		}
		if n := count(); n <= last {
			t.Errorf("%s: %d then %d", what, last, n)
		} else {
			last = n
		}
	}
	if _, err := d.Local("x"); err != nil {
		t.Fatal(err)
	}
	if n := count(); n != last {
		t.Errorf("reading changed the count: %d then %d", last, n)
	}
}
