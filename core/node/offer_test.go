package node

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"hlekkr/core/config"
)

// TestOffers: folders a peer shares and that are not configured here are
// proposed. One that is ignored leaves the proposals, in the configuration
// too, and adding it still accepts it from its proposer. One the peer stops
// sharing is no longer proposed.
func TestOffers(t *testing.T) {
	a, b := newTestNode(t, "alpha"), newTestNode(t, "beta")
	for _, p := range [][2]*tnode{{a, b}, {b, a}} {
		if err := p[0].AddPeer(config.Peer{ID: p[1].ID().String(), Name: p[1].Name(), Addresses: p[1].ListenAddrs()}); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []string{"g", "h"} {
		if err := a.AddFolder(config.Folder{ID: id, Path: filepath.Join(a.dir, id), Devices: []string{b.ID().String()}}); err != nil {
			t.Fatal(err)
		}
	}
	waitFor(t, "g and h offered to beta", 10*time.Second, func() bool { return offered(b, "g") && offered(b, "h") })

	if err := b.IgnoreOffer("g"); err != nil {
		t.Fatal(err)
	}
	if offered(b, "g") {
		t.Fatal("ignored folder still offered")
	}
	if st := b.Status(); len(st.Ignored) != 1 || st.Ignored[0].ID != "g" || st.Ignored[0].Device != a.ID().String() {
		t.Fatalf("ignored: %+v", st.Ignored)
	}
	saved, err := config.Load(filepath.Join(b.dir, "config.toml"))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(saved.IgnoredIDs(), []string{"g"}) {
		t.Fatalf("saved ignored folders: %v", saved.IgnoredIDs())
	}
	if err := b.IgnoreOffer("absent"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("ignoring a folder nobody offers: %v", err)
	}

	// Stopped on a: no longer proposed to b.
	if err := a.RemoveFolder("h"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "h withdrawn", 10*time.Second, func() bool { return !offered(b, "h") })

	// Adding the ignored folder accepts it: shared back with a, synced with
	// a's key, and no longer ignored.
	if err := b.AddFolder(config.Folder{ID: "g", Path: filepath.Join(b.dir, "g")}); err != nil {
		t.Fatal(err)
	}
	if f, _ := b.Config().Folder("g"); !slices.Equal(f.Devices, []string{a.ID().String()}) {
		t.Fatalf("accepted folder shared with %v", f.Devices)
	}
	if len(b.Config().IgnoredFolders) != 0 || len(b.Status().Ignored) != 0 {
		t.Fatal("accepted folder still ignored")
	}
	if err := os.WriteFile(filepath.Join(a.dir, "g", "hello.txt"), []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := a.Rescan("g"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "file on beta", 20*time.Second, func() bool { return readFile(filepath.Join(b.dir, "g", "hello.txt")) == "hello" })
}

// TestAcceptIgnoredWhileProposerAway: after a restart, with the proposer
// absent, an ignored folder is accepted from what the configuration kept:
// shared back with its proposer, whose key it waits for.
func TestAcceptIgnoredWhileProposerAway(t *testing.T) {
	a, b := newTestNode(t, "alpha"), newTestNode(t, "beta")
	for _, p := range [][2]*tnode{{a, b}, {b, a}} {
		if err := p[0].AddPeer(config.Peer{ID: p[1].ID().String(), Name: p[1].Name(), Addresses: p[1].ListenAddrs()}); err != nil {
			t.Fatal(err)
		}
	}
	if err := a.AddFolder(config.Folder{ID: "g", Path: filepath.Join(a.dir, "g"), Devices: []string{b.ID().String()}}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "g offered to beta", 10*time.Second, func() bool { return offered(b, "g") })
	if err := b.IgnoreOffer("g"); err != nil {
		t.Fatal(err)
	}
	a.Stop()
	b.Stop()
	again, err := New(Options{Paths: b.paths, Log: quietLog()})
	if err != nil {
		t.Fatal(err)
	}
	if err := again.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(again.Stop)
	if st := again.Status(); len(st.Offered) != 0 || len(st.Ignored) != 1 {
		t.Fatalf("after a restart: offered %v, ignored %v", st.Offered, st.Ignored)
	}
	if err := again.AddFolder(config.Folder{ID: "g", Path: filepath.Join(b.dir, "g")}); err != nil {
		t.Fatal(err)
	}
	if f, _ := again.Config().Folder("g"); !slices.Equal(f.Devices, []string{a.ID().String()}) {
		t.Fatalf("accepted folder shared with %v", f.Devices)
	}
	if again.FolderKeyGeneration("g") != 0 {
		t.Fatal("a new key was made instead of waiting for the proposer's")
	}
}
