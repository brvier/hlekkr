package node

import (
	"net"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"hlekkr/core/config"
	"hlekkr/core/identity"
	"hlekkr/core/pairing"
	"hlekkr/core/protocol/pb"
)

// fadingLink forwards connections to a target until this device leaves the
// network they go through: nothing moves any more, and nothing is closed.
type fadingLink struct {
	ln        net.Listener
	gone, end chan struct{}
}

// startFadingLink starts a link that carries rate bytes per second at most
// each way.
func startFadingLink(t *testing.T, target string, rate int) *fadingLink {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	must(t, err)
	l := &fadingLink{ln: ln, gone: make(chan struct{}), end: make(chan struct{})}
	t.Cleanup(func() { ln.Close(); close(l.end) })
	forward := func(dst, src net.Conn) {
		defer dst.Close()
		defer src.Close()
		src.(*net.TCPConn).SetReadBuffer(16 << 10)
		buf := make([]byte, 16<<10)
		for {
			n, err := src.Read(buf)
			time.Sleep(time.Duration(n) * time.Second / time.Duration(rate))
			select {
			case <-l.gone:
				<-l.end
				return
			default:
			}
			if _, werr := dst.Write(buf[:n]); err != nil || werr != nil {
				return
			}
		}
	}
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
			go forward(u, c)
			go forward(c, u)
		}
	}()
	return l
}

func (l *fadingLink) addr() string { return l.ln.Addr().String() }

func (l *fadingLink) fade() {
	l.ln.Close()
	close(l.gone)
}

// phoneBehind makes a phone that reaches a hub through link, or else
// directly, and share folder "f" with it.
func phoneBehind(t *testing.T, hub *tnode, link *fadingLink) *tnode {
	t.Helper()
	phone := newTestNode(t, "phone")
	must(t, phone.SetNetwork(NetworkUnmetered, []string{"192.168.1.20", "2001:db8:1::20"}))
	goThrough(t, phone, hub, link)
	return phone
}

// goThrough links a device to a hub that it reaches through link, or else
// directly, and shares folder "f" between them.
func goThrough(t *testing.T, n, hub *tnode, link *fadingLink) {
	t.Helper()
	must(t, hub.AddPeer(config.Peer{ID: n.ID().String(), Name: n.Name()}))
	must(t, n.AddPeer(config.Peer{ID: hub.ID().String(), Name: "hub", Addresses: []string{link.addr(), hub.ListenAddrs()[0]}}))
	must(t, hub.AddFolder(config.Folder{ID: "f", Path: hub.folder, Devices: []string{n.ID().String()}}))
	must(t, n.AddFolder(config.Folder{ID: "f", Path: n.folder, MobileMaxFileSize: 25 << 20, Devices: []string{hub.ID().String()}}))
	waitFor(t, "connection", 30*time.Second, func() bool {
		return n.Model().Connected(hub.ID()) && hub.Model().Connected(n.ID())
	})
	if got := n.session(hub.ID()).RemoteAddr(); got != link.addr() {
		t.Fatalf("connected through %s, not through the link", got)
	}
}

// TestNetworkChangeDoesNotWaitForTheOldNetwork: a phone leaves the Wi-Fi in
// the middle of an upload. The connections it had swallow nothing more, and
// the change does not wait for them.
func TestNetworkChangeDoesNotWaitForTheOldNetwork(t *testing.T) {
	hub := newTestNode(t, "hub")
	wifi := startFadingLink(t, hub.ListenAddrs()[0], 8<<20)
	phone := phoneBehind(t, hub, wifi)
	must(t, os.WriteFile(filepath.Join(phone.folder, "video.mp4"), randomBytes(200<<20), 0o644))
	must(t, phone.Rescan("f"))
	waitFor(t, "the upload", 60*time.Second, func() bool {
		parts, _ := filepath.Glob(filepath.Join(hub.folder, ".hlekkr", "tmp", "*"))
		return len(parts) > 0
	})
	wifi.fade()
	time.Sleep(2 * time.Second) // the upload fills what is left of the connection
	start := time.Now()
	must(t, phone.SetNetwork(NetworkMetered, []string{"10.0.0.2"}))
	if d := time.Since(start); d > 10*time.Second {
		t.Fatalf("the change took %s", d.Round(time.Second))
	}
	waitFor(t, "the hub on the other network", 20*time.Second, func() bool { return phone.Model().Connected(hub.ID()) })
}

// TestWiFiToAnotherWiFi: the connections opened on a Wi-Fi are dead on the
// next one, although the network is of the same kind. A new temporary address,
// or a network that gives no address yet, is not another network.
func TestWiFiToAnotherWiFi(t *testing.T) {
	hub := newTestNode(t, "hub")
	wifi := startFadingLink(t, hub.ListenAddrs()[0], 64<<20)
	phone := phoneBehind(t, hub, wifi)
	before := phone.session(hub.ID())
	must(t, phone.SetNetwork(NetworkUnmetered, []string{"2001:db8:1::beef", "192.168.1.20"}))
	must(t, phone.SetNetwork(NetworkUnmetered, []string{}))
	must(t, phone.SetNetwork(NetworkUnmetered, []string{"192.168.1.20", "2001:db8:1::beef"}))
	if phone.session(hub.ID()) != before || before.Err() != nil {
		t.Fatal("the session of the same network was closed")
	}

	wifi.fade()
	must(t, phone.SetNetwork(NetworkUnmetered, []string{"10.0.0.33"}))
	must(t, os.WriteFile(filepath.Join(phone.folder, "after.txt"), []byte("on the other Wi-Fi"), 0o644))
	waitFor(t, "a file written on the other Wi-Fi", 20*time.Second, func() bool {
		return readFile(filepath.Join(hub.folder, "after.txt")) == "on the other Wi-Fi"
	})
}

// TestNetworkReportsAtOnce: the system may report two networks at the same
// moment, from two threads. The folders follow the one that is kept.
func TestNetworkReportsAtOnce(t *testing.T) {
	n := newTestNode(t, "phone")
	must(t, n.AddFolder(config.Folder{ID: "camera", Path: n.folder, Network: config.NetworkWiFiOnly}))
	for round := range 1500 {
		var wg sync.WaitGroup
		begin := make(chan struct{})
		for _, kind := range []string{NetworkMetered, NetworkUnmetered} {
			wg.Go(func() {
				<-begin
				if err := n.SetNetwork(kind, nil); err != nil {
					t.Error(err)
				}
			})
		}
		close(begin)
		wg.Wait()
		mobile := n.Network() == NetworkMetered
		if n.Model().Held("camera") != mobile || n.metered.Load() != mobile {
			t.Fatalf("round %d, on %s: a Wi-Fi only folder held: %v, traffic counted: %v", round, n.Network(), n.Model().Held("camera"), n.metered.Load())
		}
	}
}

// TestNetworkFlap: a network that changes twice in two seconds (a Wi-Fi seen,
// lost, then back) ends short sessions one after the other. The device is
// called again at once all the same.
func TestNetworkFlap(t *testing.T) {
	phone := newTestNodeWith(t, "phone", func(o *Options) { o.DialBackoffMax = time.Minute })
	hub := newTestNode(t, "hub")
	must(t, hub.AddPeer(config.Peer{ID: phone.ID().String(), Name: "phone"}))
	must(t, phone.SetNetwork(NetworkUnmetered, nil))
	must(t, phone.AddPeer(config.Peer{ID: hub.ID().String(), Name: "hub", Addresses: hub.ListenAddrs()}))
	kinds := []string{NetworkMetered, NetworkUnmetered}
	for i := range 6 {
		waitFor(t, "a connection", 10*time.Second, func() bool { return phone.Model().Connected(hub.ID()) })
		must(t, phone.SetNetwork(kinds[i%2], nil))
	}
	waitFor(t, "the last connection", 10*time.Second, func() bool { return phone.Model().Connected(hub.ID()) })
}

// keepReading makes the reader of a's session with b wait in the middle of a
// message, as it does on a large index, until release is called.
func keepReading(t *testing.T, a, b *tnode) (release func()) {
	t.Helper()
	a.groupMu.Lock()
	release = sync.OnceFunc(a.groupMu.Unlock)
	t.Cleanup(release)
	id, err := identity.Generate()
	must(t, err)
	st, err := pairing.Announce(b.id, pairing.AnnounceInfo{Keys: pairing.KeysOf(id), Name: "gamma", Trust: pb.TrustLevel_TRUSTED}, time.Now())
	must(t, err)
	must(t, b.session(a.ID()).Send(&pb.Message{Body: &pb.Message_ClusterConfig{ClusterConfig: &pb.ClusterConfig{Statements: []*pb.SignedStatement{st.Signed}}}}))
	time.Sleep(500 * time.Millisecond) // the time to receive it
	return release
}

// callingBeta returns two devices, connected, of which alpha alone calls the
// other.
func callingBeta(t *testing.T) (a, b *tnode) {
	t.Helper()
	a = newTestNodeWith(t, "alpha", func(o *Options) { o.DialBackoffMax = time.Minute })
	b = newTestNode(t, "beta")
	must(t, b.AddPeer(config.Peer{ID: a.ID().String(), Name: "alpha"}))
	must(t, a.AddPeer(config.Peer{ID: b.ID().String(), Name: "beta", Addresses: b.ListenAddrs()}))
	waitFor(t, "connection", 10*time.Second, func() bool { return a.Model().Connected(b.ID()) && b.Model().Connected(a.ID()) })
	return a, b
}

// TestRedialAfterAShortSession: the wait after a session that did not last
// starts at a second, however long the end of that session takes.
func TestRedialAfterAShortSession(t *testing.T) {
	a, b := callingBeta(t)
	release := keepReading(t, a, b)
	a.session(b.ID()).Close("test")
	time.Sleep(200 * time.Millisecond)
	release()
	waitFor(t, "another session", 15*time.Second, func() bool { return a.Model().Connected(b.ID()) && b.Model().Connected(a.ID()) })
}

// TestRedialWhileTheOldSessionEnds: a device whose session is over is called
// again without waiting for the last message to be dealt with.
func TestRedialWhileTheOldSessionEnds(t *testing.T) {
	a, b := callingBeta(t)
	keepReading(t, a, b)
	old := a.session(b.ID())
	a.closeSessions("test")
	waitFor(t, "another session", 15*time.Second, func() bool {
		s := a.session(b.ID())
		return s != nil && s != old && s.Err() == nil
	})
}
