package node

import (
	"os"
	"path/filepath"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"hlekkr/core/config"
	"hlekkr/core/engine"
)

// sharedByThree links hub, laptop and phone, which share the folder "f".
func sharedByThree(t *testing.T, hub, laptop, phone *tnode) {
	t.Helper()
	all := []*tnode{hub, laptop, phone}
	others := func(n *tnode) []*tnode {
		return slices.DeleteFunc(slices.Clone(all), func(o *tnode) bool { return o == n })
	}
	for _, n := range all {
		for _, o := range others(n) {
			must(t, n.AddPeer(config.Peer{ID: o.ID().String(), Name: o.Name(), Addresses: o.ListenAddrs()}))
		}
	}
	for _, n := range all {
		var with []string
		for _, o := range others(n) {
			with = append(with, o.ID().String())
		}
		must(t, n.AddFolder(config.Folder{ID: "f", Path: n.folder, Devices: with}))
	}
	waitFor(t, "each one told that the others share the folder", 30*time.Second, func() bool {
		return !slices.ContainsFunc(all, func(n *tnode) bool { return len(n.Model().SharingPeers("f")) < 2 })
	})
}

// stalledSoon shortens the delay without progress after which a folder is
// said to be stuck.
func stalledSoon(t *testing.T, after time.Duration) {
	old := StallAfter
	StallAfter = after
	t.Cleanup(func() { StallAfter = old })
}

// needs waits until n needs count files of folder "f".
func needs(t *testing.T, n *tnode, count int) {
	t.Helper()
	waitFor(t, "what is to be received", 30*time.Second, func() bool {
		st, err := n.Folder("f")
		return err == nil && st.NeedFiles == count
	})
}

// atRest checks that n, which needs something that cannot come now, does not
// say that it synchronizes nor that it is stuck, however long this lasts.
func atRest(t *testing.T, n *tnode, why string) {
	t.Helper()
	waitFor(t, "a long time without progress", 30*time.Second, func() bool {
		st, err := n.Folder("f")
		return err == nil && st.State != engine.StateScanning && time.Since(st.LastProgress) > 2*StallAfter
	})
	st, err := n.Folder("f")
	must(t, err)
	if global := n.Status(); st.State != engine.StateIdle || global.State != StateOK {
		t.Errorf("%s: folder %s, device %s with %+v; both should be at rest", why, st.State, global.State, global.Problems)
	}
	if st.NeedFiles == 0 {
		t.Errorf("%s: what is needed is no longer said", why)
	}
}

// TestAtRestWithoutTheDeviceThatHasTheFile: what only an absent device has
// waits for it. The devices that are connected have nothing to give: the
// folder neither synchronizes nor is stuck.
func TestAtRestWithoutTheDeviceThatHasTheFile(t *testing.T) {
	stalledSoon(t, time.Second)
	hub, laptop, phone := newTestNode(t, "hub"), newTestNode(t, "laptop"), newTestNode(t, "phone")
	sharedByThree(t, hub, laptop, phone)
	// Announced while nothing is received, then the phone leaves.
	must(t, hub.SetPaused("f", true))
	must(t, laptop.SetPaused("f", true))
	must(t, os.WriteFile(filepath.Join(phone.folder, "video.mp4"), []byte("taken by the phone"), 0o644))
	needs(t, hub, 1)
	phone.Stop()
	waitFor(t, "the phone gone", 20*time.Second, func() bool { return !hub.Model().Connected(phone.ID()) })
	must(t, hub.SetPaused("f", false))
	waitFor(t, "the laptop still there", 20*time.Second, func() bool { return slices.Contains(hub.Model().SharingPeers("f"), laptop.ID()) })
	atRest(t, hub, "the phone is away, the laptop connected")

	laptop.Stop()
	waitFor(t, "the laptop gone", 20*time.Second, func() bool { return !hub.Model().Connected(laptop.ID()) })
	atRest(t, hub, "nobody is connected")
}

// TestAtRestWhilePaused: nothing is received in a paused folder, on purpose.
func TestAtRestWhilePaused(t *testing.T) {
	stalledSoon(t, time.Second)
	a, b := newTestNode(t, "alpha"), newTestNode(t, "beta")
	link(t, a, b)
	waitFor(t, "connection", 20*time.Second, func() bool { return a.Model().Connected(b.ID()) && b.Model().Connected(a.ID()) })
	must(t, b.SetPaused("f", true))
	must(t, os.WriteFile(filepath.Join(a.folder, "new.txt"), []byte("x"), 0o644))
	needs(t, b, 1)
	atRest(t, b, "the folder is paused")
}

// TestAtRestWhileTheNetworkHolds: the device that has the file is connected,
// but does not exchange the folder on the network it is on.
func TestAtRestWhileTheNetworkHolds(t *testing.T) {
	stalledSoon(t, time.Second)
	hub, laptop, phone := newTestNode(t, "hub"), newTestNode(t, "laptop"), newTestNode(t, "phone")
	sharedByThree(t, hub, laptop, phone)
	must(t, phone.SetNetwork(NetworkUnmetered, nil))
	must(t, phone.SetFolderNetwork("f", config.NetworkWiFiOnly, nil))
	must(t, hub.SetPaused("f", true))
	must(t, laptop.SetPaused("f", true))
	must(t, os.WriteFile(filepath.Join(phone.folder, "video.mp4"), []byte("taken by the phone"), 0o644))
	needs(t, hub, 1)
	must(t, phone.SetNetwork(NetworkMetered, nil))
	waitFor(t, "the folder held by the phone", 20*time.Second, func() bool {
		return hub.Model().Connected(phone.ID()) && !slices.Contains(hub.Model().SharingPeers("f"), phone.ID())
	})
	must(t, hub.SetPaused("f", false))
	atRest(t, hub, "the phone keeps the folder for the Wi-Fi")
	must(t, phone.SetNetwork(NetworkUnmetered, nil))
	waitFor(t, "the video once the phone is on Wi-Fi", 30*time.Second, func() bool {
		return readFile(filepath.Join(hub.folder, "video.mp4")) == "taken by the phone"
	})
}

// TestStuckOnAConnectedDevice: a connected device that does not give what it
// announced is a stall, and is said to be one.
func TestStuckOnAConnectedDevice(t *testing.T) {
	stalledSoon(t, time.Second)
	a, b := newTestNode(t, "alpha"), newTestNode(t, "beta")
	link(t, a, b)
	waitFor(t, "connection", 20*time.Second, func() bool { return a.Model().Connected(b.ID()) && b.Model().Connected(a.ID()) })
	must(t, b.SetPaused("f", true))
	file := filepath.Join(a.folder, "gone.txt")
	must(t, os.WriteFile(file, []byte("announced, then gone"), 0o644))
	needs(t, b, 1)
	must(t, a.SetPaused("f", true)) // it does not notice what follows
	must(t, os.Remove(file))
	must(t, b.SetPaused("f", false))
	waitFor(t, "the stall", 30*time.Second, func() bool { return folderProblem(b, "f", "stalled") != nil })
	if st, err := b.Folder("f"); err != nil || st.State != engine.StateSyncing {
		t.Errorf("state %s, %v: the file is still asked for", st.State, err)
	}
}

// TestNotStuckWhenWhatIsMissingBeginsToCome: hours spent waiting for an
// absent device are not a lack of progress of what another one gives next.
func TestNotStuckWhenWhatIsMissingBeginsToCome(t *testing.T) {
	var ahead atomic.Int64 // what the hub's clock is ahead by
	hub := newTestNodeWith(t, "hub", func(o *Options) {
		o.Now = func() time.Time { return time.Now().Add(time.Duration(ahead.Load())) }
	})
	laptop, phone := newTestNode(t, "laptop"), newTestNode(t, "phone")
	sharedByThree(t, hub, laptop, phone)
	must(t, hub.SetPaused("f", true))
	must(t, laptop.SetPaused("f", true))
	must(t, os.WriteFile(filepath.Join(phone.folder, "video.mp4"), []byte("taken by the phone"), 0o644))
	needs(t, hub, 1)
	needs(t, laptop, 1)
	phone.Stop()
	waitFor(t, "the phone gone", 20*time.Second, func() bool {
		return !hub.Model().Connected(phone.ID()) && !laptop.Model().Connected(phone.ID())
	})
	must(t, hub.SetPaused("f", false))
	must(t, laptop.SetPaused("f", false))
	waitFor(t, "hours of waiting", 30*time.Second, func() bool {
		st, err := hub.Folder("f")
		if err != nil || st.State != engine.StateIdle {
			return false
		}
		if hub.now().Sub(st.LastProgress) >= time.Hour {
			return true
		}
		ahead.Add(int64(time.Hour))
		return false
	})

	var stuck atomic.Pointer[string]
	stop, stopped := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(stopped)
		for {
			if p := folderProblem(hub, "f", "stalled"); p != nil {
				stuck.Store(&p.Message)
				return
			}
			select {
			case <-stop:
				return
			case <-time.After(2 * time.Millisecond):
			}
		}
	}()
	large := randomBytes(64 << 20)
	must(t, os.WriteFile(filepath.Join(laptop.folder, "large.bin"), large, 0o644))
	waitFor(t, "the large file on the hub", 60*time.Second, func() bool {
		st, err := os.Stat(filepath.Join(hub.folder, "large.bin"))
		return err == nil && st.Size() == int64(len(large))
	})
	close(stop)
	<-stopped
	if msg := stuck.Load(); msg != nil {
		t.Fatalf("said to be stuck while the file came: %s", *msg)
	}
}

// TestVaultAtRestWithoutTheDeviceThatHasTheFile: the same on an untrusted
// node.
func TestVaultAtRestWithoutTheDeviceThatHasTheFile(t *testing.T) {
	stalledSoon(t, time.Second)
	node, laptop, phone := newTestNode(t, "node"), newTestNode(t, "laptop"), newTestNode(t, "phone")
	knows(t, node, laptop, "", true)
	knows(t, node, phone, "", true)
	for _, n := range []*tnode{laptop, phone} {
		knows(t, n, node, "untrusted", true)
	}
	for i, n := range []*tnode{laptop, phone} {
		must(t, n.AddFolder(config.Folder{ID: "f", Path: n.folder, Devices: []string{node.ID().String()}}))
		waitFor(t, "the vault of "+n.Name(), 30*time.Second, func() bool {
			st, err := node.Folder("f")
			return err == nil && st.Vault != nil && len(st.Devices) == i+1
		})
	}
	must(t, node.SetPaused("f", true))
	must(t, os.WriteFile(filepath.Join(phone.folder, "video.mp4"), []byte("taken by the phone"), 0o644))
	needs(t, node, 1)
	phone.Stop()
	waitFor(t, "the laptop alone", 20*time.Second, func() bool {
		return !node.Model().Connected(phone.ID()) && slices.Contains(node.Model().SharingPeers("f"), laptop.ID())
	})
	must(t, node.SetPaused("f", false))
	atRest(t, node, "the phone is away, the laptop connected")
}
