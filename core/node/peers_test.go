package node

import (
	"context"
	"net"
	"slices"
	"testing"
	"time"

	"hlekkr/core/identity"
	"hlekkr/core/pairing"
	"hlekkr/core/transport"
)

// usePair makes a "pair" code on the creator and uses it on the other device.
func usePair(t *testing.T, creator, user *tnode, g pairing.Grant) (PairResult, error) {
	t.Helper()
	offer, err := creator.CreatePairing(pairing.KindPair, g)
	if err != nil {
		t.Fatal(err)
	}
	return user.UsePairing(context.Background(), offer.Payload, pairing.Grant{})
}

// useJoin makes a "join" code on the newcomer and has the member adopt it.
func useJoin(t *testing.T, newcomer, member *tnode, g pairing.Grant) (PairResult, error) {
	t.Helper()
	offer, err := newcomer.CreatePairing(pairing.KindJoin, pairing.Grant{})
	if err != nil {
		t.Fatal(err)
	}
	return member.UsePairing(context.Background(), offer.Payload, g)
}

// adoptNode has member adopt node as an untrusted node.
func adoptNode(t *testing.T, member, node *tnode, folders ...string) {
	t.Helper()
	if _, err := useJoin(t, node, member, pairing.Grant{Trust: "untrusted", Folders: folders}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "a session with the node", 20*time.Second, func() bool { return inSession(member, node) })
	for _, f := range folders {
		awaitListed(t, member, node, f)
	}
}

// awaitListed waits until member heard that a node has a folder: the first
// list that the node sends may be made before it has it.
func awaitListed(t *testing.T, member, node *tnode, folder string) {
	t.Helper()
	r, err := member.runner(folder)
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, "a list of the node with "+folder, 20*time.Second, func() bool {
		is, err := r.eng.DB().Meta("share:" + node.ID().String())
		return err == nil && len(is) > 0 && string(is) != "none"
	})
}

// inSession: a session is open, on both sides.
func inSession(a, b *tnode) bool { return a.Model().Connected(b.ID()) && b.Model().Connected(a.ID()) }

// awaitLink waits for a session between two devices.
func awaitLink(t *testing.T, a, b *tnode) {
	t.Helper()
	waitFor(t, a.Name()+" and "+b.Name()+" connected", 20*time.Second, func() bool { return inSession(a, b) })
}

// folderDevices lists the devices a folder is shared with in n's
// configuration.
func folderDevices(n *tnode, folder string) []string {
	f, ok := n.Config().Folder(folder)
	if !ok {
		return nil
	}
	return f.Devices
}

// shares tells whether n shares a folder with a device.
func shares(n *tnode, folder string, id identity.DeviceID) bool {
	return slices.Contains(folderDevices(n, folder), id.String())
}

// startAgain stops a node and starts another one on the same files.
func startAgain(t *testing.T, n *tnode) *tnode {
	t.Helper()
	n.Stop()
	again, err := New(n.opts)
	if err != nil {
		t.Fatal(err)
	}
	if err := again.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(again.Stop)
	return &tnode{Node: again, dir: n.dir, folder: n.folder}
}

// byHand starts a device whose messages the test writes itself: what an older
// version sends, for instance. It accepts every client; serve has each
// connection, which is closed when it returns.
func byHand(t *testing.T, name string, serve func(c *transport.Conn)) (*identity.Identity, string) {
	t.Helper()
	id, err := identity.Generate()
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			raw, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				c, err := transport.Accept(context.Background(), raw, transport.Options{Identity: id, Name: name}, func(transport.Peer) error { return nil })
				if err != nil {
					return
				}
				defer c.Close()
				serve(c)
			}()
		}
	}()
	return id, ln.Addr().String()
}
