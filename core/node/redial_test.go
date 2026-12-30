package node

import (
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
	"time"

	"hlekkr/core/config"
)

// relay forwards TCP connections to a target and can drop them the way a
// network that goes away does: the client side is closed, the target side
// stays open and hears nothing more (no FIN reaches it).
type relay struct {
	ln     net.Listener
	mu     sync.Mutex
	client []net.Conn
	target []net.Conn
	// cutAfter, when set, closes both sides of each connection this long
	// after it opens.
	cutAfter time.Duration
}

func startRelay(t *testing.T, target string) *relay {
	return startCuttingRelay(t, target, 0)
}

func startCuttingRelay(t *testing.T, target string, cutAfter time.Duration) *relay {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	r := &relay{ln: ln, cutAfter: cutAfter}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			u, err := net.Dial("tcp", target)
			if err != nil {
				c.Close()
				continue
			}
			r.mu.Lock()
			r.client = append(r.client, c)
			r.target = append(r.target, u)
			r.mu.Unlock()
			if r.cutAfter > 0 {
				time.AfterFunc(r.cutAfter, func() { c.Close(); u.Close() })
			}
			// io.Copy never closes its destination: a dropped client side
			// leaves the target side open and silent.
			go io.Copy(u, c)
			go io.Copy(c, u)
		}
	}()
	t.Cleanup(func() {
		ln.Close()
		r.mu.Lock()
		defer r.mu.Unlock()
		for _, c := range append(r.client, r.target...) {
			c.Close()
		}
	})
	return r
}

func (r *relay) addr() string { return r.ln.Addr().String() }

// dropSilently closes the client side of every current connection.
func (r *relay) dropSilently() {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, c := range r.client {
		c.Close()
	}
	r.client = nil
}

func connectedEvents(n *tnode) int {
	return len(n.Events().Recent(1000, func(e Event) bool { return e.Type == "device-connected" }))
}

// TestRedialAfterSilentDrop: a phone whose network went away dials the hub
// again while the hub still holds the old session, whose close never reached
// it. The new connection replaces the old session at once (not after the
// hub's idle timeout), and the phone does not loop on refused connections
// (found on the emulator, phase 5).
func TestRedialAfterSilentDrop(t *testing.T) {
	phone, hub := newTestNode(t, "phone"), newTestNode(t, "hub")
	r := startRelay(t, hub.ListenAddrs()[0])
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	// Only the phone dials, through the relay.
	must(phone.AddPeer(config.Peer{ID: hub.ID().String(), Name: "hub", Addresses: []string{r.addr()}}))
	must(hub.AddPeer(config.Peer{ID: phone.ID().String(), Name: "phone"}))
	must(phone.AddFolder(config.Folder{ID: "f", Path: phone.folder, Type: "sendonly", Devices: []string{hub.ID().String()}}))
	must(hub.AddFolder(config.Folder{ID: "f", Path: hub.folder, Type: "receiveonly", Devices: []string{phone.ID().String()}}))
	waitFor(t, "connection", 10*time.Second, func() bool {
		return phone.Model().Connected(hub.ID()) && hub.Model().Connected(phone.ID())
	})
	before := connectedEvents(phone)

	r.dropSilently()
	t0 := time.Now()
	os.WriteFile(filepath.Join(phone.folder, "after.txt"), []byte("sent after the drop"), 0o644)
	must(phone.Rescan("f"))
	waitFor(t, "the file on the hub", 15*time.Second, func() bool {
		return readFile(filepath.Join(hub.folder, "after.txt")) == "sent after the drop"
	})
	// Well under the hub's idle timeout (4 pings + 30 s): the old session
	// was replaced, not timed out.
	if d := time.Since(t0); d > 10*time.Second {
		t.Fatalf("reconnected after %s", d)
	}
	time.Sleep(2 * time.Second)
	if !phone.Model().Connected(hub.ID()) || !hub.Model().Connected(phone.ID()) {
		t.Fatal("the new session did not last")
	}
	if n := connectedEvents(phone) - before; n > 3 {
		t.Fatalf("%d connections after the drop: the phone loops", n)
	}
}

// TestReconnectResumesPull: the hub already knows a file but could not get
// it (its source went away mid-transfer; here: the file was unreadable).
// When the source connects again, it resends nothing the hub already has:
// the connection itself starts the transfer, not the hub's next retry
// (found on the emulator, phase 5).
func TestReconnectResumesPull(t *testing.T) {
	phone, hub := newTestNode(t, "phone"), newTestNode(t, "hub")
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	// The phone learns the hub's address only once the photo is unreadable.
	must(phone.AddPeer(config.Peer{ID: hub.ID().String(), Name: "hub"}))
	must(hub.AddPeer(config.Peer{ID: phone.ID().String(), Name: "phone"}))
	must(phone.AddFolder(config.Folder{ID: "f", Path: phone.folder, Type: "sendonly", Devices: []string{hub.ID().String()}}))
	must(hub.AddFolder(config.Folder{ID: "f", Path: hub.folder, Type: "receiveonly", Devices: []string{phone.ID().String()}}))

	photo := filepath.Join(phone.folder, "IMG_0001.jpg")
	must(os.WriteFile(photo, []byte("a photo the hub cannot read yet"), 0o644))
	must(phone.Rescan("f"))
	waitFor(t, "the photo scanned", 10*time.Second, func() bool {
		p, err := phone.FolderFiles("f", "", 0)
		return err == nil && len(p.Files) == 1
	})
	must(os.Chmod(photo, 0))
	t.Cleanup(func() { os.Chmod(photo, 0o644) })
	phone.DeviceFound(hub.ID().String(), "127.0.0.1", port(t, hub.ListenAddrs()[0]))
	waitFor(t, "the hub needing the photo", 10*time.Second, func() bool {
		st, _ := hub.Folder("f")
		return st.NeedFiles == 1 && hub.Model().Connected(phone.ID())
	})
	time.Sleep(1500 * time.Millisecond) // the transfer fails: the source cannot read the photo
	if st, _ := hub.Folder("f"); st.NeedFiles != 1 {
		t.Fatal("the hub got an unreadable photo")
	}

	must(os.Chmod(photo, 0o644))
	t0 := time.Now()
	phone.closeSessions("test")
	waitFor(t, "the photo on the hub", 15*time.Second, func() bool {
		return readFile(filepath.Join(hub.folder, "IMG_0001.jpg")) == "a photo the hub cannot read yet"
	})
	// The hub's retry comes 10 s after the failure at the earliest.
	if d := time.Since(t0); d > 6*time.Second {
		t.Fatalf("the photo arrived %s after the reconnection: on the hub's retry", d)
	}
}

func port(t *testing.T, addr string) int {
	t.Helper()
	_, p, err := net.SplitHostPort(addr)
	if err != nil {
		t.Fatal(err)
	}
	n, err := strconv.Atoi(p)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// TestWiFiBackAfterSilentDrop: a phone's Wi-Fi only folder on the way from
// Wi-Fi to mobile data and back, each change cutting the connection without
// the hub hearing it: the photo taken on mobile data waits, then goes once
// the phone is on Wi-Fi again (the emulator acceptance, phase 5).
func TestWiFiBackAfterSilentDrop(t *testing.T) {
	phone, hub := newTestNode(t, "phone"), newTestNode(t, "hub")
	r := startRelay(t, hub.ListenAddrs()[0])
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(phone.AddPeer(config.Peer{ID: hub.ID().String(), Name: "hub", Addresses: []string{r.addr()}}))
	must(hub.AddPeer(config.Peer{ID: phone.ID().String(), Name: "phone"}))
	must(phone.AddFolder(config.Folder{ID: "f", Path: phone.folder, Type: "sendonly", Network: config.NetworkWiFiOnly,
		Devices: []string{hub.ID().String()}}))
	must(hub.AddFolder(config.Folder{ID: "f", Path: hub.folder, Type: "receiveonly", Devices: []string{phone.ID().String()}}))
	must(phone.SetNetwork(NetworkUnmetered, nil))
	waitFor(t, "connection", 10*time.Second, func() bool { return hub.Model().Connected(phone.ID()) })

	r.dropSilently()
	must(phone.SetNetwork(NetworkMetered, nil))
	waitFor(t, "reconnected on mobile data", 10*time.Second, func() bool {
		return phone.Model().Connected(hub.ID()) && hub.Model().Connected(phone.ID())
	})
	os.WriteFile(filepath.Join(phone.folder, "IMG_0002.jpg"), []byte("taken on mobile data"), 0o644)
	must(phone.Rescan("f"))
	time.Sleep(2 * time.Second)
	if _, err := os.Stat(filepath.Join(hub.folder, "IMG_0002.jpg")); err == nil {
		t.Fatal("sent on mobile data")
	}

	r.dropSilently()
	must(phone.SetNetwork(NetworkUnmetered, nil))
	// A transfer cut by the change of connection is tried again 10 s later.
	waitFor(t, "the photo on the hub", 60*time.Second, func() bool {
		return readFile(filepath.Join(hub.folder, "IMG_0002.jpg")) == "taken on mobile data"
	})
}

// TestShortSessionsBackOff: a peer that ends every session right after it
// opens is dialed again with a growing delay, not in a loop (the storm seen
// on the emulator, phase 5).
func TestShortSessionsBackOff(t *testing.T) {
	// The reconnection delay capped as in production (tests use 200 ms).
	phone := newTestNodeWith(t, "phone", func(o *Options) { o.DialBackoffMax = time.Minute })
	hub := newTestNode(t, "hub")
	r := startCuttingRelay(t, hub.ListenAddrs()[0], 500*time.Millisecond)
	if err := phone.AddPeer(config.Peer{ID: hub.ID().String(), Name: "hub", Addresses: []string{r.addr()}}); err != nil {
		t.Fatal(err)
	}
	if err := hub.AddPeer(config.Peer{ID: phone.ID().String(), Name: "phone"}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "a first session", 10*time.Second, func() bool { return connectedEvents(phone) > 0 })
	time.Sleep(6 * time.Second)
	// Sessions of 0.5 s: about 10 in 6 s if dialed again at once; with the
	// delay doubling from 1 s, 3 or 4.
	if n := connectedEvents(phone); n > 5 {
		t.Fatalf("%d sessions in 6 s", n)
	}
}
