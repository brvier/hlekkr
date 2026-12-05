package node

import (
	"context"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"path/filepath"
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
// docs/PROTOCOL.md). The test runs itself again in a network namespace of
// its own (unshare -rn), where it may set up interfaces and nftables;
// skipped without unshare, ip or nft.
func TestFirewallTraversal(t *testing.T) {
	if os.Getenv("HLEKKR_TEST_NETNS") == "" {
		if testing.Short() {
			t.Skip("short")
		}
		for _, tool := range []string{"unshare", "ip", "nft"} {
			if _, err := exec.LookPath(tool); err != nil {
				t.Skipf("%s not found", tool)
			}
		}
		if out, err := exec.Command("unshare", "-rn", "true").CombinedOutput(); err != nil {
			t.Skipf("no network namespace: %v %s", err, out)
		}
		cmd := exec.Command("unshare", "-rn", os.Args[0], "-test.run=^TestFirewallTraversal$", "-test.v", "-test.count=1")
		cmd.Env = append(os.Environ(), "HLEKKR_TEST_NETNS=1")
		out, err := cmd.CombinedOutput()
		t.Logf("in the namespace:\n%s", out)
		if err != nil {
			t.Fatal(err)
		}
		return
	}

	// A LAN on a dummy interface: multicast sent there loops back to both
	// nodes, which share the namespace (and its address) on two ports.
	run := func(stdin string, args ...string) {
		t.Helper()
		cmd := exec.Command(args[0], args[1:]...)
		cmd.Stdin = strings.NewReader(stdin)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v: %v %s", args, err, out)
		}
	}
	run("", "ip", "link", "set", "lo", "up")
	run("", "ip", "link", "add", "lan0", "type", "dummy")
	run("", "ip", "addr", "add", "10.77.0.1/24", "dev", "lan0")
	run("", "ip", "link", "set", "lan0", "multicast", "on", "up")
	run(`table inet fw {
	chain input {
		type filter hook input priority 0; policy accept;
		meta l4proto tcp ct state new drop
	}
}`, "nft", "-f", "-")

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

	start := func(name string) *tnode {
		dir := t.TempDir()
		paths := config.Paths{ConfigFile: filepath.Join(dir, "config.toml"), StateDir: filepath.Join(dir, "state")}
		on := true
		cfg := &config.Config{Device: config.Device{Name: name, Listen: []string{"0.0.0.0:0"}, LocalDiscovery: &on}}
		if err := cfg.Save(paths.ConfigFile); err != nil {
			t.Fatal(err)
		}
		log := quietLog()
		if os.Getenv("HLEKKR_TEST_DEBUG") != "" {
			log = slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelDebug})).With("node", name)
		}
		n, err := New(Options{Paths: paths, Log: log, DialBackoffMax: 2 * time.Second,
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
