package node

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"hlekkr/core/config"
	"hlekkr/core/protocol"
	"hlekkr/core/transport"
)

func freePort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port
}

// newCustomNode is newTestNode with a configuration and options to adjust.
func newCustomNode(t *testing.T, name string, edit func(*config.Config), opt func(*Options)) *tnode {
	t.Helper()
	dir := t.TempDir()
	paths := config.Paths{ConfigFile: filepath.Join(dir, "config.toml"), StateDir: filepath.Join(dir, "state")}
	off := false
	cfg := &config.Config{Device: config.Device{Name: name, Listen: []string{"127.0.0.1:0"}, LocalDiscovery: &off}}
	if edit != nil {
		edit(cfg)
	}
	if err := cfg.Save(paths.ConfigFile); err != nil {
		t.Fatal(err)
	}
	o := Options{Paths: paths, Log: quietLog(), DialBackoffMax: 200 * time.Millisecond,
		Session: protocol.SessionOptions{PingInterval: time.Second}, HubCheckInterval: 200 * time.Millisecond}
	if opt != nil {
		opt(&o)
	}
	n, err := New(o)
	if err != nil {
		t.Fatal(err)
	}
	if err := n.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(n.Stop)
	return &tnode{Node: n, dir: dir, folder: filepath.Join(dir, "sync")}
}

func TestOrderAddresses(t *testing.T) {
	got := orderAddresses(
		[]string{"hub.example.org:22100", "192.168.1.5:22100", "[2001:db8::5]:22100", "[fe80::1%eth0]:22100", "127.0.0.1:1"},
		[]string{"192.168.1.9:22100", "192.168.1.5:22100"},
		[]string{"hub.example.org:22100", "203.0.113.7:22100"})
	want := []string{"192.168.1.5:22100", "[fe80::1%eth0]:22100", "127.0.0.1:1", "192.168.1.9:22100",
		"hub.example.org:22100", "[2001:db8::5]:22100", "203.0.113.7:22100"}
	if !slices.Equal(got, want) {
		t.Fatalf("got  %v\nwant %v", got, want)
	}
}

func TestRaceDial(t *testing.T) {
	live := func() (string, net.Listener) {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { ln.Close() })
		return ln.Addr().String(), ln
	}
	a, _ := live()
	b, _ := live()
	closed := "127.0.0.1:" + strconv.Itoa(freePort(t))
	ctx := context.Background()

	c, addr, err := raceDial(ctx, []string{a, b}, time.Second, time.Second, nil)
	if err != nil || addr != a {
		t.Fatalf("preferred address not chosen: %s %v", addr, err)
	}
	c.Close()
	// A refused address hands over at once, without waiting the stagger.
	start := time.Now()
	c, addr, err = raceDial(ctx, []string{closed, b}, 5*time.Second, time.Second, nil)
	if err != nil || addr != b || time.Since(start) > 2*time.Second {
		t.Fatalf("after a refusal: %s %v %s", addr, err, time.Since(start))
	}
	c.Close()
	// An address that does not answer (TEST-NET-1) does not delay the next
	// one by its timeout.
	start = time.Now()
	c, addr, err = raceDial(ctx, []string{"192.0.2.1:9", b}, 100*time.Millisecond, 10*time.Second, nil)
	if err != nil || addr != b || time.Since(start) > 2*time.Second {
		t.Fatalf("after a silent address: %s %v %s", addr, err, time.Since(start))
	}
	c.Close()
	if _, _, err := raceDial(ctx, []string{closed}, time.Second, time.Second, nil); err == nil || !strings.Contains(err.Error(), closed) {
		t.Fatalf("error does not name the address: %v", err)
	}
	if _, _, err := raceDial(ctx, nil, time.Second, time.Second, nil); err == nil {
		t.Fatal("no address accepted")
	}
}

// TestHubSelfTestAndAdvertisement: a hub finds itself at its public
// address, peers learn that address and the hub flag from the session; a
// hub whose public address leads elsewhere reports it.
func TestHubSelfTestAndAdvertisement(t *testing.T) {
	port := freePort(t)
	pub := "localhost:" + strconv.Itoa(port)
	h := newCustomNode(t, "hub", func(c *config.Config) {
		c.Device.Listen = []string{"127.0.0.1:" + strconv.Itoa(port)}
		c.Device.Hub = true
		c.Device.PublicAddress = pub
	}, nil)
	b := newTestNode(t, "b")
	waitFor(t, "self-test", 10*time.Second, func() bool {
		hs := h.Status().Hub
		return hs != nil && !hs.SelfTestOK.IsZero()
	})
	if st := h.Status(); st.Hub.SelfTestError != "" || hasProblem(h, "hub-unreachable") {
		t.Fatalf("self-test: %+v", st.Hub)
	}
	link(t, h, b)
	waitFor(t, "advertised address", 10*time.Second, func() bool {
		d, ok := b.Model().Device(h.ID())
		return ok && d.Hub && slices.Contains(b.peerAddresses(h.ID()), pub)
	})
	if got := b.peerAddresses(h.ID()); got[len(got)-1] != pub {
		t.Fatalf("public address not last: %v", got)
	}
	if p, ok := b.Config().Peer(h.ID()); !ok || !p.Hub {
		t.Fatalf("hub flag not kept in the configuration: %+v", p)
	}
	// Learned addresses survive a restart (state file).
	b.saveState()
	raw, _ := os.ReadFile(filepath.Join(b.dir, "state", "state.json"))
	if !strings.Contains(string(raw), pub) {
		t.Fatalf("state does not keep the address: %s", raw)
	}
	// An incoming session over loopback is not proof of external access.
	if !h.Status().Hub.LastExternal.IsZero() {
		t.Fatal("loopback counted as external")
	}

	// A hub whose public address reaches another device.
	x := newCustomNode(t, "x", func(c *config.Config) {
		c.Device.Hub = true
		c.Device.PublicAddress = b.ListenAddrs()[0]
	}, nil)
	waitFor(t, "hub-unreachable", 10*time.Second, func() bool { return hasProblem(x, "hub-unreachable") })
	if e := x.Status().Hub.SelfTestError; e == "" {
		t.Fatal("no self-test error")
	}
}

func TestDDNSCommand(t *testing.T) {
	dir := t.TempDir()
	mark := filepath.Join(dir, "ran")
	ok := newCustomNode(t, "ok", func(c *config.Config) {
		c.Device.DDNSCommand = "echo ran >> " + mark
		c.Device.DDNSInterval = config.Duration{Duration: 100 * time.Millisecond}
	}, nil)
	waitFor(t, "two runs", 10*time.Second, func() bool { return strings.Count(readFile(mark), "ran") >= 2 })
	if hs := ok.Status().Hub; hs == nil || hs.DDNSOK.IsZero() || hs.DDNSError != "" || hasProblem(ok, "ddns-failed") {
		t.Fatalf("ddns status: %+v", hs)
	}
	bad := newCustomNode(t, "bad", func(c *config.Config) {
		c.Device.DDNSCommand = "echo first; echo 'record not updated' >&2; exit 3"
		c.Device.DDNSInterval = config.Duration{Duration: 100 * time.Millisecond}
	}, nil)
	waitFor(t, "ddns-failed", 10*time.Second, func() bool { return hasProblem(bad, "ddns-failed") })
	for _, p := range bad.Status().Problems {
		if p.Kind == "ddns-failed" && !strings.Contains(p.Message, "record not updated") {
			t.Fatalf("message lacks the command output: %q", p.Message)
		}
	}
}

// TestLimiterClosesBeforeHandshake: beyond its credit, a source gets its
// connection closed without a byte.
func TestLimiterClosesBeforeHandshake(t *testing.T) {
	n := newCustomNode(t, "n", nil, func(o *Options) {
		o.Limiter = &transport.Limiter{Burst: 2, Every: time.Hour, PerSource: 4, Total: 16}
	})
	addr := n.ListenAddrs()[0]
	var conns []net.Conn
	for range 2 {
		c, err := net.Dial("tcp", addr)
		if err != nil {
			t.Fatal(err)
		}
		conns = append(conns, c)
	}
	c, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	c.SetReadDeadline(time.Now().Add(5 * time.Second))
	b, err := io.ReadAll(c)
	if len(b) != 0 || (err != nil && !errors.Is(err, io.EOF)) {
		t.Fatalf("refused connection got %d bytes, err %v", len(b), err)
	}
	c.Close()
	waitFor(t, "refusal counted", 5*time.Second, func() bool { return n.Status().RefusedConnections == 1 })
	for _, c := range conns {
		c.Close()
	}
}

// FuzzAdvertisedAddress: what a peer says of itself is kept only if it is
// a short, valid, non-local "host:port".
func FuzzAdvertisedAddress(f *testing.F) {
	for _, s := range []string{"hub.example.org:22100", "[2001:db8::1]:1", "192.168.1.2:22100", "x:0", ":22100", "a:b", "[::1]:99999"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, a string) {
		if !validAddress(a) {
			return
		}
		host, port, err := net.SplitHostPort(a)
		if err != nil || host == "" || len(a) > 255 {
			t.Fatalf("accepted %q", a)
		}
		if p, err := strconv.Atoi(port); err != nil || p <= 0 || p > 65535 {
			t.Fatalf("accepted port %q", port)
		}
		_ = isLocalAddress(a)
		_ = orderAddresses([]string{a}, []string{a}, []string{a})
	})
}
