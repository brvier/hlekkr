package sim

import (
	"bytes"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"
	"time"

	"google.golang.org/protobuf/proto"

	"hlekkr/core/engine"
	"hlekkr/core/fsys"
	"hlekkr/core/identity"
	"hlekkr/core/index"
	"hlekkr/core/model"
	"hlekkr/core/protocol/pb"
	"hlekkr/core/vault"
)

// Key renewals around an untrusted node (docs/CRYPTO.md §6.6). Every device
// has the folder keys it made or was given; it renews them at any time, the
// others at the same time perhaps, and keys only travel over a direct link.
// Devices are lost for ever, others come that have nothing but the keys. The
// node forgets old keys as it is asked to: what it holds must never be less
// than it was, and at the end a new device gets all of it back.

// KeyOptions configure such a scenario.
type KeyOptions struct {
	// Apart is the percentage of trusted devices that only meet through the
	// node: they never receive each other's keys.
	Apart int
	// Before is the number of trusted devices that speak like version
	// 0.14.4, BeforeNode says that the node does, until the end.
	Before     int
	BeforeNode bool
	// Restore has devices come during the scenario with the keys of a
	// recovery sheet, known to the node alone.
	Restore bool
}

// keyed is what a device has in such a scenario.
type keyed struct {
	// keys are the folder keys the device knows; nil in a scenario with a
	// single key, that everyone has.
	keys []*vault.Key
	// old: speaks like version 0.14.4.
	old bool
	// restored: known to the untrusted node alone.
	restored bool
	// lost for ever, with everything it held.
	lost bool
}

// renewals is the state of the scenario.
type renewals struct {
	made []*vault.Key // every key ever made
	// sheets are the keys a device had when it made a recovery sheet.
	sheets [][]*vault.Key
	// held is what the node held at the last look, by file ID.
	held map[string]heldEntry
	// purged counts the entries the node forgot at the request of a device.
	purged int
}

func (r *renewals) init(k *vault.Key) {
	r.made = []*vault.Key{k}
	r.sheets = [][]*vault.Key{{k}}
	r.held = map[string]heldEntry{}
}

func (n *Node) keyring(folder string) *vault.Keyring {
	if n.keys == nil {
		return n.c.keyring(folder)
	}
	return vault.NewKeyring(folder, n.keys)
}

// knows reports whether two devices were introduced to each other.
func (n *Node) knows(o *Node) bool {
	return n.untrusted || o.untrusted || (!n.restored && !o.restored)
}

func (n *Node) keysFor(to identity.DeviceID, _ string) ([]*pb.FolderKey, uint32) {
	if n.keys == nil || n.c.vaultNode().id == to {
		return nil, 0
	}
	var out []*pb.FolderKey
	for _, k := range n.keys {
		out = append(out, &pb.FolderKey{Generation: k.Generation, Key: k.Raw()})
	}
	return out, n.keyring("shared").Current().Generation
}

func (n *Node) receiveKeys(_ identity.DeviceID, folder string, keys []*pb.FolderKey, _ uint32) {
	added := false
	for _, k := range keys {
		vk, err := vault.NewKey(folder, k.Generation, k.Key)
		if err != nil || slices.ContainsFunc(n.keys, func(o *vault.Key) bool { return bytes.Equal(o.ID, vk.ID) }) {
			continue
		}
		n.keys, added = append(slices.Clone(n.keys), vk), true
	}
	if added {
		n.c.logf("%s: received keys, now %s", n.name, keyNames(n.keys))
		n.model.ResendClusterConfig()
		n.model.KeysChanged(folder)
	}
}

func keyName(k *vault.Key) string { return fmt.Sprintf("%d:%.2x", k.Generation, k.ID) }

func keyNames(keys []*vault.Key) string {
	var out []string
	for _, k := range keys {
		out = append(out, keyName(k))
	}
	return strings.Join(out, " ")
}

// renew makes a new key on a device, as the daemon's RotateKey does.
func (c *Cluster) renew(n *Node) error {
	raw := make([]byte, vault.KeySize)
	for i := range raw {
		raw[i] = byte(c.rng.IntN(256))
	}
	k, err := vault.NewKey("shared", n.keyring("shared").Current().Generation+1, raw)
	if err != nil {
		return err
	}
	n.keys = append(slices.Clone(n.keys), k)
	c.made = append(c.made, k)
	c.logf("%s: RENEWS the key: %s", n.name, keyName(k))
	n.model.ResendClusterConfig()
	n.model.KeysChanged("shared")
	return nil
}

// asBefore removes what version 0.14.4 does not send.
func asBefore(m *pb.Message) *pb.Message {
	m = proto.Clone(m).(*pb.Message)
	for _, f := range m.GetClusterConfig().GetFolders() {
		f.MaxSequence = nil
	}
	if u := m.GetIndexUpdate(); u != nil {
		u.PrevSequence = nil
	}
	if u := m.GetSealedIndexUpdate(); u != nil {
		u.PrevSequence = nil
	}
	if p := m.GetVaultPurge(); p != nil {
		p.ForgetKeyIds, p.MaxSequence, p.IndexId = nil, 0, nil
	}
	return m
}

func (c *Cluster) vaultNode() *Node {
	for _, n := range c.nodes {
		if n.untrusted {
			return n
		}
	}
	return nil
}

// alive lists the trusted devices that are not lost.
func (c *Cluster) alive() []*Node {
	return slices.DeleteFunc(c.trusted(), func(n *Node) bool { return n.lost })
}

// lose removes a device for ever, in the middle of what it does.
func (c *Cluster) lose(n *Node) {
	c.logf("%s: LOST for ever", n.name)
	n.lost = true
	n.abandon()
	for _, l := range c.links {
		if l.a == n.idx || l.b == n.idx {
			c.disconnect(l)
			l.forbidden = true
		}
	}
}

// restoreFrom adds a new, empty device that has only these keys, linked to
// the node alone.
func (c *Cluster) restoreFrom(keys []*vault.Key) (*Node, error) {
	n := c.addNode(fmt.Sprintf("r%d", len(c.nodes)))
	n.keys, n.restored = slices.Clone(keys), true
	c.logf("%s: NEW device, with keys %s", n.name, keyNames(n.keys))
	if err := n.start(); err != nil {
		return nil, err
	}
	v := c.vaultNode()
	v.model.SetDevice(model.Device{ID: n.id, Name: n.name, Trust: model.Trusted})
	v.model.AddVault(model.FolderSpec{Engine: engine.Config{ID: "shared"}, Devices: v.sharing()}, v.vf)
	l := &link{a: v.idx, b: n.idx}
	c.links = append(c.links, l)
	c.connect(l)
	return n, nil
}

// keyStep does one random thing, sometimes with the keys.
func (c *Cluster) keyStep(opts *KeyOptions) error {
	if l, dir := c.purgeUnderway(); l != nil && c.rng.IntN(2) == 0 {
		return c.purgeAndDie(l, dir)
	}
	alive := c.alive()
	n := alive[c.rng.IntN(len(alive))]
	switch r := c.rng.IntN(1000); {
	case r < 25:
		return c.renew(n)
	case r < 45:
		c.sheets = append(c.sheets, slices.Clone(n.keys))
		c.logf("%s: makes a recovery sheet: %s", n.name, keyNames(n.keys))
	case r < 55 && len(alive) > 1:
		c.lose(n)
	case r < 70 && opts.Restore && len(c.nodes) < 9:
		_, err := c.restoreFrom(c.sheets[c.rng.IntN(len(c.sheets))])
		return err
	case r < 75:
		return c.week()
	case r < 175:
		return c.meetNode(n)
	default:
		return c.step()
	}
	return nil
}

// meetNode has a device and the node exchange for a while, long enough for
// the device to have a key forgotten, most of the time.
func (c *Cluster) meetNode(n *Node) error {
	v := c.vaultNode()
	i := slices.IndexFunc(c.links, func(l *link) bool {
		return (l.a == v.idx && l.b == n.idx) || (l.b == v.idx && l.a == n.idx)
	})
	l := c.links[i]
	c.connect(l)
	for range 1 + c.rng.IntN(6) {
		if err := c.work(n, "scan", 0); err != nil {
			return err
		}
		for _, o := range []*Node{n, v} {
			if err := c.work(o, "pull", 0); err != nil {
				return err
			}
			if u, _ := c.purgeUnderway(); u != nil {
				return nil // to be cut short, perhaps
			}
			for dir := range 2 {
				if _, err := c.deliver(l, dir, 1<<30); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// purgeUnderway returns the link that carries a purge request to the node, if
// there is one.
func (c *Cluster) purgeUnderway() (l *link, dir int) {
	v := c.vaultNode()
	for _, l := range c.links {
		for dir, to := range []int{l.b, l.a} {
			if l.up && to == v.idx && slices.ContainsFunc(l.queue[dir], func(m *pb.Message) bool { return m.GetVaultPurge() != nil }) {
				return l, dir
			}
		}
	}
	return nil, 0
}

// purgeAndDie has the node stop while it does what a link asks of it.
func (c *Cluster) purgeAndDie(l *link, dir int) error {
	v := c.vaultNode()
	after := 1 + c.rng.IntN(3)
	v.mfs.CrashAfter(after)
	crashed, err := func() (crashed bool, err error) {
		defer func() {
			if r := recover(); r == fsys.ErrCrash {
				crashed = true
			} else if r != nil {
				panic(r)
			}
		}()
		_, err = c.deliver(l, dir, 1<<30)
		return false, err
	}()
	v.mfs.CrashAfter(0)
	if err != nil || !crashed {
		return err
	}
	c.logf("v: CRASH during a purge (after %d fs ops)", after)
	return c.crash(v)
}

// week lets the keys that were replaced by now expire. The clean-ups of every
// device move the clock that they are counted by, a day at most each.
func (c *Cluster) week() error {
	c.logf("a week passes")
	for range model.SupersededKeyGrace/(24*time.Hour) + 1 {
		time.Sleep(24 * time.Hour)
		for _, n := range c.alive() {
			if n.away || n.unplugged != nil || n.task != nil {
				continue
			}
			if err := n.eng.CleanReserved(); err != nil && !c.tolerated(err, c.calm) {
				return err
			}
		}
	}
	return c.collect()
}

// collect has the node delete what it has no use for, as it does every hour
// and when it starts.
func (c *Cluster) collect() error {
	_, err := c.vaultNode().store.GC(c.now(), 30*24*time.Hour)
	return err
}

// ---------------------------------------------------------------- what the node holds

// heldEntry is an entry of the node, opened.
type heldEntry struct {
	sequence uint64
	key      *vault.Key
	file     *pb.FileInfo
}

func (e heldEntry) String() string {
	return fmt.Sprintf("%s under %s: del=%v ver=%v content=%.3x", e.file.Name, keyName(e.key), e.file.Deleted, e.file.Version, engine.ContentDigest(e.file))
}

// standsFor reports whether an entry can be given for another one of the
// same path: it came after it, or is the same.
func (e heldEntry) standsFor(o heldEntry) bool {
	if e.file.Name != o.file.Name {
		return false
	}
	switch index.Compare(e.file.Version, o.file.Version) {
	case index.Greater:
		return true
	case index.Equal:
		return bytes.Equal(engine.ContentDigest(e.file), engine.ContentDigest(o.file))
	}
	return false
}

// look opens what the node holds now with every key ever made, and checks
// that each entry that is gone since the last look has another one in its
// place, for the same path, at least as recent.
func (c *Cluster) look() error {
	v := c.vaultNode()
	entries, err := v.store.LocalSince(0, 1<<30)
	if err != nil {
		return err
	}
	ring := vault.NewKeyring("shared", c.made)
	now := make(map[string]heldEntry, len(entries))
	byName := map[string][]heldEntry{}
	for _, sf := range entries {
		env := envelopeOf(sf)
		e, seen := c.held[string(env.FileId)]
		if !seen || e.sequence != sf.Sequence {
			o, err := ring.Unseal(sf)
			if err != nil {
				return fmt.Errorf("the node holds an entry that no key opens: %w", err)
			}
			e = heldEntry{sequence: sf.Sequence, key: o.Key, file: o.File}
		}
		now[string(env.FileId)] = e
		byName[e.file.Name] = append(byName[e.file.Name], e)
	}
	before := c.held
	c.held = now
	for _, fid := range slices.Sorted(maps.Keys(before)) {
		old := before[fid]
		e, still := now[fid]
		if still && e.sequence == old.sequence {
			continue
		}
		if !still {
			c.purged++
		}
		if !slices.ContainsFunc(byName[old.file.Name], func(e heldEntry) bool { return e.standsFor(old) }) {
			return fmt.Errorf("the node let go of the only copy of %v", old)
		}
	}
	return nil
}

// tellTampering fails if a device accuses the node, which follows the
// protocol from beginning to end.
func (c *Cluster) tellTampering() error {
	for _, n := range c.trusted() {
		if n.tampered > 0 {
			return fmt.Errorf("%s accuses an honest node of %d tamperings", n.name, n.tampered)
		}
	}
	return nil
}

// RunKeys executes a random scenario with key renewals, then loses every
// device at once, wherever they were, and restores a new one from the node
// with every key: what the node held must come back.
func (c *Cluster) RunKeys(steps int, opts *KeyOptions) error {
	v := c.vaultNode()
	v.old = opts.BeforeNode
	for _, n := range c.trusted()[:opts.Before] {
		n.old = true
	}
	for range steps {
		if err := c.keyStep(opts); err != nil {
			return err
		}
		if err := errors.Join(c.look(), c.tellTampering(), c.wrong()); err != nil {
			return err
		}
	}
	c.logf("=== every device is lost ===")
	c.calm = true
	for _, n := range c.alive() {
		c.lose(n)
	}
	if err := c.endTask(v); err != nil {
		return err
	}
	v.old = false // up to date in the end, like whoever restores
	want, err := c.expected()
	if err != nil {
		return err
	}
	n, err := c.restoreFrom(c.made)
	if err != nil {
		return err
	}
	if err := c.settleKeys(); err != nil {
		return err
	}
	return c.checkRestored(n, want)
}

// settleKeys lets the devices left exchange until nothing moves any more,
// what is only tried again after some time included.
func (c *Cluster) settleKeys() error {
	quiet := 0
	for range 400 {
		time.Sleep(time.Minute)
		busy := false
		for _, n := range c.nodes {
			if n.lost {
				continue
			}
			var sst engine.ScanStats
			if !n.untrusted {
				t, err := c.finish(n, "scan")
				if err != nil {
					return err
				}
				sst = t.scanned
			}
			t, err := c.finish(n, "pull")
			if err != nil {
				return err
			}
			pst := t.pulled
			moved, err := c.deliverAll()
			if err != nil {
				return err
			}
			// What a lost device alone can give stays needed for ever on the
			// node.
			busy = busy || sst.Changed+sst.Deleted+sst.Busy+pst.Applied+moved > 0 || (!n.untrusted && pst.Deferred+pst.Failed > 0)
		}
		if err := errors.Join(c.look(), c.tellTampering()); err != nil {
			return err
		}
		if quiet++; busy {
			quiet = 0
		}
		if quiet > 12 {
			return nil
		}
	}
	return errors.New("the devices left do not settle")
}

// expected lists the contents that whoever has every key must get back from
// the node: those of every version that no other one replaces, among what the
// node holds and what lost devices announced to it. It may still find the
// blocks of these on the new device, which has the same files.
func (c *Cluster) expected() (map[string][]string, error) {
	v := c.vaultNode()
	needs, err := v.store.Needs(nil, 1<<30)
	if err != nil {
		return nil, err
	}
	ring := vault.NewKeyring("shared", c.made)
	announced := map[string][]*pb.FileInfo{}
	for _, need := range needs {
		for _, cand := range need.Candidates {
			o, err := ring.Unseal(cand.File)
			if err != nil {
				return nil, fmt.Errorf("the node was told of an entry that no key opens: %w", err)
			}
			announced[o.File.Name] = append(announced[o.File.Name], o.File)
		}
	}
	held := map[string][]heldEntry{}
	for _, e := range c.held {
		held[e.file.Name] = append(held[e.file.Name], e)
	}
	out := map[string][]string{}
	for name, all := range held {
		var last []heldEntry
		for i, e := range all {
			after := func(fi *pb.FileInfo) bool { return index.Compare(fi.Version, e.file.Version) == index.Greater }
			if !slices.ContainsFunc(announced[name], after) &&
				!slices.ContainsFunc(all, func(o heldEntry) bool { return after(o.file) }) &&
				!slices.ContainsFunc(all[:i], func(o heldEntry) bool { return o.standsFor(e) }) {
				last = append(last, e)
			}
		}
		for i, e := range last {
			d := engine.ContentDigest(e.file)
			if d == nil || e.file.Type != pb.FileType_FILE {
				continue
			}
			// A version made from this content replaces it, though the two
			// were never compared (docs/DECISIONS.md D62).
			from := func(fi *pb.FileInfo) bool {
				return slices.ContainsFunc(fi.Ancestors, func(a []byte) bool { return bytes.Equal(a, d) })
			}
			made := slices.ContainsFunc(announced[name], from)
			for j, o := range last {
				made = made || (i != j && from(o.file))
			}
			if !made {
				out[string(d)] = append(out[string(d)], fmt.Sprint(e))
			}
		}
	}
	return out, nil
}

// contents lists the digests of the files of a device.
func (n *Node) contents() (map[string]bool, error) {
	out := map[string]bool{}
	err := n.db.LocalAll(func(fi *pb.FileInfo) error {
		if d := engine.ContentDigest(fi); d != nil {
			out[string(d)] = true
		}
		return nil
	})
	return out, err
}

// checkRestored verifies the device restored at the end, and what is left on
// the node.
func (c *Cluster) checkRestored(n *Node, want map[string][]string) error {
	var problems []string
	add := func(format string, args ...any) { problems = append(problems, fmt.Sprintf(format, args...)) }
	have, err := n.contents()
	if err != nil {
		return err
	}
	for d, from := range want {
		if !have[d] {
			add("%s was not given back what the node held: %s", n.name, strings.Join(from, "; "))
		}
	}
	if needs, err := n.db.Needs(); err != nil || len(needs) > 0 {
		add("%s still needs %+v (%v)", n.name, needs, err)
	}
	st, err := n.eng.Status()
	if err != nil || st.State == engine.StateError || len(st.Errors) > 0 {
		add("%s: folder state %s, errors %v (%v)", n.name, st.State, st.Errors, err)
	}
	for _, v := range n.gfs.Violations() {
		add("%s: unsafe filesystem operation: %s", n.name, v)
	}
	// Everything is under the last key, and the others are forgotten.
	cur := n.keyring("shared").Current()
	for _, fid := range slices.Sorted(maps.Keys(c.held)) {
		if e := c.held[fid]; !bytes.Equal(e.key.ID, cur.ID) {
			add("still on the node: %v", e)
		}
	}
	if vp := n.model.VaultPeers("shared")[0]; vp.Unreadable+vp.PurgeBlocked+vp.Tampered != 0 || vp.KeyRetired {
		add("%s sees the node as %+v", n.name, vp)
	}
	if err := c.checkBlocks(add); err != nil {
		return err
	}
	if len(problems) > 0 {
		slices.Sort(problems)
		if len(problems) > 20 {
			problems = append(problems[:20], fmt.Sprintf("... and %d more", len(problems)-20))
		}
		return errors.New(strings.Join(problems, "\n"))
	}

	// The last key alone opens all of it: a sheet made now is enough.
	tree := n.live()
	c.lose(n)
	o, err := c.restoreFrom([]*vault.Key{cur})
	if err != nil {
		return err
	}
	if err := c.settleKeys(); err != nil {
		return err
	}
	if !maps.Equal(o.live(), tree) {
		return fmt.Errorf("restored with the last key alone: %d entries, want %d", len(o.live()), len(tree))
	}
	return nil
}

// checkBlocks verifies that every block an entry needs is on the node's
// disk, and that no file is left there that the node does not know of: it
// would stay readable with a key that was forgotten.
func (c *Cluster) checkBlocks(add func(string, ...any)) error {
	if err := c.collect(); err != nil {
		return err
	}
	v := c.vaultNode()
	files := map[string]bool{}
	for name, e := range v.mfs.Snapshot("") {
		if !e.Dir && strings.HasPrefix(name, "blocks/") {
			files[path.Base(name)] = true
		}
	}
	used := map[string]bool{}
	entries, _ := v.store.LocalSince(0, 1<<30)
	for _, sf := range entries {
		for _, b := range envelopeOf(sf).Blocks {
			used[fmt.Sprintf("%x", b.Id)] = true
		}
	}
	for f := range used {
		if !files[f] {
			add("the node lacks a block of an entry it holds")
		}
	}
	for f := range files {
		id, _ := hex.DecodeString(f)
		if known, err := v.store.HasBlock(id); err != nil || !known {
			add("the node keeps a block it has no record of (%v)", err)
		}
	}
	return nil
}
