package node

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"hlekkr/core/config"
	"hlekkr/core/identity"
	"hlekkr/core/protocol"
)

type tnode struct {
	*Node
	dir    string
	folder string
}

func quietLog() *slog.Logger {
	return slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelWarn}))
}

// newTestNode creates a node listening on loopback with one folder.
func newTestNode(t *testing.T, name string) *tnode {
	t.Helper()
	return newTestNodeWith(t, name, nil)
}

// newTestNodeWith is newTestNode with options changed by set.
func newTestNodeWith(t *testing.T, name string, set func(*Options)) *tnode {
	t.Helper()
	dir := t.TempDir()
	paths := config.Paths{ConfigFile: filepath.Join(dir, "config.toml"), StateDir: filepath.Join(dir, "state")}
	off := false
	cfg := &config.Config{Device: config.Device{Name: name, Listen: []string{"127.0.0.1:0"}, LocalDiscovery: &off}}
	if err := cfg.Save(paths.ConfigFile); err != nil {
		t.Fatal(err)
	}
	opts := Options{Paths: paths, Log: quietLog(), DialBackoffMax: 200 * time.Millisecond,
		Session: protocol.SessionOptions{PingInterval: time.Second}, LocalAddrs: loopback}
	if set != nil {
		set(&opts)
	}
	n, err := New(opts)
	if err != nil {
		t.Fatal(err)
	}
	if err := n.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(n.Stop)
	return &tnode{Node: n, dir: dir, folder: filepath.Join(dir, "sync")}
}

// loopback is the only network of a test node: the containers that come and go
// on the machine meanwhile are none of its business.
func loopback() ([]net.Addr, error) {
	return []net.Addr{&net.IPNet{IP: net.IPv4(127, 0, 0, 1), Mask: net.CIDRMask(8, 32)}}, nil
}

// link makes a and b know each other and share folder "f".
func link(t *testing.T, a, b *tnode) {
	t.Helper()
	for _, p := range [][2]*tnode{{a, b}, {b, a}} {
		if err := p[0].AddPeer(config.Peer{ID: p[1].ID().String(), Name: p[1].Name(), Addresses: p[1].ListenAddrs()}); err != nil {
			t.Fatal(err)
		}
	}
	for _, p := range [][2]*tnode{{a, b}, {b, a}} {
		if err := p[0].AddFolder(config.Folder{ID: "f", Path: p[0].folder, Devices: []string{p[1].ID().String()}}); err != nil {
			t.Fatal(err)
		}
	}
}

func waitFor(t *testing.T, what string, timeout time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("timeout waiting for %s", what)
}

func readFile(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return "<" + err.Error() + ">"
	}
	return string(b)
}

func TestTwoNodesSyncBothWays(t *testing.T) {
	a, b := newTestNode(t, "alpha"), newTestNode(t, "beta")
	link(t, a, b)
	waitFor(t, "connection", 10*time.Second, func() bool { return a.Model().Connected(b.ID()) && b.Model().Connected(a.ID()) })

	os.MkdirAll(filepath.Join(a.folder, "sub/dir"), 0o755)
	os.WriteFile(filepath.Join(a.folder, "sub/dir/hello.txt"), []byte("from alpha"), 0o644)
	big := bytes.Repeat([]byte("0123456789abcdef"), 300_000) // 4.8 MB, several blocks
	os.WriteFile(filepath.Join(a.folder, "big.bin"), big, 0o600)
	waitFor(t, "alpha's files on beta", 20*time.Second, func() bool {
		return readFile(filepath.Join(b.folder, "sub/dir/hello.txt")) == "from alpha" &&
			readFile(filepath.Join(b.folder, "big.bin")) == string(big)
	})
	if st, _ := os.Stat(filepath.Join(b.folder, "big.bin")); st.Mode().Perm() != 0o600 {
		t.Fatalf("mode %o", st.Mode().Perm())
	}

	os.WriteFile(filepath.Join(b.folder, "sub/dir/hello.txt"), []byte("edited on beta"), 0o644)
	os.Rename(filepath.Join(b.folder, "big.bin"), filepath.Join(b.folder, "sub/big-renamed.bin"))
	defer func() {
		if t.Failed() {
			dump(t, a, b)
		}
	}()
	waitFor(t, "beta's changes on alpha", 20*time.Second, func() bool {
		_, err := os.Stat(filepath.Join(a.folder, "big.bin"))
		return readFile(filepath.Join(a.folder, "sub/dir/hello.txt")) == "edited on beta" &&
			readFile(filepath.Join(a.folder, "sub/big-renamed.bin")) == string(big) && os.IsNotExist(err)
	})

	os.RemoveAll(filepath.Join(a.folder, "sub/dir"))
	waitFor(t, "deletion on beta", 20*time.Second, func() bool {
		_, err := os.Stat(filepath.Join(b.folder, "sub/dir"))
		return os.IsNotExist(err)
	})
	// The deleted file is in beta's trash, not gone.
	found := false
	filepath.WalkDir(filepath.Join(b.folder, ".hlekkr/trash"), func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() && readFile(p) == "edited on beta" {
			found = true
		}
		return nil
	})
	if !found {
		t.Fatal("deleted file not found in beta's trash")
	}
	waitFor(t, "status ok", 10*time.Second, func() bool {
		return a.Status().State == StateOK && b.Status().State == StateOK
	})
}

func TestConcurrentEditKeepsBothVersions(t *testing.T) {
	a, b := newTestNode(t, "alpha"), newTestNode(t, "beta")
	defer func() {
		if t.Failed() {
			dump(t, a, b)
			for _, n := range []*tnode{a, b} {
				t.Logf("%s: refused %d, devices %+v", n.Name(), n.Status().RefusedConnections, n.Devices())
			}
		}
	}()
	link(t, a, b)
	waitFor(t, "connection", 10*time.Second, func() bool { return a.Model().Connected(b.ID()) })
	os.WriteFile(filepath.Join(a.folder, "doc.txt"), []byte("base"), 0o644)
	waitFor(t, "base on beta", 20*time.Second, func() bool { return readFile(filepath.Join(b.folder, "doc.txt")) == "base" })

	// Cut the link, edit on both sides, reconnect.
	b.Stop()
	waitFor(t, "disconnection", 10*time.Second, func() bool { return !a.Model().Connected(b.ID()) })
	os.WriteFile(filepath.Join(a.folder, "doc.txt"), []byte("alpha edit"), 0o644)
	time.Sleep(1100 * time.Millisecond) // distinct modification times
	os.WriteFile(filepath.Join(b.folder, "doc.txt"), []byte("beta edit"), 0o644)
	a.Rescan("f")
	time.Sleep(time.Second)
	if err := b.Start(context.Background()); err != nil {
		t.Fatal(err)
	}

	contents := func(n *tnode) []string {
		var out []string
		entries, _ := os.ReadDir(n.folder)
		for _, e := range entries {
			if strings.HasPrefix(e.Name(), "doc") {
				out = append(out, e.Name()+"="+readFile(filepath.Join(n.folder, e.Name())))
			}
		}
		return out
	}
	waitFor(t, "both versions on both sides", 30*time.Second, func() bool {
		ca, cb := contents(a), contents(b)
		return len(ca) == 2 && fmt.Sprint(ca) == fmt.Sprint(cb)
	})
	got := fmt.Sprint(contents(a))
	if !strings.Contains(got, "doc.txt=beta edit") || !strings.Contains(got, "alpha edit") {
		t.Fatalf("unexpected result %s", got)
	}
	waitFor(t, "conflict reported", 10*time.Second, func() bool {
		for _, p := range a.Status().Problems {
			if p.Kind == "conflict" {
				return true
			}
		}
		return false
	})
	// The details shown before choosing (GET /folders/{id}/conflicts).
	list, err := a.Conflicts("f")
	if err != nil || len(list) != 1 {
		t.Fatalf("conflicts: %+v, %v", list, err)
	}
	c := list[0]
	if c.Original != "doc.txt" || !c.OriginalExists || c.Size != int64(len("alpha edit")) ||
		c.OriginalSize != int64(len("beta edit")) || c.By != "alpha" || c.OriginalBy != "beta" {
		t.Fatalf("conflict details: %+v", c)
	}
}

func TestUnknownDeviceIsRejectedAndReported(t *testing.T) {
	a, b := newTestNode(t, "alpha"), newTestNode(t, "beta")
	// b knows a, a does not know b.
	if err := b.AddPeer(config.Peer{ID: a.ID().String(), Addresses: a.ListenAddrs()}); err != nil {
		t.Fatal(err)
	}
	_, ch, cancel := a.Events().Subscribe(0)
	defer cancel()
	deadline := time.After(10 * time.Second)
	for {
		select {
		case e := <-ch:
			if e.Type == "device-rejected" {
				if id, _ := identity.ParseDeviceID(e.Device); id != b.ID() {
					t.Fatalf("rejected %s", e.Device)
				}
				if b.Model().Connected(a.ID()) {
					t.Fatal("b believes it is connected")
				}
				return
			}
		case <-deadline:
			t.Fatal("no rejection event")
		}
	}
}

func dump(t *testing.T, nodes ...*tnode) {
	for _, n := range nodes {
		filepath.WalkDir(n.folder, func(p string, d os.DirEntry, err error) error {
			if err == nil {
				rel, _ := filepath.Rel(n.folder, p)
				info, _ := d.Info()
				t.Logf("%s: %s %v %d", n.Name(), rel, info.Mode(), info.Size())
			}
			return nil
		})
		fs, _ := n.Folder("f")
		t.Logf("%s folder: %+v", n.Name(), fs)
		for _, e := range n.Events().Recent(30, nil) {
			t.Logf("%s event: %s %s %s %s", n.Name(), e.Type, e.Folder, e.Name, e.Message)
		}
	}
}
