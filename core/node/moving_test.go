package node

import (
	"net"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"hlekkr/core/config"
	"hlekkr/core/protocol"
)

// addresses are those of a computer, as its system lists them.
type addresses struct {
	mu    sync.Mutex
	list  []net.Addr
	asked int
}

func (a *addresses) set(t *testing.T, cidrs ...string) {
	t.Helper()
	var list []net.Addr
	for _, c := range cidrs {
		ip, network, err := net.ParseCIDR(c)
		must(t, err)
		list = append(list, &net.IPNet{IP: ip, Mask: network.Mask})
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.list = list
}

func (a *addresses) get() ([]net.Addr, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.asked++
	return a.list, nil
}

func (a *addresses) looks() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.asked
}

// change sets them and waits until the device has dealt with it: it looks
// again after that.
func (a *addresses) change(t *testing.T, cidrs ...string) {
	t.Helper()
	a.set(t, cidrs...)
	before := a.looks()
	waitFor(t, "the device to look at its addresses", 30*time.Second, func() bool { return a.looks() >= before+2 })
}

// At home, the addresses of the laptop of these tests, whose connections go
// through the first one.
var atHome = []string{"127.0.0.1/8", "192.168.1.20/24", "2001:db8:1::20/64", "fe80::1/64"}

// laptopBehind makes a computer that reaches a hub through link, or else
// directly, and shares folder "f" with it. Nothing but its addresses, and its
// clock, which sleep moves on, tells it that a session is dead.
func laptopBehind(t *testing.T, hub *tnode, link *fadingLink) (laptop *tnode, at *addresses, sleep func(time.Duration)) {
	t.Helper()
	at = &addresses{}
	at.set(t, atHome...)
	var slept atomic.Int64
	laptop = newTestNodeWith(t, "laptop", func(o *Options) {
		o.LocalAddrs, o.NetworkCheck = at.get, 20*time.Millisecond
		o.Now = func() time.Time { return time.Now().Add(time.Duration(slept.Load())) }
		o.Session = protocol.SessionOptions{PingInterval: time.Hour}
	})
	goThrough(t, laptop, hub, link)
	return laptop, at, func(d time.Duration) { slept.Add(int64(d)) }
}

// quietHub keeps its sessions, whatever becomes of the other device.
func quietHub(t *testing.T) *tnode {
	t.Helper()
	return newTestNodeWith(t, "hub", func(o *Options) { o.Session = protocol.SessionOptions{PingInterval: time.Hour} })
}

func shortProbe(t *testing.T, d time.Duration) {
	old := probeTimeout
	probeTimeout = d
	t.Cleanup(func() { probeTimeout = old })
}

// leaves writes a file on the laptop and waits for it on the hub.
func leaves(t *testing.T, laptop, hub *tnode, name string) {
	t.Helper()
	must(t, os.WriteFile(filepath.Join(laptop.folder, name), []byte(name), 0o644))
	waitFor(t, name+" on the hub", 30*time.Second, func() bool { return readFile(filepath.Join(hub.folder, name)) == name })
}

// TestComputerOnAnotherNetwork: a laptop goes from one network to another one,
// and nobody tells the daemon. Its connections are dead: it calls again.
func TestComputerOnAnotherNetwork(t *testing.T) {
	hub := quietHub(t)
	home := startFadingLink(t, hub.ListenAddrs()[0], 64<<20)
	laptop, at, _ := laptopBehind(t, hub, home)
	home.fade()
	at.set(t, "10.0.0.33/24", "fe80::1/64")
	leaves(t, laptop, hub, "written at the office")
}

// TestVirtualInterfaceCutsNothing: the network of a container, or a VPN, comes
// and goes beside those the connections go through. They stay, also the one with
// a device that is asleep, which answers nothing.
func TestVirtualInterfaceCutsNothing(t *testing.T) {
	hub := quietHub(t)
	home := startFadingLink(t, hub.ListenAddrs()[0], 64<<20)
	laptop, at, _ := laptopBehind(t, hub, home)
	shortProbe(t, 500*time.Millisecond)
	before := laptop.session(hub.ID())
	home.fade()
	for range 3 {
		at.change(t, append([]string{"172.18.0.1/16", "fe80::42/64"}, atHome...)...)
		at.change(t, atHome...)
	}
	// Nor does an address that is new on the same network.
	at.change(t, append([]string{"2001:db8:1::beef/64"}, atHome...)...)
	time.Sleep(2 * probeTimeout)
	if laptop.session(hub.ID()) != before || before.Err() != nil {
		t.Errorf("a connection that nothing happened to was closed: %v", before.Err())
	}
}

// TestComputerWakesUp: a laptop slept for a night, on the same network. What
// the others closed meanwhile is dead, and it was not told. It asks them all, and
// calls again those that do not answer.
func TestComputerWakesUp(t *testing.T) {
	hub, nas := quietHub(t), newTestNode(t, "nas")
	home := startFadingLink(t, hub.ListenAddrs()[0], 64<<20)
	laptop, _, sleep := laptopBehind(t, hub, home)
	shortProbe(t, 3*time.Second)
	must(t, nas.AddPeer(config.Peer{ID: laptop.ID().String(), Name: "laptop"}))
	must(t, laptop.AddPeer(config.Peer{ID: nas.ID().String(), Name: "nas", Addresses: nas.ListenAddrs()}))
	waitFor(t, "the NAS", 30*time.Second, func() bool { return laptop.Model().Connected(nas.ID()) })
	alive := laptop.session(nas.ID())
	home.fade()
	sleep(8 * time.Hour)
	leaves(t, laptop, hub, "written in the morning")
	if laptop.session(nas.ID()) != alive || alive.Err() != nil {
		t.Errorf("the connection of a device that answers was closed: %v", alive.Err())
	}
}

// TestNetworkReportedByTheHost: a phone says itself what network it is on
// (SetNetwork), and that alone counts.
func TestNetworkReportedByTheHost(t *testing.T) {
	hub := quietHub(t)
	home := startFadingLink(t, hub.ListenAddrs()[0], 64<<20)
	phone, at, sleep := laptopBehind(t, hub, home)
	shortProbe(t, 200*time.Millisecond)
	must(t, phone.SetNetwork(NetworkUnmetered, []string{"192.168.1.20"}))
	before := phone.session(hub.ID())
	home.fade()
	at.set(t, "10.0.0.33/24")
	sleep(time.Hour)
	time.Sleep(time.Second)
	if phone.session(hub.ID()) != before || before.Err() != nil {
		t.Errorf("a session was closed: %v", before.Err())
	}
}

// TestFateOfASession: what a change of the addresses of this device means for a
// session that goes through one of them.
func TestFateOfASession(t *testing.T) {
	const none, dead, unsure = "nothing", "dead", "to ask"
	home := []string{"192.168.1.20", "2001:db8:1::20", "2001:db8:1::beef", "fe80::1", "127.0.0.1"}
	for _, tc := range []struct {
		what, through string
		now           []string
		want          string
	}{
		{"nothing changed", "192.168.1.20", home, none},
		{"another network", "192.168.1.20", []string{"10.0.0.33", "fe80::1", "127.0.0.1"}, dead},
		{"no network for now", "192.168.1.20", []string{"127.0.0.1"}, dead},
		{"cable out, Wi-Fi there already", "192.168.1.20", home[1:], dead},
		{"cable out, through the Wi-Fi", "2001:db8:1::20", home[1:], none},
		{"end of a temporary address", "2001:db8:1::beef", []string{"192.168.1.20", "2001:db8:1::20", "fe80::1", "127.0.0.1"}, dead},
		{"end of another one", "2001:db8:1::20", []string{"192.168.1.20", "2001:db8:1::20", "fe80::1", "127.0.0.1"}, none},
		{"a container more", "fe80::1", append([]string{"172.18.0.1", "fe80::42"}, home...), none},
		// It is the same on every network.
		{"another network, through the address of the link", "fe80::1", []string{"10.0.0.33", "fe80::1", "127.0.0.1"}, unsure},
		{"in the same device", "127.0.0.1", []string{"10.0.0.33", "127.0.0.1"}, none},
		// Some addresses work without being listed (a route to this device).
		{"an address that was never listed", "10.9.9.9", []string{"10.0.0.33"}, none},
	} {
		ips := func(list []string) (out []net.IP) {
			for _, s := range list {
				out = append(out, net.ParseIP(s))
			}
			return out
		}
		got := none
		switch gone, ask := fate(net.ParseIP(tc.through), ips(home), ips(tc.now)); {
		case gone:
			got = dead
		case ask:
			got = unsure
		}
		if got != tc.want {
			t.Errorf("%s: %s, want %s", tc.what, got, tc.want)
		}
	}
}
