package node

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"hlekkr/core/config"
	"hlekkr/core/pairing"
)

// TestRemovedDevicePairsAgain: once one of two devices has removed the
// other, or both have, a new pairing brings them back, whichever of them
// shows the code and in both directions, and a restart changes nothing.
func TestRemovedDevicePairsAgain(t *testing.T) {
	trusted := pairing.Grant{Trust: "trusted"}
	for _, code := range []struct {
		name string
		pair func(t *testing.T, a, b *tnode) (PairResult, error)
	}{
		{"alpha shows a code", func(t *testing.T, a, b *tnode) (PairResult, error) { return usePair(t, a, b, pairing.Grant{}) }},
		{"beta shows a code", func(t *testing.T, a, b *tnode) (PairResult, error) { return usePair(t, b, a, pairing.Grant{}) }},
		{"alpha adopts beta", func(t *testing.T, a, b *tnode) (PairResult, error) { return useJoin(t, b, a, trusted) }},
		{"beta adopts alpha", func(t *testing.T, a, b *tnode) (PairResult, error) { return useJoin(t, a, b, trusted) }},
	} {
		for _, both := range []bool{false, true} {
			name := "alpha removed beta, " + code.name
			if both {
				name = "each removed the other, " + code.name
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				a, b := newTestNode(t, "alpha"), newTestNode(t, "beta")
				pairAll(t, a, b)
				waitFor(t, "the first session", 20*time.Second, func() bool { return inSession(a, b) })
				if err := a.RemovePeer(b.ID()); err != nil {
					t.Fatal(err)
				}
				waitFor(t, "the end of the session", 20*time.Second, func() bool { return !b.Model().Connected(a.ID()) })
				if both {
					if err := b.RemovePeer(a.ID()); err != nil {
						t.Fatal(err)
					}
				}
				res, err := code.pair(t, a, b)
				if err != nil {
					t.Fatalf("pairing again: %v", err)
				}
				if res.Already {
					t.Fatal("told as already paired: one side did not know the other")
				}
				back := func(a, b *tnode) bool {
					return inSession(a, b) && !a.group.Revoked(b.ID()) && !b.group.Revoked(a.ID())
				}
				waitFor(t, "both members again, and connected", 20*time.Second, func() bool { return back(a, b) })
				// A folder shared since then stays shared.
				for _, p := range [][2]*tnode{{a, b}, {b, a}} {
					if err := p[0].AddFolder(config.Folder{ID: "f", Path: p[0].folder, Devices: []string{p[1].ID().String()}}); err != nil {
						t.Fatal(err)
					}
				}
				stays := func(a, b *tnode) {
					t.Helper()
					if !a.member(b.ID()) || len(folderDevices(a, "f")) != 1 {
						t.Fatalf("after a restart, %s holds %s as a member: %v, and shares f with %v", a.Name(), b.Name(), a.member(b.ID()), folderDevices(a, "f"))
					}
				}
				a = startAgain(t, a)
				stays(a, b)
				os.WriteFile(filepath.Join(a.folder, "after.txt"), []byte("after"), 0o644)
				a.Rescan("f")
				waitFor(t, "a file through the new link", 30*time.Second, func() bool {
					return readFile(filepath.Join(b.folder, "after.txt")) == "after"
				})
				b = startAgain(t, b)
				stays(b, a)
			})
		}
	}
}

// TestNodeShowsNoPairCode: a device the group holds untrusted neither signs
// nor vouches for anyone. A newcomer that used its code would hold it as
// trusted, and send it the keys of the group's folders.
func TestNodeShowsNoPairCode(t *testing.T) {
	a, node, phone := newTestNode(t, "alpha"), newTestNode(t, "node"), newTestNode(t, "phone")
	adoptNode(t, a, node)
	if !node.selfUntrusted() {
		t.Fatal("the node does not know it is one")
	}
	if offer, err := node.CreatePairing(pairing.KindPair, pairing.Grant{}); err == nil {
		res, err := phone.UsePairing(context.Background(), offer.Payload, pairing.Grant{})
		t.Fatalf("the untrusted node made a code; the phone used it: %+v, %v, and holds the node as %s", res, err, trustOfPeer(phone, node.ID()))
	} else if !strings.Contains(err.Error(), "join") {
		t.Fatalf("the refusal does not say what to do instead: %v", err)
	}
	// Nor does it adopt anyone. Its own "join" code is how it is paired.
	if _, err := useJoin(t, phone, node, pairing.Grant{Trust: "trusted"}); err == nil || phone.Model().IsKnown(node.ID()) {
		t.Fatalf("the untrusted node adopted a device: %v", err)
	}
	if _, err := useJoin(t, node, phone, pairing.Grant{Trust: "untrusted"}); err != nil {
		t.Fatal(err)
	}
	if trustOfPeer(phone, node.ID()) != "untrusted" {
		t.Fatalf("the phone holds the node as %s", trustOfPeer(phone, node.ID()))
	}
}

// TestPairCodeTakesNoGrant: the member that shows a "pair" code decides what
// it grants. A trust or a folder given with it on the other device cannot be
// honoured: refused, never dropped in silence while the device that made the
// code becomes a trusted one.
func TestPairCodeTakesNoGrant(t *testing.T) {
	a, server := newTestNode(t, "alpha"), newTestNode(t, "server")
	if err := a.AddFolder(config.Folder{ID: "docs", Path: a.folder}); err != nil {
		t.Fatal(err)
	}
	offer, err := server.CreatePairing(pairing.KindPair, pairing.Grant{})
	if err != nil {
		t.Fatal(err)
	}
	for _, g := range []pairing.Grant{{Trust: "untrusted"}, {Folders: []string{"docs"}}, {Trust: "untrusted", Folders: []string{"docs"}}} {
		_, err := a.UsePairing(context.Background(), offer.Payload, g)
		if err == nil || !strings.Contains(err.Error(), "join") {
			t.Fatalf("grant %+v with a pair code: %v", g, err)
		}
		if a.Model().IsKnown(server.ID()) || server.Model().IsKnown(a.ID()) || !server.tokens.Active() {
			t.Fatalf("grant %+v refused, but the pairing went on", g)
		}
	}
	// What an older hlekkrctl always sends means nothing more than the code.
	if _, err := a.UsePairing(context.Background(), offer.Payload, pairing.Grant{Trust: "trusted"}); err != nil {
		t.Fatal(err)
	}
}
