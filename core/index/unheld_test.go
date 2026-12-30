package index

import (
	"slices"
	"testing"
	"time"

	"hlekkr/core/identity"
	"hlekkr/core/protocol/pb"
)

// TestUnheld: a name waits since the first time it was told to, across a
// restart, until it is forgotten; what every device has of it comes with it.
func TestUnheld(t *testing.T) {
	d, path := openTest(t)
	a, b := identity.DeviceID{1}, identity.DeviceID{2}
	d.put(t, a, "a", nil, nil, &pb.FileInfo{Name: "1", Deleted: true}, &pb.FileInfo{Name: "2", Deleted: true})
	d.put(t, b, "b", nil, nil, &pb.FileInfo{Name: "2", Deleted: true})
	first := time.Unix(1700000000, 0)
	err := d.Update(func(tx *Tx) error {
		for i, name := range []string{"2", "1", "4", "3", "2"} {
			if err := tx.PutUnheld(name, first.Add(time.Duration(i)*time.Hour)); err != nil {
				return err
			}
		}
		return tx.PutLocal(&pb.FileInfo{Name: "2", Size: 7})
	})
	if err != nil {
		t.Fatal(err)
	}
	d.Close()
	if d, err = Open(path, Options{Synchronous: "OFF", Now: fromOne}); err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	since := func(name string, want int64) {
		t.Helper()
		if got, err := d.UnheldSince(name); err != nil || got != want {
			t.Errorf("%s waits since %d, %v, want %d", name, got, err, want)
		}
	}
	since("2", first.UnixNano())
	since("1", first.Add(time.Hour).UnixNano())
	since("other", 0)
	for _, page := range []struct {
		after string
		want  []string
	}{{"", []string{"1", "2", "3"}}, {"3", []string{"4"}}, {"4", nil}} {
		names, err := d.UnheldNames(page.after, 3)
		if err != nil || !slices.Equal(names, page.want) {
			t.Errorf("after %q: %v, %v, want %v", page.after, names, err, page.want)
		}
	}
	err = d.Update(func(tx *Tx) error {
		got, err := tx.Unheld("1", "3")
		if err != nil || len(got) != 2 || got[0].Name != "2" || got[0].Local.GetSize() != 7 || len(got[0].Remotes) != 2 ||
			got[1].Name != "3" || got[1].Local != nil || len(got[1].Remotes) != 0 {
			t.Errorf("from 2 to 3: %+v, %v", got, err)
		}
		return tx.ForgetUnheld("2")
	})
	if err != nil {
		t.Fatal(err)
	}
	since("2", 0)
}
