package node

import (
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"hlekkr/core/config"
)

// unreachableHub is a hub that cannot connect to its own public address, as
// behind a router that does not send a connection back inside, and a phone
// connected to it, which it takes as coming from remote. Its clock is ahead
// by what ahead holds.
func unreachableHub(t *testing.T, remote string, ahead *atomic.Int64) (hub, phone *tnode) {
	t.Helper()
	hub = newCustomNode(t, "hub", func(c *config.Config) {
		c.Device.Hub = true
		c.Device.PublicAddress = "127.0.0.1:1"
	}, func(o *Options) {
		o.Now = func() time.Time { return time.Now().Add(time.Duration(ahead.Load())) }
	})
	must(t, hub.SetNetwork(NetworkUnmetered, []string{"192.168.1.5", "2001:db8:1::5"}))
	phone = newTestNode(t, "phone")
	must(t, hub.AddPeer(config.Peer{ID: phone.ID().String(), Name: "phone"}))
	must(t, phone.AddPeer(config.Peer{ID: hub.ID().String(), Name: "hub", Addresses: hub.ListenAddrs()}))
	waitFor(t, "connection", 10*time.Second, func() bool { return hub.Model().Connected(phone.ID()) })
	hub.noteIncoming(hub.session(phone.ID()), &net.TCPAddr{IP: net.ParseIP(remote), Port: 40000})
	waitFor(t, "failed self-tests", 10*time.Second, func() bool {
		hub.mu.Lock()
		defer hub.mu.Unlock()
		return hub.hub.selfTestFails >= selfTestFailures
	})
	return hub, phone
}

// TestHubReachedFromOutside: a device connected from outside proves that the
// hub is reachable for as long as it stays, days perhaps, then for an hour.
func TestHubReachedFromOutside(t *testing.T) {
	var ahead atomic.Int64
	hub, phone := unreachableHub(t, "2001:db8:2::9", &ahead)
	ahead.Store(int64(3 * time.Hour))
	if hasProblem(hub, "hub-unreachable") {
		t.Fatal("said unreachable while a device is connected from outside")
	}
	if d := hub.now().Sub(hub.Status().Hub.LastExternal); d > time.Minute {
		t.Fatalf("last connected from outside %s ago", d)
	}

	phone.Stop()
	waitFor(t, "the end of the session", 10*time.Second, func() bool { return hub.session(phone.ID()) == nil })
	ahead.Store(int64(3*time.Hour + 50*time.Minute))
	if hasProblem(hub, "hub-unreachable") {
		t.Fatal("said unreachable 50 minutes after the end of the session")
	}
	ahead.Store(int64(4*time.Hour + 10*time.Minute))
	if !hasProblem(hub, "hub-unreachable") {
		t.Fatal("not said unreachable more than an hour after the last session from outside")
	}
}

// TestHubReachedFromItsOwnNetwork: a device of the same IPv6 network goes by
// a public address too, and proves nothing.
func TestHubReachedFromItsOwnNetwork(t *testing.T) {
	var ahead atomic.Int64
	hub, _ := unreachableHub(t, "2001:db8:1::9", &ahead)
	if at := hub.Status().Hub.LastExternal; !at.IsZero() {
		t.Fatal("counted as a connection from outside")
	}
	if !hasProblem(hub, "hub-unreachable") {
		t.Fatal("the hub is not said unreachable")
	}
}

func TestFromOutside(t *testing.T) {
	n := newTestNode(t, "hub")
	must(t, n.SetNetwork(NetworkUnmetered, []string{"192.168.1.5", "2001:db8:1::5"}))
	for addr, want := range map[string]bool{
		"127.0.0.1:1":            false,
		"192.168.7.9:1":          false,
		"[fe80::1%eth0]:1":       false,
		"[fd00::1]:1":            false,
		"[2001:db8:1::9]:1":      false,
		"[2001:db8:1:0:ff::9]:1": false,
		"[2001:db8:1:1::9]:1":    true,
		"[2001:db8:2::9]:1":      true,
		"203.0.113.9:1":          true,
		"[::ffff:203.0.113.9]:1": true,
		"[::ffff:192.168.7.9]:1": false,
		"not an address":         false,
	} {
		if got := n.fromOutside(addr); got != want {
			t.Errorf("fromOutside(%q) = %v, want %v", addr, got, want)
		}
	}
}

// TestDDNSCommandThatHangs: the program that hangs is a child of the shell,
// and holds its output. The command ends all the same, in time, with all it
// started, and so does the daemon.
func TestDDNSCommandThatHangs(t *testing.T) {
	defer func(d time.Duration) { ddnsTimeout = d }(ddnsTimeout)
	for _, limit := range []time.Duration{time.Second, time.Hour} {
		ddnsTimeout = limit
		beats := filepath.Join(t.TempDir(), "beats")
		n := newCustomNode(t, "hub", func(c *config.Config) {
			c.Device.DDNSCommand = "for i in $(seq 600); do echo beat; echo >> '" + beats + "'; sleep 0.1; done | cat"
			c.Device.DDNSInterval = config.Duration{Duration: time.Hour}
		}, nil)
		beating := func() int64 {
			fi, err := os.Stat(beats)
			if err != nil {
				return 0
			}
			return fi.Size()
		}
		waitFor(t, "the command", 10*time.Second, func() bool { return beating() > 0 })
		if limit == time.Second {
			waitFor(t, "the failure", 20*time.Second, func() bool {
				return strings.Contains(n.Status().Hub.DDNSError, "no answer after 1s")
			})
		} else {
			start := time.Now()
			n.Stop()
			if d := time.Since(start); d > 10*time.Second {
				t.Fatalf("the daemon took %s to stop", d.Round(time.Second))
			}
		}
		before := beating()
		time.Sleep(time.Second)
		if beating() != before {
			t.Fatalf("limit %s: what the command started still runs", limit)
		}
	}
}

// TestDDNSCommandLeavesAProgram: a command that succeeds may leave a program
// running behind it, which keeps its output open.
func TestDDNSCommandLeavesAProgram(t *testing.T) {
	n := newCustomNode(t, "hub", func(c *config.Config) {
		c.Device.DDNSCommand = "sleep 20 & echo updated"
	}, nil)
	waitFor(t, "the update", 15*time.Second, func() bool { return !n.Status().Hub.DDNSOK.IsZero() })
	if msg := n.Status().Hub.DDNSError; msg != "" {
		t.Fatal(msg)
	}
}
