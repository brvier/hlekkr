package node

import (
	"testing"
	"time"

	"hlekkr/core/config"
)

// A folder that only one of two devices shares with the other: nothing is
// exchanged, and both of them say so until the second one shares it back.
func TestShareOnOneSideIsShownOnBoth(t *testing.T) {
	phone, hub := newTestNode(t, "phone"), newTestNode(t, "hub")
	for _, p := range [][2]*tnode{{phone, hub}, {hub, phone}} {
		if err := p[0].AddPeer(config.Peer{ID: p[1].ID().String(), Name: p[1].Name(), Addresses: p[1].ListenAddrs()}); err != nil {
			t.Fatal(err)
		}
	}
	if err := hub.AddFolder(config.Folder{ID: "f", Path: hub.folder}); err != nil {
		t.Fatal(err)
	}
	if err := phone.AddFolder(config.Folder{ID: "f", Path: phone.folder, Devices: []string{hub.ID().String()}}); err != nil {
		t.Fatal(err)
	}
	oneSided := func(n, about *tnode) bool {
		for _, p := range n.Status().Problems {
			if p.Kind == "share-one-sided" && p.Folder == "f" && p.Device == about.ID().String() && p.Source == "" {
				return true
			}
		}
		return false
	}
	waitFor(t, "a problem on the device that shares", 20*time.Second, func() bool { return oneSided(phone, hub) })
	waitFor(t, "a problem on the other one", 20*time.Second, func() bool { return oneSided(hub, phone) })
	waitFor(t, "an event there too", 20*time.Second, func() bool {
		return len(hub.Events().Recent(100, func(e Event) bool { return e.Type == "share-one-sided" && e.Folder == "f" })) > 0
	})

	if err := hub.ShareFolder("f", phone.ID()); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the end of both problems", 20*time.Second, func() bool { return !oneSided(phone, hub) && !oneSided(hub, phone) })
}
