package index

import (
	"slices"
	"testing"

	"hlekkr/core/identity"
	"hlekkr/core/protocol/pb"
)

func TestMetaUnder(t *testing.T) {
	d, _ := openTest(t)
	err := d.Update(func(tx *Tx) error {
		for _, k := range []string{"seen:a", "seen:é/b", "seen:\U0010FFFE", "seen", "seenmore", "sef:x"} {
			if err := tx.SetMeta(k, []byte(k)); err != nil {
				return err
			}
		}
		return tx.SetMeta("seen:a", nil)
	})
	if err != nil {
		t.Fatal(err)
	}
	got, err := d.MetaUnder("seen:")
	if err != nil || len(got) != 2 || string(got["é/b"]) != "seen:é/b" || string(got["\U0010FFFE"]) != "seen:\U0010FFFE" {
		t.Fatalf("%q, %v", got, err)
	}
	if v, err := d.Meta("seen"); err != nil || string(v) != "seen" {
		t.Fatalf("%q, %v", v, err)
	}
}

// TestDirtyBySettings: the names whose need is computed again when the
// settings it depends on have changed, or are not known.
func TestDirtyBySettings(t *testing.T) {
	d, _ := openTest(t)
	a, b := identity.ComputeID([]byte("a"), nil), identity.ComputeID([]byte("b"), nil)
	entry := func(name string) *pb.FileInfo { return &pb.FileInfo{Name: name, Version: ver(1)} }
	names := []string{"forgotten", "here", "needed", "other"}
	settle := func() {
		t.Helper()
		err := d.Update(func(tx *Tx) error {
			for _, name := range names {
				var need *Need
				if name == "needed" || name == "other" {
					need = &Need{Name: name}
				}
				if err := tx.SetNeed(name, need); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	err := d.Update(func(tx *Tx) error {
		if err := tx.PutLocal(entry("here")); err != nil {
			return err
		}
		if err := tx.PutLocal(entry("needed")); err != nil {
			return err
		}
		for dev, names := range map[identity.DeviceID][]string{a: {"here", "needed", "forgotten"}, b: {"forgotten", "other"}} {
			var files []*pb.FileInfo
			for _, name := range names {
				files = append(files, entry(name))
			}
			if _, err := tx.PutRemote(dev, NewBatch([]byte("i"), nil, files)); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	settle()
	for _, tc := range []struct {
		mark func(*Tx) error
		want []string
	}{
		{(*Tx).MarkUnsettledDirty, []string{"forgotten", "needed", "other"}},
		{(*Tx).MarkAllDirty, names},
	} {
		if err := d.Update(tc.mark); err != nil {
			t.Fatal(err)
		}
		got, err := d.DirtyNames(100)
		slices.Sort(got)
		if err != nil || !slices.Equal(got, tc.want) {
			t.Fatalf("%v, %v, want %v", got, err, tc.want)
		}
		settle()
	}
	var got []string
	for after := ""; ; after = got[len(got)-1] {
		page, err := d.RemoteNames(after, 3)
		if err != nil {
			t.Fatal(err)
		}
		if got = append(got, page...); len(page) < 3 {
			break
		}
	}
	if !slices.Equal(got, names) {
		t.Fatalf("%v, want %v", got, names)
	}
}
