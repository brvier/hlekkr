package model

import (
	"bytes"
	"database/sql"
	"encoding/binary"
	"fmt"
	"testing"
	"time"

	"hlekkr/core/identity"
	"hlekkr/core/index"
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
	if _, err := n.m.applySealed(f, n.node, &pb.SealedIndexUpdate{Folder: "f", IndexId: []byte(indexID), Files: []*pb.SealedFile{sf}}); err != nil {
		n.t.Fatal(err)
	}
}

// clean does what the daemon does when it starts and every six hours. The clock
// of the index only moves then (index.Clock).
func (n *nodeSide) clean() {
	n.t.Helper()
	if err := n.eng.CleanReserved(); err != nil {
		n.t.Fatal(err)
	}
}

// pass lets time go by on a device that stays on.
func (n *nodeSide) pass(d time.Duration) {
	for ; d > 0; d -= 6 * time.Hour {
		n.now = n.now.Add(min(d, 6*time.Hour))
		n.clean()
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
	if keys, err := n.eng.DB().NodeKeys(n.node, nil); err != nil || len(keys) != 1 || keys[0].States[index.NodeRead] != 0 {
		t.Fatalf("a forgotten entry still counts as held by the node: %+v %v", keys, err)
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

// Once the node has declared a key retired, an entry sealed with it is
// refused, whatever its version: a leaked old key no longer gets a change in
// through the node (docs/CRYPTO.md §6.4, point 7).
func TestRetiredKeyRefused(t *testing.T) {
	old, cur := mustKey(t, 1, 1), mustKey(t, 2, 5)
	n := newNodeSide(t, old, cur)
	if n.ring.Current() != cur {
		t.Fatal("setup: the current key is not the latest generation")
	}

	// Before that the old key is still read: there may be entries that only
	// exist under it.
	n.present("i", old, vec(42, 1), false)
	if n.held() == nil {
		t.Fatal("entry sealed with the old key refused before the purge")
	}
	n.present("i", cur, vec(42, 2), false)
	if err := n.eng.DB().RetireNodeKeys(n.node, [][]byte{old.ID}); err != nil {
		t.Fatal(err)
	}

	// A deletion forged with the old key, under a version that dominates.
	n.present("i", old, vec(42, 3), true)
	if fi := n.held(); fi == nil || fi.Deleted || fi.Version.Counters[0].Value != 2 {
		t.Fatalf("entry sealed with a retired key accepted: %v", fi)
	}
	if n.count("vault-purged-key") != 1 || n.tampered() != 0 {
		t.Fatalf("events=%d tampered=%d", n.count("vault-purged-key"), n.tampered())
	}

	// A node that comes back with a new index does not make it valid again.
	n.present("j", old, vec(42, 3), true)
	if n.held() != nil || n.count("vault-purged-key") != 2 {
		t.Fatalf("entry sealed with a retired key accepted under a new index: %v", n.held())
	}
	n.present("j", cur, vec(42, 2), false)

	// Another key of the same generation as the current one, that the node
	// did not retire: two devices changed the key at the same time, and its
	// entries may be the only ones.
	other := mustKey(t, 2, 9)
	n.ring = vault.NewKeyring("f", []*vault.Key{old, cur, other})
	if n.ring.Current() != cur {
		t.Fatal("setup: a larger key of the same generation became current")
	}
	n.present("j", other, vec(42, 4), false)
	if n.held().Version.Counters[0].Value != 4 {
		t.Fatalf("entry sealed with the other key of a double key change refused: %v", n.held())
	}

	// The key that becomes current is read, retired by the node or not.
	next := mustKey(t, 3, 7)
	n.ring = vault.NewKeyring("f", []*vault.Key{old, cur, other, next})
	n.present("j", next, vec(42, 6), false)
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
	// Between two keys the versions prove nothing: the node had one entry
	// under each, lost its store, and has this one left. It may be all there
	// is of the file.
	next := mustKey(t, 2, 7)
	n.ring = vault.NewKeyring("f", []*vault.Key{key, next})
	n.present("index-4", next, vec(42, 5, 43, 1), false)
	if n.tampered() != 2 || n.held() == nil {
		t.Fatalf("earlier version under a new key: tampered=%d, held=%v", n.tampered(), n.held())
	}
	n.present("index-4", next, vec(42, 6, 43, 2), false)
	if n.tampered() != 2 || n.held() == nil || n.held().Version.Counters[0].Value != 6 {
		t.Fatalf("same version under the new key: tampered=%d, held=%v", n.tampered(), n.held())
	}
	// Under this key too, going back is then caught.
	n.present("index-5", next, vec(42, 5, 43, 1), false)
	if n.tampered() != 3 || n.held() != nil {
		t.Fatalf("earlier version under the same new key: tampered=%d, held=%v", n.tampered(), n.held())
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
	n.pass(SupersededKeyGrace - time.Minute)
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
	n.pass(SupersededKeyGrace + time.Minute)
	n.present("i", cur, vec(42, 7), false)
	if n.held().Version.Counters[0].Value != 6 || n.count("vault-purged-key") != 2 {
		t.Fatalf("entry of the previous key after the time is up: %v", n.held())
	}
}

// A clock that was wrong when the key was first seen, and is then set right,
// neither ends the delay at once nor makes it last until a date that is years
// away: a jump of the clock is worth a day at most.
func TestSupersededKeyExpiresWhateverTheClockWas(t *testing.T) {
	const day = 24 * time.Hour
	for _, wrong := range []time.Duration{-10 * day, 365 * day} {
		old, cur := mustKey(t, 1, 1), mustKey(t, 2, 5)
		n := newNodeSide(t, old, cur)
		right := n.now
		n.now = right.Add(wrong)
		n.clean()
		n.present("i", cur, vec(42, 1), false)
		n.now = right.Add(time.Minute)
		n.present("i", old, vec(42, 2), false)
		n.pass(SupersededKeyGrace - day - time.Hour)
		n.present("i", old, vec(42, 3), false)
		if n.held().Version.Counters[0].Value != 3 {
			t.Errorf("%v off: entry sealed with the previous key refused before the time is up: %v", wrong, n.held())
		}
		n.pass(day + 8*time.Hour) // going back stops the clock until the next clean-up
		n.present("i", old, vec(42, 4), false)
		if n.held().Version.Counters[0].Value != 3 || n.count("vault-purged-key") != 1 {
			t.Errorf("%v off: entry sealed with the previous key taken after the time is up: %v", wrong, n.held())
		}
	}
}

// A version up to 0.14.4 noted the date of the computer, in an index without a
// clock: the delay goes on from there, or starts again if that date is still to
// come.
func TestSupersededKeyNotedByAnEarlierVersion(t *testing.T) {
	const day = 24 * time.Hour
	for noted, left := range map[time.Duration]time.Duration{-3 * day: 4 * day, 100 * day: 7 * day} {
		old, cur := mustKey(t, 1, 1), mustKey(t, 2, 5)
		n := newNodeSide(t, old, cur)
		raw, err := sql.Open("sqlite3", "file:"+n.dbPath)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := raw.Exec(`DELETE FROM meta WHERE key='clock'`); err != nil {
			t.Fatal(err)
		}
		raw.Close()
		since := binary.BigEndian.AppendUint64(bytes.Clone(cur.ID), uint64(n.now.Add(noted).Unix()))
		if err := n.eng.DB().SetMeta(keySinceMeta, since); err != nil {
			t.Fatal(err)
		}
		n.present("i", old, vec(42, 1), false)
		n.pass(left - time.Hour)
		n.present("i", old, vec(42, 2), false)
		if n.held().Version.Counters[0].Value != 2 {
			t.Errorf("noted %v from now: entry sealed with the previous key refused before the time is up: %v", noted, n.held())
		}
		n.pass(2 * time.Hour)
		n.present("i", old, vec(42, 3), false)
		if n.held().Version.Counters[0].Value != 2 || n.count("vault-purged-key") != 1 {
			t.Errorf("noted %v from now: entry sealed with the previous key taken after the time is up: %v", noted, n.held())
		}
	}
}

// The altered entries of one message make one notice, with their number: a
// node sends as many as it likes, and each notice is written to the disk.
func TestAlteredEntriesMakeOneNotice(t *testing.T) {
	key := mustKey(t, 1, 1)
	n := newNodeSide(t, key)
	n.present("i", key, vec(42, 1), false)

	const altered = 300
	u := &pb.SealedIndexUpdate{Folder: "f", IndexId: []byte("i")}
	for i := range altered {
		sf, err := key.Seal(&pb.FileInfo{Name: fmt.Sprintf("doc-%d", i), Type: pb.FileType_FILE, Sequence: uint64(i + 2), Version: vec(42, 1)})
		if err != nil {
			t.Fatal(err)
		}
		sf.Sealed[len(sf.Sealed)-1] ^= 1
		u.Files = append(u.Files, sf)
	}
	n.m.mu.Lock()
	f := n.m.folders["f"]
	n.m.mu.Unlock()
	if _, err := n.m.applySealed(f, n.node, u); err != nil {
		t.Fatal(err)
	}
	if got := n.count("vault-tampered"); got != 1 || n.tampered() != altered {
		t.Fatalf("%d notices for %d altered entries, %d counted", got, altered, n.tampered())
	}
	if n.held() == nil {
		t.Fatal("the entry that was not altered is gone")
	}
}
