package node

import (
	"bytes"
	"encoding/json"
	"errors"
	"math"
	"os"
	"path/filepath"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	"hlekkr/core/config"
	"hlekkr/core/identity"
	"hlekkr/core/protocol/pb"
	"hlekkr/core/vault"
)

// fullDisk is a secret storage that refuses to write while it is full.
type fullDisk struct {
	identity.SecretStore
	full atomic.Bool
}

var errFull = errors.New("no space left on device")

func (s *fullDisk) Save(name string, b []byte) error {
	if s.full.Load() {
		return errFull
	}
	return s.SecretStore.Save(name, b)
}

// newNodeOnDisk is a node whose secrets are on a disk that can be full.
func newNodeOnDisk(t *testing.T, name string) (*tnode, *fullDisk) {
	t.Helper()
	disk := &fullDisk{}
	return newTestNodeWith(t, name, func(o *Options) {
		disk.SecretStore = identity.FileStore{Dir: o.Paths.StateDir}
		o.Secrets = disk
		o.ReportInterval = 200 * time.Millisecond
	}), disk
}

// awaitSameKeys waits until the devices have the same keys of folder f.
func awaitSameKeys(t *testing.T, nodes ...*tnode) {
	t.Helper()
	same := func(a, b *pb.FolderKey) bool { return proto.Equal(a, b) }
	waitFor(t, "the same keys everywhere", 20*time.Second, func() bool {
		first := nodes[0].folderKeysPB("f")
		return len(first) > 0 && !slices.ContainsFunc(nodes, func(n *tnode) bool { return !slices.EqualFunc(n.folderKeysPB("f"), first, same) })
	})
}

// loseKeys stops a device and starts it again without its folder keys.
func loseKeys(t *testing.T, n *tnode) *tnode {
	t.Helper()
	n.Stop()
	if err := os.Remove(filepath.Join(n.opts.Paths.StateDir, folderKeysSecret)); err != nil {
		t.Fatal(err)
	}
	return startAgain(t, n)
}

// TestKeyOfANewFolderNotSaved: the key of a new folder cannot be written. The
// folder is not added, and a second attempt does not find a key that only the
// memory holds: a restart would lose it, with all that it sealed.
func TestKeyOfANewFolderNotSaved(t *testing.T) {
	a, disk := newNodeOnDisk(t, "alpha")
	disk.full.Store(true)
	for i := range 2 {
		if err := a.AddFolder(config.Folder{ID: "f", Path: a.folder}); !errors.Is(err, errFull) {
			t.Fatalf("attempt %d to add a folder whose key is not saved: %v", i, err)
		}
		if gen := a.FolderKeyGeneration("f"); gen != 0 {
			t.Fatalf("attempt %d leaves a key of generation %d in memory", i, gen)
		}
	}
	disk.full.Store(false)
	if err := a.AddFolder(config.Folder{ID: "f", Path: a.folder}); err != nil {
		t.Fatal(err)
	}
	before := a.folderKeysPB("f")
	a = startAgain(t, a)
	if after := a.folderKeysPB("f"); len(before) != 1 || len(after) != 1 || !proto.Equal(before[0], after[0]) {
		t.Fatalf("%d keys before a restart, %d after, or not the same", len(before), len(after))
	}
}

// TestRenewalNotSaved: a renewal that cannot be written changes nothing. The
// new key neither seals nor reaches the other devices, which would go on with
// it while a restart takes it from this one.
func TestRenewalNotSaved(t *testing.T) {
	a, disk := newNodeOnDisk(t, "alpha")
	b := newTestNode(t, "beta")
	link(t, a, b)
	awaitSameKeys(t, a, b)
	before := len(a.folderKeysPB("f"))
	disk.full.Store(true)
	if _, err := a.RotateKey("f"); !errors.Is(err, errFull) || !errors.Is(err, ErrInternal) {
		t.Fatalf("a renewal that is not saved: %v", err)
	}
	if keys, gen := a.keysFor(b.ID(), "f"); gen != 1 || len(keys) != before {
		t.Fatalf("after a renewal that failed, %d keys are sent, generation %d", len(keys), gen)
	}
	disk.full.Store(false)
	if gen, err := a.RotateKey("f"); err != nil || gen != 2 {
		t.Fatalf("renewal once there is room again: %d, %v", gen, err)
	}
	awaitSameKeys(t, a, b)
}

// TestReceivedKeyNotSaved: a key that another device made cannot be written
// here. It is not used, this shows, and it is taken as soon as there is room
// again, without waiting for another connection.
func TestReceivedKeyNotSaved(t *testing.T) {
	a, disk := newNodeOnDisk(t, "alpha")
	b := newTestNode(t, "beta")
	link(t, a, b)
	awaitSameKeys(t, a, b)
	disk.full.Store(true)
	if _, err := b.RotateKey("f"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "a problem on alpha", 20*time.Second, func() bool { return hasProblem(a, "folder-key-missing") })
	if gen := a.FolderKeyGeneration("f"); gen != 1 {
		t.Fatalf("generation %d is in use, and not saved", gen)
	}
	disk.full.Store(false)
	awaitSameKeys(t, a, b)
	waitFor(t, "no problem any more", 20*time.Second, func() bool { return !hasProblem(a, "folder-key-missing") })
	if a = startAgain(t, a); a.FolderKeyGeneration("f") != 2 {
		t.Fatalf("generation %d after a restart", a.FolderKeyGeneration("f"))
	}
}

// TestKeyOfTheLastGeneration: a trusted device sends a key of the last
// generation there is. It is refused: once the device is revoked, nothing could
// come after its key, which would go on sealing what the untrusted nodes keep.
func TestKeyOfTheLastGeneration(t *testing.T) {
	a, b := newTestNode(t, "alpha"), newTestNode(t, "beta")
	link(t, a, b)
	awaitSameKeys(t, a, b)
	since := lastEvent(a)
	a.receiveFolderKeys(b.ID(), "f", []*pb.FolderKey{{Generation: math.MaxUint32, Key: someKey(1)}}, math.MaxUint32)
	if gen := a.FolderKeyGeneration("f"); gen != 1 {
		t.Fatalf("generation %d is in use", gen)
	}
	if e := eventsSince(a, since, "folder-key-rejected"); len(e) != 1 || e[0].Device != b.ID().String() {
		t.Fatalf("events: %+v", e)
	}
	if err := a.RevokePeer(b.ID()); err != nil {
		t.Fatal(err)
	}
	if gen, err := a.RotateKey("f"); err != nil || gen != 2 || hasProblem(a, "key-rotation-needed") {
		t.Fatalf("renewal after the device left: %d, %v", gen, err)
	}
}

// TestNoGenerationLeft: a version up to 0.14.4 took such a key. A renewal
// fails instead of making a key that is never used, and of saying it is done.
func TestNoGenerationLeft(t *testing.T) {
	a := newTestNode(t, "alpha")
	if err := a.AddFolder(config.Folder{ID: "f", Path: a.folder}); err != nil {
		t.Fatal(err)
	}
	a.keysMu.Lock()
	a.folderKeys["f"].Keys = append(a.folderKeys["f"].Keys, storedKey{Generation: math.MaxUint32, Key: someKey(1)})
	a.keysMu.Unlock()
	since := lastEvent(a)
	if gen, err := a.RotateKey("f"); err == nil {
		t.Fatalf("renewal without a generation left: answers %d", gen)
	}
	if n := len(a.folderKeysPB("f")); n != 2 || len(eventsSince(a, since, "key-rotated")) != 0 {
		t.Fatalf("a renewal that failed leaves %d keys", n)
	}
}

// TestKeysTaken: what is taken of the keys sent by another device.
func TestKeysTaken(t *testing.T) {
	list := func(from, to uint32) []*pb.FolderKey {
		var out []*pb.FolderKey
		for g := to; g >= from; g-- { // the newest first: the order does not matter
			out = append(out, &pb.FolderKey{Generation: g, Key: someKey(byte(g))})
		}
		return out
	}
	for name, c := range map[string]struct {
		known, sent []*pb.FolderKey
		current     uint32
		kept        int
		refused     uint32
	}{
		"first key of an accepted folder": {nil, list(1, 1), 1, 1, 0},
		"all the keys of an old folder":   {nil, list(1, 400), 400, 400, 0},
		"the keys of the latest renewals": {list(1, 2), list(1, 9), 9, 9, 0},
		"two keys of the same generation": {list(1, 1), []*pb.FolderKey{{Generation: 1, Key: someKey(9)}}, 1, 2, 0},
		"renewals that were all missed":   {list(1, 1), list(900, 1200), 1200, 302, 0},
		"a generation out of nowhere":     {list(1, 3), list(1004, 1004), 3, 3, 1004},
		"the last generation":             {list(1, 3), append(list(4, 4), list(math.MaxUint32, math.MaxUint32)...), 4, 4, math.MaxUint32},
		"no generation, no key":           {list(1, 1), []*pb.FolderKey{{Generation: 0, Key: someKey(3)}, {Generation: 2, Key: []byte("short")}}, 1, 1, 0},
		"more than one message brings":    {list(1, 1), list(2, 700), 501, 501, 0},
		"the rest, with the next message": {list(1, 501), list(1, 700), 700, 700, 0},
		"a flood of keys":                 {nil, append(list(1, 600), list(math.MaxUint32, math.MaxUint32)...), 500, 500, math.MaxUint32},
	} {
		t.Run(name, func(t *testing.T) {
			fk := &folderKey{}
			for _, k := range c.known {
				fk.add(k.Generation, k.Key)
			}
			added, _, refused := fk.take(c.sent)
			if fk.current() != c.current || len(fk.Keys) != c.kept || refused != c.refused || added != (c.kept > len(c.known)) {
				t.Fatalf("generation %d, %d keys, %d refused, added %v; want %d, %d, %d", fk.current(), len(fk.Keys), refused, added, c.current, c.kept, c.refused)
			}
		})
	}
}

// TestKeysSent: the most recent keys of a folder are sent, few enough for the
// configuration that carries them.
func TestKeysSent(t *testing.T) {
	a, b := newTestNode(t, "alpha"), newTestNode(t, "beta")
	link(t, a, b)
	awaitSameKeys(t, a, b)
	b.Stop()
	a.keysMu.Lock()
	for g := uint32(2); g <= 700; g++ {
		a.folderKeys["f"].add(g, someKey(byte(g)))
	}
	a.keysMu.Unlock()
	keys, gen := a.keysFor(b.ID(), "f")
	if gen != 700 || len(keys) != 500 || keys[0].Generation != 201 || keys[499].Generation != 700 {
		t.Fatalf("%d keys sent, generations %d to %d, current %d", len(keys), keys[0].Generation, keys[len(keys)-1].Generation, gen)
	}
}

// someKey is a folder key that depends on n alone.
func someKey(n byte) []byte { return bytes.Repeat([]byte{n}, vault.KeySize) }

// TestTakenBackThenRevoked: a folder is taken back from a device before that
// device is revoked. It still has the key, which has to be renewed: whoever
// holds what an untrusted node keeps could open it with that key.
func TestTakenBackThenRevoked(t *testing.T) {
	setUp := func(t *testing.T) (a, b *tnode) {
		a, b = newTestNode(t, "alpha"), newTestNode(t, "beta")
		link(t, a, b)
		awaitSameKeys(t, a, b)
		return a, b
	}
	takeBack := func(t *testing.T, a, b *tnode) {
		t.Helper()
		if err := a.UnshareFolder("f", b.ID()); err != nil {
			t.Fatal(err)
		}
		if hasProblem(a, "key-rotation-needed") {
			t.Fatal("a device of the group is no reason to renew a key")
		}
	}
	revoke := func(t *testing.T, a, b *tnode) []Problem {
		t.Helper()
		if err := a.RevokePeer(b.ID()); err != nil {
			t.Fatal(err)
		}
		return problemsOf(a, "key-rotation-needed")
	}

	t.Run("at once", func(t *testing.T) {
		a, b := setUp(t)
		takeBack(t, a, b)
		if p := revoke(t, a, b); len(p) != 1 || p[0].Folder != "f" || p[0].Device != b.ID().String() {
			t.Fatalf("problems: %+v", p)
		}
		if _, err := a.RotateKey("f"); err != nil || hasProblem(a, "key-rotation-needed") {
			t.Fatalf("the renewal does not settle it: %v", err)
		}
	})
	t.Run("after a restart", func(t *testing.T) {
		a, b := setUp(t)
		takeBack(t, a, b)
		b.Stop()
		if p := revoke(t, startAgain(t, a), b); len(p) != 1 {
			t.Fatalf("problems: %+v", p)
		}
	})
	t.Run("renewed meanwhile", func(t *testing.T) {
		a, b := setUp(t)
		takeBack(t, a, b)
		if _, err := a.RotateKey("f"); err != nil {
			t.Fatal(err)
		}
		if p := revoke(t, a, b); len(p) != 0 {
			t.Fatalf("beta never had the current key: %+v", p)
		}
	})
	t.Run("a key that it made", func(t *testing.T) {
		a, b := setUp(t)
		if _, err := b.RotateKey("f"); err != nil {
			t.Fatal(err)
		}
		awaitSameKeys(t, a, b)
		takeBack(t, a, b)
		if p := revoke(t, a, b); len(p) != 1 {
			t.Fatalf("problems: %+v", p)
		}
	})
	t.Run("folder removed, then added again", func(t *testing.T) {
		a, b := setUp(t)
		if err := a.RemoveFolder("f"); err != nil {
			t.Fatal(err)
		}
		if p := revoke(t, a, b); len(p) != 0 {
			t.Fatalf("asked for a folder that is not there: %+v", p)
		}
		if err := a.AddFolder(config.Folder{ID: "f", Path: a.folder}); err != nil {
			t.Fatal(err)
		}
		if p := problemsOf(a, "key-rotation-needed"); len(p) != 1 {
			t.Fatalf("the folder has the same key as before: %+v", p)
		}
	})
	t.Run("keys of an older version", func(t *testing.T) {
		a, b := setUp(t)
		b.Stop() // it does not come back: nothing is exchanged with it any more
		a.Stop()
		dropField(t, filepath.Join(a.opts.Paths.StateDir, folderKeysSecret), "holders")
		a = startAgain(t, a)
		takeBack(t, a, b)
		if p := revoke(t, a, b); len(p) != 1 {
			t.Fatalf("problems: %+v", p)
		}
	})
}

// TestRenewalAskedBeforeTheDeviceLeaves: once a revoked device is out of the
// configuration, nothing tells which folders it had. A stop between the two
// writes leaves the renewals asked for, and a device that is still to be taken
// out at the next start.
func TestRenewalAskedBeforeTheDeviceLeaves(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root writes anywhere")
	}
	a, b := newTestNode(t, "alpha"), newTestNode(t, "beta")
	link(t, a, b)
	awaitSameKeys(t, a, b)
	if err := a.AddFolder(config.Folder{ID: "g", Path: t.TempDir(), Devices: []string{b.ID().String()}}); err != nil {
		t.Fatal(err)
	}
	asked := func() (folders []string) {
		for _, p := range problemsOf(a, "key-rotation-needed") {
			folders = append(folders, p.Folder)
		}
		slices.Sort(folders)
		return folders
	}
	dir := filepath.Dir(a.paths.ConfigFile)
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(dir, 0o700)
	a.RevokePeer(b.ID())
	if got := asked(); !slices.Equal(got, []string{"f", "g"}) {
		t.Fatalf("beta is still configured, and the renewals asked for are %v", got)
	}
	os.Chmod(dir, 0o700)
	a = startAgain(t, a)
	if got := asked(); a.member(b.ID()) || !slices.Equal(got, []string{"f", "g"}) {
		t.Fatalf("after a restart, beta is a member: %v, and the renewals asked for are %v", a.member(b.ID()), got)
	}
}

// dropField takes a field out of every object of a JSON file.
func dropField(t *testing.T, path, name string) {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var v any
	if err := json.Unmarshal(b, &v); err != nil {
		t.Fatal(err)
	}
	var drop func(v any)
	drop = func(v any) {
		if m, ok := v.(map[string]any); ok {
			delete(m, name)
			for _, x := range m {
				drop(x)
			}
		}
	}
	drop(v)
	if b, err = json.Marshal(v); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
}

// TestNoKeyForARevokedDevice: the registry of the group holds a device
// revoked, and it is still in the configuration: it gets no key any more.
func TestNoKeyForARevokedDevice(t *testing.T) {
	a, b := newTestNode(t, "alpha"), newTestNode(t, "beta")
	link(t, a, b)
	awaitSameKeys(t, a, b)
	st, err := a.group.Revoke(a.id, b.ID(), a.now())
	if err != nil {
		t.Fatal(err)
	}
	a.group.Record(st)
	if keys, gen := a.keysFor(b.ID(), "f"); len(keys) != 0 || gen != 0 {
		t.Fatalf("%d keys for a revoked device, generation %d", len(keys), gen)
	}
}

// TestFolderWithoutKey: a folder is configured without a key, as after a
// failure to save it, or once added to config.toml by hand: an untrusted node
// would never get anything. It gets a key at startup when no trusted device
// can have one.
func TestFolderWithoutKey(t *testing.T) {
	a, node := newTestNode(t, "alpha"), newTestNode(t, "node")
	if err := os.MkdirAll(a.folder, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(a.folder, "x.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := a.AddFolder(config.Folder{ID: "f", Path: a.folder}); err != nil {
		t.Fatal(err)
	}
	a = loseKeys(t, a)
	if gen := a.FolderKeyGeneration("f"); gen != 1 {
		t.Fatalf("a folder that nobody else has starts with a key of generation %d", gen)
	}
	adoptNode(t, a, node, "f")
	waitFor(t, "the file kept by the node", 20*time.Second, func() bool {
		st, err := node.Folder("f")
		return err == nil && st.Vault != nil && st.Vault.Entries == 1
	})
}

// TestFolderWaitsForItsKey: a trusted device shares the folder too, and may
// have its key. This one makes none at startup, says that the node gets
// nothing, and a renewal makes the key if nobody has it after all.
func TestFolderWaitsForItsKey(t *testing.T) {
	a, b, node := newTestNode(t, "alpha"), newTestNode(t, "beta"), newTestNode(t, "node")
	link(t, a, b)
	awaitSameKeys(t, a, b)
	adoptNode(t, a, node, "f")
	b.Stop()
	if hasProblem(a, "folder-key-missing") {
		t.Fatal("a folder that has its key is said to have none")
	}
	a = loseKeys(t, a)
	if gen := a.FolderKeyGeneration("f"); gen != 0 {
		t.Fatalf("a key of generation %d was made next to the one that beta may have", gen)
	}
	p := problemsOf(a, "folder-key-missing")
	if len(p) != 1 || p[0].Folder != "f" || p[0].Action != "rotate-key" {
		t.Fatalf("problem shown: %+v", p)
	}
	if gen, err := a.RotateKey("f"); err != nil || gen != 1 {
		t.Fatalf("renewal of a missing key: %d, %v", gen, err)
	}
	if hasProblem(a, "folder-key-missing") {
		t.Fatal("still said to have no key")
	}
}

func problemsOf(n *tnode, kind string) []Problem {
	var out []Problem
	for _, p := range n.Status().Problems {
		if p.Kind == kind {
			out = append(out, p)
		}
	}
	return out
}

// TestRenewalSettledAfterAPowerCut: the power goes out between the key that a
// renewal saves and the state file, which still asks for it.
func TestRenewalSettledAfterAPowerCut(t *testing.T) {
	a := newTestNode(t, "alpha")
	if err := a.AddFolder(config.Folder{ID: "f", Path: a.folder}); err != nil {
		t.Fatal(err)
	}
	gone := identity.DeviceID{9}
	a.keysMu.Lock()
	a.folderKeys["f"].hold(gone, a.folderKeys["f"].current())
	a.keysMu.Unlock()
	a.needKeyRotation(gone, "gone", a.keysKnownTo(gone))
	before, err := os.ReadFile(a.statePath())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.RotateKey("f"); err != nil {
		t.Fatal(err)
	}
	a.Stop()
	if err := os.WriteFile(a.statePath(), before, 0o600); err != nil {
		t.Fatal(err)
	}
	if again := startAgain(t, a); hasProblem(again, "key-rotation-needed") {
		t.Fatal("the renewal is asked for a second time")
	}
}
