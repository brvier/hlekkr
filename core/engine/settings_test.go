package engine

import (
	"context"
	"slices"
	"testing"
	"time"

	"hlekkr/core/index"
)

// TestNeedsFollowTheSettings: what is still to receive is counted again when
// the patterns, or the type of the folder, are not those it was counted with.
func TestNeedsFollowTheSettings(t *testing.T) {
	clock := &testClock{t: time.Unix(1700000000, 0)}
	a, b := newNode(t, "a", clock, Config{}), newNode(t, "b", clock, Config{})
	a.write("kept.txt", "kept")
	a.write("back.log", "first")
	syncAll(t, a, b)
	b.remove("back.log")
	syncAll(t, a, b)
	check := func(when string, change func(*Config), want ...string) {
		t.Helper()
		b.restart(change)
		b.scan()
		if got := b.needs(); !slices.Equal(got, want) {
			t.Fatalf("%s: needs %v, want %v", when, got, want)
		}
	}
	a.write("back.log", "made again")
	a.write("big.iso", "pixels")
	a.write("doc.txt", "text")
	a.scan()
	send(t, a, b)
	check("unchanged", func(*Config) {}, "back.log", "big.iso", "doc.txt")
	check("a pattern", func(c *Config) { c.Ignores = []string{"*.iso", "*.log"} }, "doc.txt")
	check("another", func(c *Config) { c.Ignores = []string{"*.iso"} }, "back.log", "doc.txt")
	check("send only", func(c *Config) { c.Type = SendOnly })
	if st := b.status(); st.State != StateIdle {
		t.Fatalf("a send-only folder that will never receive anything is %s", st.State)
	}
	a.write("doc.txt", "changed")
	a.scan()
	send(t, a, b)
	check("still send only", func(*Config) {})
	check("both ways", func(c *Config) { c.Type = SendReceive }, "back.log", "doc.txt")
	check("no pattern", func(c *Config) { c.Ignores = nil }, "back.log", "big.iso", "doc.txt")

	// An index an earlier version leaves: it does not say what its needs
	// were counted with.
	b.cfg.Ignores = []string{"*.iso"}
	if err := b.db.Update(func(tx *index.Tx) error {
		return tx.SetNeed("doc.txt", nil)
	}); err != nil {
		t.Fatal(err)
	}
	if err := b.db.SetMeta(settingsMeta, nil); err != nil {
		t.Fatal(err)
	}
	check("after an update", func(*Config) {}, "back.log", "doc.txt")
	syncAll(t, a, b)
	if b.exists("big.iso") || b.read("doc.txt") != "changed" || b.read("back.log") != "made again" {
		t.Fatalf("b: %v", liveTree(b))
	}
}

// TestSendOnlyFolderNeedsNothing: changes made elsewhere to what this device
// only sends leave it idle: it does not wait for them.
func TestSendOnlyFolderNeedsNothing(t *testing.T) {
	clock := &testClock{t: time.Unix(1700000000, 0)}
	phone, hub := newNode(t, "phone", clock, Config{Type: SendOnly}), newNode(t, "hub", clock, Config{})
	phone.write("photo.jpg", "pixels")
	phone.write("kept.jpg", "pixels too")
	syncAll(t, phone, hub)
	hub.remove("photo.jpg")
	hub.write("album.txt", "notes")
	hub.scan()
	send(t, hub, phone)
	if st := phone.status(); st.State != StateIdle || st.NeedFiles+st.NeedDeletions != 0 {
		t.Fatalf("status: %+v", st)
	}
	if st, err := phone.f.Pull(context.Background(), newSource(hub)); err != nil || st != (PullStats{}) {
		t.Fatalf("pull: %+v, %v", st, err)
	}
	if !phone.exists("photo.jpg") || phone.exists("album.txt") {
		t.Fatalf("phone: %v", liveTree(phone))
	}
}
