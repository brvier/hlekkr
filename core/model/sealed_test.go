package model

import (
	"bytes"
	"context"
	"testing"
	"time"

	"hlekkr/core/identity"
	"hlekkr/core/protocol/pb"
	"hlekkr/core/vault"
)

// nodeSide is a trusted device facing an untrusted node that the test plays:
// it presents whatever sealed entries the test hands it.
type nodeSide struct {
	*side
	node   identity.DeviceID
	ring   *vault.Keyring
	events []Event
}

func newNodeSide(t *testing.T, keys ...*vault.Key) *nodeSide {
	t.Helper()
	n := &nodeSide{side: newSide(t, "a"), node: identity.ComputeID([]byte("node"), nil)}
	n.ring = vault.NewKeyring("f", keys)
	n.m.hooks.Keyring = func(string) *vault.Keyring { return n.ring }
	n.m.hooks.Event = func(e Event) { n.events = append(n.events, e) }
	n.m.SetDevice(Device{ID: n.node, Trust: Untrusted})
	n.addFolder(n.node)
	return n
}

func mustKey(t *testing.T, gen uint32, fill byte) *vault.Key {
	t.Helper()
	k, err := vault.NewKey("f", gen, bytes.Repeat([]byte{fill}, vault.KeySize))
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func vec(counters ...uint64) *pb.Vector {
	v := &pb.Vector{}
	for i := 0; i+1 < len(counters); i += 2 {
		v.Counters = append(v.Counters, &pb.Counter{Id: counters[i], Value: counters[i+1]})
	}
	return v
}

// present has the node send one entry for "doc", sealed with k.
func (n *nodeSide) present(indexID string, k *vault.Key, v *pb.Vector, deleted bool) {
	n.t.Helper()
	sf, err := k.Seal(&pb.FileInfo{Name: "doc", Type: pb.FileType_FILE, Sequence: 1, Deleted: deleted, Version: v})
	if err != nil {
		n.t.Fatal(err)
	}
	n.m.mu.Lock()
	f := n.m.folders["f"]
	n.m.mu.Unlock()
	if err := n.m.applySealed(f, n.node, &pb.SealedIndexUpdate{Folder: "f", IndexId: []byte(indexID), Files: []*pb.SealedFile{sf}}); err != nil {
		n.t.Fatal(err)
	}
}

func (n *nodeSide) tampered() int { return n.m.VaultPeers("f")[0].Tampered }

// held returns the node's entry for "doc" as this device sees it, or nil.
func (n *nodeSide) held() *pb.FileInfo {
	n.t.Helper()
	fi, err := n.eng.DB().Remote(n.node, "doc")
	if err != nil {
		n.t.Fatal(err)
	}
	return fi
}

func (n *nodeSide) count(event string) int {
	c := 0
	for _, e := range n.events {
		if e.Type == event {
			c++
		}
	}
	return c
}

// A node that presents an older entry again is caught, also when it first
// announces a new index, as a node whose store was rebuilt does
// (docs/CRYPTO.md §6.4, point 6).
func TestSealedRegressionSurvivesIndexReset(t *testing.T) {
	key := mustKey(t, 1, 1)
	n := newNodeSide(t, key)

	n.present("index-1", key, vec(42, 2), false)
	if n.tampered() != 0 || n.held() == nil {
		t.Fatalf("first entry: tampered=%d, held=%v", n.tampered(), n.held())
	}
	n.present("index-1", key, vec(42, 1), false)
	if n.tampered() != 1 || n.held().Version.Counters[0].Value != 2 {
		t.Fatalf("older entry under the same index: tampered=%d, held=%v", n.tampered(), n.held())
	}

	// New index: the entries are forgotten, the references are not.
	n.present("index-2", key, vec(42, 1), false)
	if n.tampered() != 2 {
		t.Fatalf("older entry under a new index: tampered=%d", n.tampered())
	}
	if fi := n.held(); fi != nil {
		t.Fatalf("the older entry was taken as the node's: %v", fi)
	}
	if refs, err := n.eng.DB().SealedRefs(n.node); err != nil || len(refs) != 0 {
		t.Fatalf("a forgotten entry still counts as held by the node: %v %v", refs, err)
	}
	// The same version again is no regression.
	n.present("index-2", key, vec(42, 2), false)
	if n.tampered() != 2 || n.held() == nil {
		t.Fatalf("same version under the new index: tampered=%d, held=%v", n.tampered(), n.held())
	}

	// A rebuilt node may hold the other branch of a conflict; a node that
	// kept its index may not swap branches.
	n.present("index-3", key, vec(42, 1, 43, 1), false)
	if n.tampered() != 2 || n.held() == nil || len(n.held().Version.Counters) != 2 {
		t.Fatalf("concurrent entry under a new index: tampered=%d, held=%v", n.tampered(), n.held())
	}
	n.present("index-3", key, vec(42, 2), false)
	if n.tampered() != 3 {
		t.Fatalf("concurrent entry under the same index: tampered=%d", n.tampered())
	}

	// Removing the node forgets what it presented.
	if err := n.eng.DropRemote(n.node); err != nil {
		t.Fatal(err)
	}
	n.present("index-4", key, vec(42, 1), false)
	if n.tampered() != 3 || n.held() == nil {
		t.Fatalf("after the node was removed: tampered=%d, held=%v", n.tampered(), n.held())
	}
}

// Once this device has asked the node to forget the other keys, an entry
// sealed with one of them is refused, whatever its version: a leaked old key
// no longer gets a change in through the node (docs/CRYPTO.md §6.4, point 7).
func TestPurgedKeyRefused(t *testing.T) {
	old, cur := mustKey(t, 1, 1), mustKey(t, 2, 5)
	n := newNodeSide(t, old, cur)
	if n.ring.Current() != cur {
		t.Fatal("setup: the current key is not the latest generation")
	}

	// Before the purge the old key is still read: the device may have
	// entries left to receive that only exist under it.
	n.present("i", old, vec(42, 1), false)
	if n.held() == nil {
		t.Fatal("entry sealed with the old key refused before the purge")
	}
	n.present("i", cur, vec(42, 2), false)
	if err := n.eng.DB().SetMeta(purgeMetaKey(n.node), cur.ID); err != nil {
		t.Fatal(err)
	}

	// A deletion forged with the old key, under a version that dominates.
	n.present("i", old, vec(42, 3), true)
	if fi := n.held(); fi == nil || fi.Deleted || fi.Version.Counters[0].Value != 2 {
		t.Fatalf("entry sealed with a purged key accepted: %v", fi)
	}
	if n.count("vault-purged-key") != 1 || n.tampered() != 0 {
		t.Fatalf("events=%d tampered=%d", n.count("vault-purged-key"), n.tampered())
	}

	// Another key of the purged generation that is not the current one.
	other := mustKey(t, 2, 9)
	n.ring = vault.NewKeyring("f", []*vault.Key{old, cur, other})
	if n.ring.Current() != cur {
		t.Fatal("setup: a larger key of the same generation became current")
	}
	n.present("i", other, vec(42, 4), false)
	if n.held().Version.Counters[0].Value != 2 || n.count("vault-purged-key") != 2 {
		t.Fatalf("entry sealed with another key of the purged generation: %v", n.held())
	}

	// A smaller key of the same generation becomes current: it is read, as
	// the node accepts it too. So is a later generation.
	smaller := mustKey(t, 2, 3)
	n.ring = vault.NewKeyring("f", []*vault.Key{old, cur, other, smaller})
	if n.ring.Current() != smaller {
		t.Fatal("setup: the smaller key is not current")
	}
	n.present("i", smaller, vec(42, 5), false)
	if n.held().Version.Counters[0].Value != 5 {
		t.Fatalf("entry sealed with the new current key refused: %v", n.held())
	}
	next := mustKey(t, 3, 7)
	n.ring = vault.NewKeyring("f", []*vault.Key{old, cur, other, smaller, next})
	n.present("i", next, vec(42, 6), false)
	if n.held().Version.Counters[0].Value != 6 || n.count("vault-purged-key") != 2 || n.tampered() != 0 {
		t.Fatalf("entry of a later generation: %v, events=%d, tampered=%d", n.held(), n.count("vault-purged-key"), n.tampered())
	}
}

// After a rebuilt node was allowed the other branch of a conflict, a version
// earlier than what it presented first is still caught: the device keeps
// the join of everything it retained (docs/CRYPTO.md §6.4, point 6).
func TestSealedRollbackThroughOtherBranch(t *testing.T) {
	key := mustKey(t, 1, 1)
	n := newNodeSide(t, key)

	n.present("index-1", key, vec(42, 5), false)
	n.present("index-2", key, vec(42, 3, 43, 1), false)
	if n.tampered() != 0 || n.held() == nil || len(n.held().Version.Counters) != 2 {
		t.Fatalf("other branch under a new index: tampered=%d, held=%v", n.tampered(), n.held())
	}
	// Rebuilt again, with a version earlier than the first one.
	n.present("index-3", key, vec(42, 4), false)
	if n.tampered() != 1 || n.held() != nil {
		t.Fatalf("earlier version through the other branch: tampered=%d, held=%v", n.tampered(), n.held())
	}
	// What follows the accepted branch, or both, is not a regression.
	n.present("index-3", key, vec(42, 3, 43, 2), false)
	n.present("index-3", key, vec(42, 6, 43, 2), false)
	if n.tampered() != 1 || n.held() == nil || n.held().Version.Counters[0].Value != 6 {
		t.Fatalf("later versions: tampered=%d, held=%v", n.tampered(), n.held())
	}
	// The first branch again is, under any index.
	n.present("index-4", key, vec(42, 5), false)
	if n.tampered() != 2 {
		t.Fatalf("first branch presented again: tampered=%d", n.tampered())
	}
	// The same holds across a key change: an entry sealed with another key
	// that is earlier than the join is not taken (and is no tampering).
	next := mustKey(t, 2, 7)
	n.ring = vault.NewKeyring("f", []*vault.Key{key, next})
	n.present("index-4", next, vec(42, 5, 43, 1), false)
	if n.tampered() != 2 || n.held() != nil {
		t.Fatalf("earlier version under a new key: tampered=%d, held=%v", n.tampered(), n.held())
	}
	n.present("index-4", next, vec(42, 6, 43, 2), false)
	if n.tampered() != 2 || n.held() == nil {
		t.Fatalf("same version under the new key: tampered=%d, held=%v", n.tampered(), n.held())
	}
}

// The keys the current one superseded are read for a limited time, whether
// or not the node let the purge be asked (docs/CRYPTO.md §6.4, point 7).
func TestSupersededKeyExpires(t *testing.T) {
	old, cur := mustKey(t, 1, 1), mustKey(t, 2, 5)
	n := newNodeSide(t, old, cur)

	n.present("i", old, vec(42, 1), false)
	if n.held() == nil {
		t.Fatal("entry sealed with the previous key refused right after the key change")
	}
	n.now = n.now.Add(SupersededKeyGrace - time.Minute)
	n.present("i", old, vec(42, 2), false)
	if n.held().Version.Counters[0].Value != 2 {
		t.Fatal("entry sealed with the previous key refused before the time is up")
	}
	n.now = n.now.Add(2 * time.Minute)
	n.present("i", old, vec(42, 3), true)
	if fi := n.held(); fi.Deleted || fi.Version.Counters[0].Value != 2 || n.count("vault-purged-key") != 1 || n.tampered() != 0 {
		t.Fatalf("entry sealed with the previous key after the time is up: %v, events=%d", fi, n.count("vault-purged-key"))
	}
	n.present("i", cur, vec(42, 4), false)
	if n.held().Version.Counters[0].Value != 4 {
		t.Fatal("entry sealed with the current key refused")
	}
	// A new current key starts a new period for the one it replaces.
	next := mustKey(t, 3, 7)
	n.ring = vault.NewKeyring("f", []*vault.Key{old, cur, next})
	n.present("i", cur, vec(42, 5), false)
	n.present("i", old, vec(42, 6), false)
	if n.held().Version.Counters[0].Value != 6 {
		t.Fatalf("entries of the previous keys right after a key change: %v", n.held())
	}
	n.now = n.now.Add(SupersededKeyGrace + time.Minute)
	n.present("i", cur, vec(42, 7), false)
	if n.held().Version.Counters[0].Value != 6 || n.count("vault-purged-key") != 2 {
		t.Fatalf("entry of the previous key after the time is up: %v", n.held())
	}
}

// recConn records what a device sends to a node.
type recConn struct {
	to   identity.DeviceID
	sent []*pb.Message
}

func (c *recConn) DeviceID() identity.DeviceID { return c.to }
func (c *recConn) RemoteAddr() string          { return "rec" }
func (c *recConn) Close(string)                {}
func (c *recConn) Send(m *pb.Message) error    { c.sent = append(c.sent, m); return nil }
func (c *recConn) RequestBlock(context.Context, *pb.BlockRequest) (*pb.BlockResponse, error) {
	return nil, errNoBlock
}

// The purge is asked once, then once more in each later session: a request
// lost with a connection is not lost for good (docs/CRYPTO.md §6.6).
func TestPurgeAskedAgainEachSession(t *testing.T) {
	old, cur := mustKey(t, 1, 1), mustKey(t, 2, 5)
	n := newNodeSide(t, old, cur)
	session := func() *recConn {
		c := &recConn{to: n.node}
		n.m.mu.Lock()
		n.m.peers[n.node] = &peer{conn: c, ccReceived: true, sent: map[string]uint64{}, resend: map[string]bool{}, purged: map[string]bool{}}
		n.m.mu.Unlock()
		return c
	}
	purges := func(c *recConn) int {
		k := 0
		for _, m := range c.sent {
			if p := m.GetVaultPurge(); p != nil && p.Folder == "f" && p.Generation == 2 && bytes.Equal(p.KeepKeyId, cur.ID) {
				k++
			}
		}
		return k
	}
	first := session()
	n.m.CheckPurges("f")
	n.m.CheckPurges("f")
	if purges(first) != 1 || n.count("vault-purge-requested") != 1 {
		t.Fatalf("first session: %d purge requests, %d events", purges(first), n.count("vault-purge-requested"))
	}
	second := session()
	n.m.CheckPurges("f")
	n.m.CheckPurges("f")
	if purges(second) != 1 || n.count("vault-purge-requested") != 1 {
		t.Fatalf("second session: %d purge requests, %d events", purges(second), n.count("vault-purge-requested"))
	}
}
