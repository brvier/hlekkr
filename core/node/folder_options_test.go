package node

import (
	"fmt"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"hlekkr/core/brand"
	"hlekkr/core/config"
)

// shareBetween makes a and b share folder "f", with the options set for b.
func shareBetween(t *testing.T, a, b *tnode, options config.Folder) {
	t.Helper()
	knows(t, a, b, "", true)
	knows(t, b, a, "", true)
	if err := a.AddFolder(config.Folder{ID: "f", Path: a.folder, Devices: []string{b.ID().String()}}); err != nil {
		t.Fatal(err)
	}
	options.ID, options.Path, options.Devices = "f", b.folder, []string{a.ID().String()}
	if err := b.AddFolder(options); err != nil {
		t.Fatal(err)
	}
}

// TestDeletionLimitOfTheConfiguration: the number of deletions the user set
// for a folder is the one that counts; the deletions wait, are shown with
// their number, and are applied once confirmed.
func TestDeletionLimitOfTheConfiguration(t *testing.T) {
	a, b := newTestNode(t, "alpha"), newTestNode(t, "beta")
	shareBetween(t, a, b, config.Folder{MassDeleteMax: 5})
	const files, deleted = 100, 12
	name := func(n *tnode, i int) string { return filepath.Join(n.folder, fmt.Sprintf("%03d.txt", i)) }
	for i := range files {
		if err := os.WriteFile(name(a, i), fmt.Appendf(nil, "file %d", i), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	left := func() (n int) {
		for i := range files {
			if _, err := os.Stat(name(b, i)); err == nil {
				n++
			}
		}
		return n
	}
	a.Rescan("f")
	waitFor(t, "the files on beta", 60*time.Second, func() bool { return left() == files && b.Exchanged().Done })
	for i := range deleted {
		os.Remove(name(a, i))
	}
	a.Rescan("f")
	waiting := func() (Problem, bool) {
		for _, p := range b.Status().Problems {
			if p.Kind == "mass-deletion" && p.Folder == "f" {
				return p, true
			}
		}
		return Problem{}, false
	}
	waitFor(t, "beta asking for a confirmation of all the deletions", 60*time.Second, func() bool {
		st, err := b.Folder("f")
		_, shown := waiting()
		return err == nil && shown && st.PendingDeletions == deleted
	})
	if p, _ := waiting(); p.Level != StateWarning || p.Action != "confirm-deletions" || p.Source != "" {
		t.Errorf("the problem shown: %+v", p)
	}
	if n := left(); n != files {
		t.Fatalf("%d files left, %d deletions applied before the confirmation", n, files-n)
	}
	if err := b.ConfirmDeletions("f", deleted); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the confirmed deletions", 60*time.Second, func() bool {
		_, shown := waiting()
		return left() == files-deleted && !shown
	})
	if !hasEventOfFolder(b, "mass-deletion-confirmed", "f") {
		t.Error("the confirmation is not in the history")
	}
}

func hasEventOfFolder(n *tnode, typ, folder string) bool {
	past, _, cancel := n.Events().Subscribe(0)
	cancel()
	for _, e := range past {
		if e.Type == typ && e.Folder == folder {
			return true
		}
	}
	return false
}

// TestPermissionsLeftOut: with sync_permissions = false, a folder neither
// takes the permissions of the others nor gives them its own.
func TestPermissionsLeftOut(t *testing.T) {
	a, b := newTestNode(t, "alpha"), newTestNode(t, "beta")
	off := false
	shareBetween(t, a, b, config.Folder{SyncPermissions: &off})
	write := func(n *tnode, name string, perm os.FileMode) {
		t.Helper()
		p := filepath.Join(n.folder, name)
		if err := os.WriteFile(p, []byte("content of "+name), perm); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(p, perm); err != nil { // whatever the umask
			t.Fatal(err)
		}
		n.Rescan("f")
	}
	perm := func(n *tnode, name string) os.FileMode {
		st, err := os.Stat(filepath.Join(n.folder, name))
		if err != nil {
			return 0
		}
		return st.Mode().Perm()
	}
	write(a, "tool.sh", 0o700)
	waitFor(t, "the tool on beta", 30*time.Second, func() bool { return perm(b, "tool.sh") != 0 && b.Exchanged().Done })
	if p := perm(b, "tool.sh"); p == 0o700 {
		t.Errorf("beta took the permissions of alpha: %o", p)
	}
	if err := os.Chmod(filepath.Join(b.folder, "tool.sh"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Alpha gets this file after beta looked at the other.
	write(b, "next.txt", 0o600)
	waitFor(t, "the next file on alpha", 30*time.Second, func() bool { return perm(a, "next.txt") != 0 && a.Exchanged().Done })
	if p := perm(a, "tool.sh"); p != 0o700 {
		t.Errorf("alpha took the permissions of beta: %o", p)
	}
	if p := perm(b, "tool.sh"); p != 0o600 {
		t.Errorf("the permissions set on beta became %o", p)
	}
}

// TestTrashRetentionOfTheConfiguration: what was replaced or deleted can be
// taken back for as long as the user set, and not after.
func TestTrashRetentionOfTheConfiguration(t *testing.T) {
	const day = 24 * time.Hour
	var ahead atomic.Int64
	a := newTestNodeWith(t, "alpha", func(o *Options) {
		cfg, err := config.Load(o.Paths.ConfigFile)
		if err != nil {
			t.Fatal(err)
		}
		cfg.Options.TrashRetentionDays = 60
		if err := cfg.Save(o.Paths.ConfigFile); err != nil {
			t.Fatal(err)
		}
		o.Now = func() time.Time { return time.Now().Add(time.Duration(ahead.Load())) }
	})
	letter := filepath.Join(a.folder, brand.ReservedDir, "trash", time.Now().UTC().Format("20060102-150405"), "letter.txt")
	must(t, os.MkdirAll(filepath.Dir(letter), 0o700))
	must(t, os.WriteFile(letter, []byte("what the user wrote"), 0o600))
	must(t, a.AddFolder(config.Folder{ID: "f", Path: a.folder}))
	r, err := a.runner("f")
	must(t, err)
	for d := range 60 {
		must(t, r.eng.CleanReserved())
		if got := readFile(letter); got != "what the user wrote" {
			t.Fatalf("two months are kept, after %d days: %q", d, got)
		}
		ahead.Add(int64(day))
	}
	must(t, r.eng.CleanReserved())
	if _, err := os.Stat(letter); !os.IsNotExist(err) {
		t.Fatalf("still there after two months: %v", err)
	}
}
