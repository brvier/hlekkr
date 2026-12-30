package node

import (
	"net"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"hlekkr/core/config"
	"hlekkr/core/protocol"
)

// silentRelay forwards TCP connections to a target. forget makes those open
// go silent: nothing passes any more and neither end is told, as when a
// device loses its power or a router forgets the connection. trickle lets
// what comes from the target through one byte at a time.
type silentRelay struct {
	ln      net.Listener
	current atomic.Pointer[relayMode]
}

type relayMode struct{ silent, trickle atomic.Bool }

func startSilentRelay(t *testing.T, target string) *silentRelay {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	r := &silentRelay{ln: ln}
	r.current.Store(&relayMode{})
	copyTo := func(dst, src net.Conn, mode *relayMode, fromTarget bool) {
		defer dst.Close()
		buf := make([]byte, 32<<10)
		for {
			n, err := src.Read(buf)
			for b := buf[:n]; len(b) > 0 && !mode.silent.Load(); {
				k := len(b)
				if fromTarget && mode.trickle.Load() {
					k = 1
					time.Sleep(100 * time.Millisecond)
				}
				dst.Write(b[:k])
				b = b[k:]
			}
			if err != nil {
				return
			}
		}
	}
	go func() {
		for {
			in, err := ln.Accept()
			if err != nil {
				return
			}
			t.Cleanup(func() { in.Close() })
			out, err := net.Dial("tcp", target)
			if err != nil {
				in.Close()
				continue
			}
			mode := r.current.Load()
			go copyTo(out, in, mode, false)
			go copyTo(in, out, mode, true)
		}
	}()
	t.Cleanup(func() { ln.Close() })
	return r
}

func (r *silentRelay) forget()  { r.current.Swap(&relayMode{}).silent.Store(true) }
func (r *silentRelay) trickle() { r.current.Load().trickle.Store(true) }

// behindRelay links a phone to a hub it alone can dial, through a relay.
func behindRelay(t *testing.T) (phone, hub *tnode, r *silentRelay) {
	t.Helper()
	old := probeTimeout
	probeTimeout = 3 * time.Second
	t.Cleanup(func() { probeTimeout = old })
	// The pings of this test come long after its end.
	quiet := func(o *Options) { o.Session = protocol.SessionOptions{PingInterval: time.Hour} }
	phone, hub = newTestNodeWith(t, "phone", quiet), newTestNodeWith(t, "hub", quiet)
	r = startSilentRelay(t, hub.ListenAddrs()[0])
	must(t, phone.AddPeer(config.Peer{ID: hub.ID().String(), Name: "hub", Addresses: []string{r.ln.Addr().String()}}))
	must(t, hub.AddPeer(config.Peer{ID: phone.ID().String(), Name: "phone"}))
	must(t, phone.AddFolder(config.Folder{ID: "f", Path: phone.folder, Devices: []string{hub.ID().String()}}))
	must(t, hub.AddFolder(config.Folder{ID: "f", Path: hub.folder, Devices: []string{phone.ID().String()}}))
	waitFor(t, "connection", 20*time.Second, func() bool {
		return phone.Model().Connected(hub.ID()) && hub.Model().Connected(phone.ID())
	})
	return phone, hub, r
}

// TestReconnectEndsSilentSession: a phone that wakes up with a session the
// other side no longer has does not trust it: it calls again, and gets what
// waited there.
func TestReconnectEndsSilentSession(t *testing.T) {
	phone, hub, r := behindRelay(t)
	r.forget()
	os.WriteFile(filepath.Join(hub.folder, "urgent.txt"), []byte("written meanwhile"), 0o644)
	must(t, hub.Rescan("f"))
	phone.Reconnect()
	waitFor(t, "the file on the phone", 30*time.Second, func() bool {
		return readFile(filepath.Join(phone.folder, "urgent.txt")) == "written meanwhile"
	})
}

// TestReconnectKeepsLiveSession: a peer that answers keeps its session, and
// so does one whose answer is slow to come behind what it was sending.
func TestReconnectKeepsLiveSession(t *testing.T) {
	phone, hub, r := behindRelay(t)
	before := phone.sessionEntry(hub.ID())
	start := time.Now()
	phone.Reconnect()
	if d := time.Since(start); d > 2*time.Second {
		t.Errorf("a live session took %s to answer", d)
	}
	r.trickle()
	phone.Reconnect()
	if e := phone.sessionEntry(hub.ID()); e != before || e.s.Err() != nil {
		t.Fatalf("the session was replaced: %v", before.s.Err())
	}
}
