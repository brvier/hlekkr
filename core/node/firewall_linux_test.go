package node

import (
	"context"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"hlekkr/core/config"
	"hlekkr/core/pairing"
	"hlekkr/core/protocol"
)

// TestFirewallTraversal runs two nodes behind a firewall that ignores every
// new incoming TCP connection, like ufw's default, and checks that they
// pair, synchronize, and reconnect at once after a cut (simultaneous open,
// docs/PROTOCOL.md).
func TestFirewallTraversal(t *testing.T) {
	if !inFirewallNamespace(t) {
		return
	}
	firewallLAN(t, "meta l4proto tcp ct state new drop")

	// The firewall works: an ordinary connection does not get through.
	ln, err := net.Listen("tcp", "10.77.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	if c, err := net.DialTimeout("tcp", ln.Addr().String(), 2*time.Second); err == nil {
		c.Close()
		t.Fatal("the firewall lets a connection in")
	}
	ln.Close()

	start := func(name string) *tnode { return startFirewallNode(t, name, false) }
	a, b := start("alpha"), start("beta")
	if err := a.AddFolder(config.Folder{ID: "f", Path: a.folder}); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(a.folder, "hello.txt"), []byte("through the firewall"), 0o644)

	// Pairing: b dials a, which cannot accept; a dials b back when b
	// announces which payload it uses.
	offer, err := a.CreatePairing(pairing.KindPair, pairing.Grant{Folders: []string{"f"}})
	if err != nil {
		t.Fatal(err)
	}
	began := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	if _, err := b.UsePairing(ctx, offer.Payload, pairing.Grant{}); err != nil {
		t.Fatalf("pairing: %v", err)
	}
	t.Logf("paired in %s", time.Since(began).Round(10*time.Millisecond))

	// Then an ordinary session, and the folder.
	waitFor(t, "folder offered to beta", 30*time.Second, func() bool { return offered(b, "f") })
	if err := b.AddFolder(config.Folder{ID: "f", Path: b.folder}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "file on beta", 30*time.Second, func() bool {
		return readFile(filepath.Join(b.folder, "hello.txt")) == "through the firewall"
	})
	t.Logf("synchronized %s after pairing", time.Since(began).Round(10*time.Millisecond))

	// A cut: both dial again from their ports at once, although the closed
	// connection's address pair is still in TIME_WAIT.
	fresh := func(n *tnode, peer *tnode, after time.Time) bool {
		e := n.sessionEntry(peer.ID())
		return e != nil && e.since.After(after) && n.Model().Connected(peer.ID())
	}
	for round := range 2 {
		began = time.Now()
		a.closeSessions("test cut")
		waitFor(t, "reconnected", 20*time.Second, func() bool { return fresh(a, b, began) && fresh(b, a, began) })
		t.Logf("cut %d: reconnected in %s", round+1, time.Since(began).Round(10*time.Millisecond))
	}
}

// TestFirewallPhone: a phone, which does not browse with Go's mDNS but
// announces itself (Options.Announce), pairs with a computer behind a
// firewall and synchronizes with it: the computer dials the phone
// (docs/PROTOCOL.md). The firewall guards the computer's port only, as a
// phone accepts incoming connections.
func TestFirewallPhone(t *testing.T) {
	if !inFirewallNamespace(t) {
		return
	}
	firewallLAN(t, "")
	pc, phone := startFirewallNode(t, "pc", false), startFirewallNode(t, "phone", true)
	_, pcPort, _ := net.SplitHostPort(pc.ListenAddrs()[0])
	nft(t, "add rule inet fw input tcp dport "+pcPort+" ct state new drop")
	if c, err := net.DialTimeout("tcp", pc.ListenAddrs()[0], 2*time.Second); err == nil {
		c.Close()
		t.Fatal("the firewall lets a connection in")
	}
	// The app reports the network and its addresses (NetworkMonitor).
	if err := phone.SetNetwork(NetworkUnmetered, []string{"10.77.0.1"}); err != nil {
		t.Fatal(err)
	}
	if err := pc.AddFolder(config.Folder{ID: "f", Path: pc.folder}); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(pc.folder, "hello.txt"), []byte("through the firewall"), 0o644)

	offer, err := pc.CreatePairing(pairing.KindPair, pairing.Grant{Folders: []string{"f"}})
	if err != nil {
		t.Fatal(err)
	}
	began := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	if _, err := phone.UsePairing(ctx, offer.Payload, pairing.Grant{}); err != nil {
		t.Fatalf("pairing: %v", err)
	}
	t.Logf("paired in %s", time.Since(began).Round(10*time.Millisecond))

	// The app finds the computer on the LAN (NsdManager): the phone, on a
	// network with a known device, announces itself and the computer
	// dials it.
	port, _ := strconv.Atoi(pcPort)
	if err := phone.DeviceFound(pc.ID().String(), "10.77.0.1", port); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "folder offered to the phone", 30*time.Second, func() bool { return offered(phone, "f") })
	if err := phone.AddFolder(config.Folder{ID: "f", Path: phone.folder}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "file on the phone", 30*time.Second, func() bool {
		return readFile(filepath.Join(phone.folder, "hello.txt")) == "through the firewall"
	})
	t.Logf("synchronized %s after pairing", time.Since(began).Round(10*time.Millisecond))

	// A cut, then a background synchronization (SyncOnce): the phone
	// announces itself again and the computer dials it.
	began = time.Now()
	pc.closeSessions("test cut")
	phone.Reconnect()
	waitFor(t, "reconnected", 20*time.Second, func() bool {
		e := phone.sessionEntry(pc.ID())
		return e != nil && e.since.After(began) && phone.Model().Connected(pc.ID())
	})
	t.Logf("reconnected in %s", time.Since(began).Round(10*time.Millisecond))
}

// inFirewallNamespace runs the test again in a network namespace of its
// own (unshare -rn), where it may set up interfaces and nftables, and
// tells whether this is that second run. Without unshare, ip or nft it is
// skipped, which nothing shows; with HLEKKR_TEST_FIREWALL set, as in the CI,
// it fails.
func inFirewallNamespace(t *testing.T) bool {
	if os.Getenv("HLEKKR_TEST_NETNS") != "" {
		return true
	}
	giveUp := t.Skipf
	if os.Getenv("HLEKKR_TEST_FIREWALL") != "" {
		giveUp = t.Fatalf
	}
	if testing.Short() {
		giveUp("short")
	}
	for _, tool := range []string{"unshare", "ip", "nft"} {
		if _, err := exec.LookPath(tool); err != nil {
			giveUp("%s not found", tool)
		}
	}
	if out, err := exec.Command("unshare", "-rn", "true").CombinedOutput(); err != nil {
		giveUp("no network namespace: %v %s", err, out)
	}
	cmd := exec.Command("unshare", "-rn", os.Args[0], "-test.run=^"+t.Name()+"$", "-test.v", "-test.count=1")
	cmd.Env = append(os.Environ(), "HLEKKR_TEST_NETNS=1")
	out, err := cmd.CombinedOutput()
	t.Logf("in the namespace:\n%s", out)
	if err != nil {
		t.Fatal(err)
	}
	return false
}

// firewallLAN sets up a LAN on a virtual cable with nothing at its other end:
// multicast sent there loops back to every node, which share the namespace
// (and its address) on ports of their own. The input chain holds rule, if
// any. A dummy interface would do as well, but not every kernel has them; the
// machines of the CI run containers, whose networks are such cables.
func firewallLAN(t *testing.T, rule string) {
	t.Helper()
	run := func(args ...string) {
		t.Helper()
		if out, err := exec.Command(args[0], args[1:]...).CombinedOutput(); err != nil {
			t.Fatalf("%v: %v %s", args, err, out)
		}
	}
	run("ip", "link", "set", "lo", "up")
	run("ip", "link", "add", "lan0", "type", "veth", "peer", "name", "wire")
	run("ip", "link", "set", "wire", "addrgenmode", "none", "multicast", "off", "up")
	run("ip", "addr", "add", "10.77.0.1/24", "dev", "lan0")
	run("ip", "link", "set", "lan0", "arp", "off", "multicast", "on", "up")
	nft(t, `table inet fw {
	chain input {
		type filter hook input priority 0; policy accept;
		`+rule+`
	}
}`)
}

// nft runs an nftables script.
func nft(t *testing.T, script string) {
	t.Helper()
	cmd := exec.Command("nft", "-f", "-")
	cmd.Stdin = strings.NewReader(script)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("nft %q: %v %s", script, err, out)
	}
}

// startFirewallNode starts a node listening on every interface: with Go's
// local discovery, or as a phone, which only announces itself.
func startFirewallNode(t *testing.T, name string, phone bool) *tnode {
	t.Helper()
	dir := t.TempDir()
	paths := config.Paths{ConfigFile: filepath.Join(dir, "config.toml"), StateDir: filepath.Join(dir, "state")}
	discovery := !phone
	cfg := &config.Config{Device: config.Device{Name: name, Listen: []string{"0.0.0.0:0"}, LocalDiscovery: &discovery}}
	if err := cfg.Save(paths.ConfigFile); err != nil {
		t.Fatal(err)
	}
	log := quietLog()
	if os.Getenv("HLEKKR_TEST_DEBUG") != "" {
		log = slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelDebug})).With("node", name)
	}
	n, err := New(Options{Paths: paths, Log: log, DialBackoffMax: 2 * time.Second, Announce: phone,
		DiscoveryInterval: 5 * time.Second, Session: protocol.SessionOptions{PingInterval: time.Second}})
	if err != nil {
		t.Fatal(err)
	}
	if err := n.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(n.Stop)
	return &tnode{Node: n, dir: dir, folder: filepath.Join(dir, "sync")}
}
