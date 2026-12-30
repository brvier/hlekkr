package node

import (
	"bufio"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"hlekkr/core/config"
	"hlekkr/core/model"
)

// gate forwards the connections to a target once it is open; until then, a
// device that connects waits for an answer.
type gate struct {
	ln      net.Listener
	reached chan struct{} // closed once a device has begun to talk
	opened  chan struct{}
}

func startGate(t *testing.T, target string) *gate {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	g := &gate{ln: ln, reached: make(chan struct{}), opened: make(chan struct{})}
	var once sync.Once
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				from := bufio.NewReader(c)
				if _, err := from.Peek(1); err != nil {
					return
				}
				once.Do(func() { close(g.reached) })
				<-g.opened
				u, err := net.Dial("tcp", target)
				if err != nil {
					return
				}
				defer u.Close()
				go io.Copy(u, from)
				io.Copy(c, u)
			}()
		}
	}()
	t.Cleanup(func() { ln.Close() })
	return g
}

// afterLostState restores the folder "docs" on a device, then has the node
// lose its state: the device is still known, but gets nothing until its sheet
// is used again. It reaches the node through the gate, which is closed.
func afterLostState(t *testing.T) (d, node *tnode, text string, g *gate, shares func() bool) {
	t.Helper()
	a, node := newBackup(t, config.Folder{ID: "docs", Label: "Documents"})
	text = printSheet(t, a, node)
	d = newTestNode(t, "new")
	res, err := d.Restore(text, filepath.Join(d.dir, "restore"))
	if err != nil {
		t.Fatal(err)
	}
	restoredFile(t, res, "docs")
	node.Stop()
	must(t, os.Remove(node.statePath()))
	node = nextRun(t, node)
	shares = func() bool {
		fc, ok := node.Config().Folder("docs")
		return ok && slices.Contains(fc.Devices, d.ID().String())
	}
	if shares() {
		t.Fatal("setup: the node still shares the vault")
	}
	findAgain(t, a, node)
	waitFor(t, "record on the node", 30*time.Second, func() bool { return len(node.recoveryRecords()) == 1 })
	g = startGate(t, node.ListenAddrs()[0])
	must(t, d.AddPeer(config.Peer{ID: node.ID().String(), Addresses: []string{g.ln.Addr().String()}, Trust: model.Untrusted.String()}))
	<-g.reached
	return d, node, text, g, shares
}

// TestSheetUsedWhileConnecting: the device was connecting to the node already
// when its sheet was used, so without the proof.
func TestSheetUsedWhileConnecting(t *testing.T) {
	d, _, text, g, shares := afterLostState(t)
	if _, err := d.Restore(text, filepath.Join(d.dir, "restore")); err != nil {
		t.Fatal(err)
	}
	close(g.opened)
	waitFor(t, "the vault shared again", 20*time.Second, shares)
	waitFor(t, "the restoration settled", 20*time.Second, func() bool { return !hasProblem(d, "restore-pending") })
}

// TestSheetWhenTheNodeConnects: a node that connects to the device sees no
// proof, which only the side that connects gives.
func TestSheetWhenTheNodeConnects(t *testing.T) {
	d, node, text, g, shares := afterLostState(t)
	if _, err := d.Restore(text, filepath.Join(d.dir, "restore")); err != nil {
		t.Fatal(err)
	}
	before := connectedEvents(d)
	must(t, node.AddPeer(config.Peer{ID: d.ID().String(), Addresses: d.ListenAddrs(), Trust: model.Trusted.String()}))
	waitFor(t, "a connection of the node", 20*time.Second, func() bool { return connectedEvents(d) > before })
	close(g.opened)
	waitFor(t, "the vault shared again", 20*time.Second, shares)
}

// TestSheetShownAgain: the node had not received the record of the sheet when
// it saw the proof. It is shown again later, without a new connection.
func TestSheetShownAgain(t *testing.T) {
	a, node := newBackup(t, config.Folder{ID: "docs", Label: "Documents"})
	text := printSheet(t, a, node)
	d := newTestNode(t, "new")
	res, err := d.Restore(text, filepath.Join(d.dir, "restore"))
	if err != nil {
		t.Fatal(err)
	}
	restoredFile(t, res, "docs")
	a.Stop()
	node.Stop()
	must(t, os.Remove(node.statePath()))
	node = nextRun(t, node)
	findAgain(t, d, node)
	if _, err := d.Restore(text, filepath.Join(d.dir, "restore")); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the device connected with a proof", 20*time.Second, func() bool {
		e := d.sessionEntry(node.ID())
		return e != nil && !e.ended() && e.conn.Proved()
	})
	findAgain(t, nextRun(t, a), node)
	waitFor(t, "record on the node", 30*time.Second, func() bool { return len(node.recoveryRecords()) == 1 })
	d.presentSheets(time.Hour)
	if e := d.sessionEntry(node.ID()); e == nil || e.ended() {
		t.Fatal("the session was cut before its time")
	}
	d.presentSheets(0)
	waitFor(t, "the vault shared again", 20*time.Second, func() bool {
		fc, ok := node.Config().Folder("docs")
		return ok && slices.Contains(fc.Devices, d.ID().String())
	})
}
