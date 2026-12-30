package node

import (
	"bytes"
	"cmp"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strconv"
	"time"

	"hlekkr/core/config"
	"hlekkr/core/engine"
	"hlekkr/core/identity"
	"hlekkr/core/model"
	"hlekkr/core/protocol/pb"
	"hlekkr/core/vault"
)

// Folder keys (docs/CRYPTO.md §6.1): created with a folder, sent to trusted
// devices only, stored as a secret. Every key received is kept: two devices
// that created a folder before exchanging keys hold two keys of generation
// 1, and entries sealed with either stay readable (docs/DECISIONS.md D11).
// The current key, used for sealing, is the one of the highest generation,
// then the smallest.

const folderKeysSecret = "folder-keys"

const (
	// maxFolderKeys bounds the keys of a folder in a message: those sent, the
	// most recent ones, and those taken that were not known.
	maxFolderKeys = 500
	// maxKeyGap is how far the generation of a key sent by another device may
	// be above the highest one known: a renewal adds one.
	maxKeyGap = 1000
)

type storedKey struct {
	Generation uint32 `json:"generation"`
	Key        []byte `json:"key"`
}

type folderKey struct {
	Keys []storedKey `json:"keys"`
	// Holders: the devices that keys were exchanged with, and the highest
	// generation each one has (docs/CRYPTO.md §6.6). A version up to 0.14.4
	// does not have it.
	Holders map[string]uint32 `json:"holders,omitempty"`
	// Unused: what a removed folder left under this ID and that is not a key of
	// the one a recovery sheet brought since (docs/CRYPTO.md §6.1). It is only
	// kept: nothing reads it. There is none without a key in Keys.
	Unused []storedKey `json:"unused,omitempty"`
}

// current returns the current generation (0 if none).
func (fk *folderKey) current() uint32 {
	if fk == nil {
		return 0
	}
	var g uint32
	for _, k := range fk.Keys {
		g = max(g, k.Generation)
	}
	return g
}

func (fk *folderKey) has(gen uint32, key []byte) bool {
	return slices.ContainsFunc(fk.Keys, func(k storedKey) bool { return k.Generation == gen && bytes.Equal(k.Key, key) })
}

// add adds a key, unless it is there already or is not one.
func (fk *folderKey) add(gen uint32, key []byte) bool {
	if gen == 0 || len(key) != vault.KeySize || fk.has(gen, key) {
		return false
	}
	fk.Keys = append(fk.Keys, storedKey{Generation: gen, Key: bytes.Clone(key)})
	sortKeys(fk)
	return true
}

// take adds the keys that another device sent, within the bounds above.
// conflict: a key of the same generation was there already; refused: a
// generation too far ahead, 0 if there is none.
func (fk *folderKey) take(keys []*pb.FolderKey) (added, conflict bool, refused uint32) {
	keys = slices.Clone(keys)
	slices.SortFunc(keys, func(a, b *pb.FolderKey) int { return cmp.Compare(a.Generation, b.Generation) })
	most := len(fk.Keys) + maxFolderKeys
	for _, k := range keys {
		if cur := fk.current(); k.Generation > cur && k.Generation-cur > maxKeyGap {
			return added, conflict, k.Generation
		}
		twice := slices.ContainsFunc(fk.Keys, func(s storedKey) bool { return s.Generation == k.Generation })
		if len(fk.Keys) < most && fk.add(k.Generation, k.Key) {
			added, conflict = true, conflict || twice
		}
	}
	return added, conflict, 0
}

// hold notes that a device has the keys up to a generation. It reports whether
// that was not known.
func (fk *folderKey) hold(dev identity.DeviceID, gen uint32) bool {
	id := dev.String()
	if gen <= fk.Holders[id] {
		return false
	}
	if fk.Holders == nil {
		fk.Holders = map[string]uint32{}
	}
	fk.Holders[id] = gen
	return true
}

// leaveOut makes unused, of the keys that a removed folder left here, those that
// are not of the folder that a sheet brings under the same ID: all of them when
// none is on the sheet, otherwise the ones that only another copy of it gave
// (miscopied). another: they were those of another folder.
func (fk *folderKey) leaveOut(f *pb.SheetFolder, miscopied [][]byte) (another bool) {
	onSheet := func(k storedKey) bool {
		return slices.ContainsFunc(f.Keys, func(s *pb.FolderKey) bool { return s.Generation == k.Generation && bytes.Equal(s.Key, k.Key) })
	}
	if another = len(fk.Keys) > 0 && !slices.ContainsFunc(fk.Keys, onSheet); another {
		fk.Holders = nil // nobody was given a key of this one
	}
	out := func(k storedKey) bool {
		key, err := vault.NewKey(f.Id, k.Generation, k.Key)
		return another || err == nil && slices.ContainsFunc(miscopied, func(id []byte) bool { return bytes.Equal(id, key.ID) })
	}
	for _, k := range fk.Keys {
		if out(k) {
			fk.Unused = append(fk.Unused, k)
		}
	}
	fk.Keys = slices.DeleteFunc(fk.Keys, out)
	fk.Unused = slices.DeleteFunc(fk.Unused, onSheet)
	return another
}

func (fk *folderKey) list() []*pb.FolderKey {
	if fk == nil {
		return nil
	}
	var out []*pb.FolderKey
	for _, k := range fk.Keys {
		out = append(out, &pb.FolderKey{Generation: k.Generation, Key: bytes.Clone(k.Key)})
	}
	return out
}

type storedKeys struct {
	Version int                   `json:"version"`
	Folders map[string]*folderKey `json:"folders"`
}

// storedKeysV1 is the first format: one key per generation.
type storedKeysV1 struct {
	Folders map[string]struct {
		Keys map[string][]byte `json:"keys"`
	} `json:"folders"`
}

func (n *Node) loadFolderKeys() error {
	b, err := identity.LoadWithRepair(n.opts.Secrets, folderKeysSecret)
	if errors.Is(err, identity.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	var head struct {
		Version int `json:"version"`
	}
	if err := json.Unmarshal(b, &head); err != nil {
		return fmt.Errorf("folder keys: %w", err)
	}
	switch head.Version {
	case 1:
		var v1 storedKeysV1
		if err := json.Unmarshal(b, &v1); err != nil {
			return fmt.Errorf("folder keys: %w", err)
		}
		for folder, f := range v1.Folders {
			fk := &folderKey{}
			for g, k := range f.Keys {
				if gen, err := strconv.ParseUint(g, 10, 32); err == nil && gen > 0 {
					fk.Keys = append(fk.Keys, storedKey{Generation: uint32(gen), Key: k})
				}
			}
			sortKeys(fk)
			n.folderKeys[folder] = fk
		}
		n.keysMu.Lock()
		defer n.keysMu.Unlock()
		return n.saveFolderKeys()
	case 2:
		var s storedKeys
		if err := json.Unmarshal(b, &s); err != nil {
			return fmt.Errorf("folder keys: %w", err)
		}
		if s.Folders != nil {
			n.folderKeys = s.Folders
		}
		return nil
	}
	return fmt.Errorf("folder keys: unknown format %d", head.Version)
}

func sortKeys(fk *folderKey) {
	slices.SortFunc(fk.Keys, func(a, b storedKey) int {
		return cmp.Or(cmp.Compare(a.Generation, b.Generation), bytes.Compare(a.Key, b.Key))
	})
}

// changeKeys changes what is stored of the keys of a folder. The change holds
// only once it is saved: a key that a restart would lose must neither seal nor
// leave this device. change reports whether there is anything to save. Called
// with keysMu held.
func (n *Node) changeKeys(folder string, change func(fk *folderKey) bool) error {
	old, fk := n.folderKeys[folder], &folderKey{}
	if old != nil {
		fk.Keys, fk.Holders, fk.Unused = slices.Clone(old.Keys), maps.Clone(old.Holders), slices.Clone(old.Unused)
	}
	if !change(fk) {
		return nil
	}
	n.folderKeys[folder] = fk
	err := n.saveFolderKeys()
	if err != nil {
		if n.folderKeys[folder] = old; old == nil {
			delete(n.folderKeys, folder)
		}
	}
	return err
}

// saveFolderKeys is called with keysMu held. It also drops the cached
// keyrings.
func (n *Node) saveFolderKeys() error {
	n.secretsMu.Lock()
	defer n.secretsMu.Unlock()
	if n.stopping.Load() {
		return errNodeStopped
	}
	clear(n.keyrings)
	b, err := json.Marshal(storedKeys{Version: 2, Folders: n.folderKeys})
	if err != nil {
		return err
	}
	if n.stopping.Load() {
		return errNodeStopped
	}
	return n.opts.Secrets.Save(folderKeysSecret, b)
}

func randomKey() ([]byte, error) {
	k := make([]byte, vault.KeySize)
	_, err := rand.Read(k)
	return k, err
}

// ensureFolderKey creates generation 1 of a folder's key, unless a peer may
// have made one already, as when it proposes the folder: it is then awaited.
func (n *Node) ensureFolderKey(folder string, awaited bool) error {
	if n.stopping.Load() {
		return errNodeStopped
	}
	n.keysMu.Lock()
	defer n.keysMu.Unlock()
	if awaited || n.folderKeys[folder].current() > 0 {
		return nil
	}
	k, err := randomKey()
	if err != nil {
		return err
	}
	return n.changeKeys(folder, func(fk *folderKey) bool { return fk.add(1, k) })
}

// completeKeys completes, at startup, what is stored of the keys. It makes the
// key of the folders that have none and that no trusted device can give one
// to: an untrusted node would never get anything of them. And it notes who
// holds the keys that a version up to 0.14.4 stored.
func (n *Node) completeKeys() {
	shared := map[string][]model.Device{}
	for _, f := range n.Config().Folders {
		if f.Type == engine.Vault.String() {
			continue
		}
		trusted, _ := n.sharedWith(f)
		if err := n.ensureFolderKey(f.ID, len(trusted) > 0); err != nil {
			n.log.Error("folder key", "folder", f.ID, "err", err)
		}
		n.settleRotation(f.ID) // the power may have gone out right after a renewal
		shared[f.ID] = trusted
	}
	n.keysMu.Lock()
	defer n.keysMu.Unlock()
	noted := false
	for folder, trusted := range shared {
		if fk := n.folderKeys[folder]; fk != nil && fk.Holders == nil {
			for _, d := range trusted {
				noted = fk.hold(d.ID, fk.current()) || noted
			}
		}
	}
	if noted {
		n.saveHolders()
	}
}

// saveHolders saves the keys after a note of who holds them (keysMu held). A
// failure takes no key away: the note stays in memory, for the next change to
// save it.
func (n *Node) saveHolders() {
	if err := n.saveFolderKeys(); err != nil {
		n.log.Warn("save who holds the folder keys", "err", err)
	}
}

// sharedWith tells apart the trusted devices and the untrusted nodes that a
// folder is shared with.
func (n *Node) sharedWith(f config.Folder) (trusted, nodes []model.Device) {
	for _, s := range f.Devices {
		id, err := identity.ParseDeviceID(s)
		if err != nil {
			continue
		}
		switch d, ok := n.model.Device(id); {
		case !ok:
		case d.Trust == model.Trusted:
			trusted = append(trusted, d)
		default:
			nodes = append(nodes, d)
		}
	}
	return trusted, nodes
}

// keyProblems lists the keys that this device lacks: those it could not save,
// and those without which an untrusted node gets nothing.
func (n *Node) keyProblems(cfg *config.Config) []Problem {
	unsaved := map[string]keysAside{}
	n.keysMu.Lock()
	for _, a := range n.keysAside {
		unsaved[a.folder] = a
	}
	n.keysMu.Unlock()
	var out []Problem
	for _, f := range cfg.Folders {
		if a, ok := unsaved[f.ID]; ok {
			out = append(out, Problem{Level: StateWarning, Kind: "folder-key-missing", Folder: f.ID, Device: a.from.String(),
				Message: fmt.Sprintf("the key of this folder sent by %s cannot be saved, and is not used until it is: %v", n.deviceName(a.from), a.err)})
			continue
		}
		if f.Type == engine.Vault.String() || n.FolderKeyGeneration(f.ID) > 0 {
			continue
		}
		if _, nodes := n.sharedWith(f); len(nodes) > 0 {
			out = append(out, Problem{Level: StateWarning, Kind: "folder-key-missing", Folder: f.ID, Action: "rotate-key",
				Message: fmt.Sprintf("this folder has no key yet, and %s gets nothing of it: a trusted device that has the key gives it when it connects; if none has it, renew the key", nodes[0].Name)})
		}
	}
	return out
}

// importFolderKeys takes the keys that a recovery sheet gives for a folder. Those
// that the device already has under this ID stay with them, if they are of the
// same folder (folderKey.leaveOut).
func (n *Node) importFolderKeys(f *pb.SheetFolder, miscopied [][]byte) error {
	_, here := n.Config().Folder(f.Id)
	another, added := false, false
	n.keysMu.Lock()
	err := n.changeKeys(f.Id, func(fk *folderKey) bool {
		had := len(fk.Keys)
		if !here {
			another = fk.leaveOut(f, miscopied)
		}
		left := len(fk.Keys) < had
		for _, k := range f.Keys {
			added = fk.add(k.Generation, k.Key) || added
		}
		return left || added
	})
	n.keysMu.Unlock()
	if err != nil {
		return err
	}
	if another {
		// What a revoked device knew was the key of the other folder.
		n.mu.Lock()
		delete(n.keyRotation, f.Id)
		n.mu.Unlock()
		n.saveState()
	}
	if added {
		n.keysAdded(f.Id)
	}
	return nil
}

// keysAdded does what a key that this device did not have calls for, whether it
// was made here, received or read on a sheet: a renewal that was waited for is
// done, the trusted devices get the key, and the untrusted nodes are read again,
// and sent everything again if it is the current one (docs/CRYPTO.md §6.6).
func (n *Node) keysAdded(folder string) {
	n.settleRotation(folder)
	n.model.ResendClusterConfig()
	n.model.KeysChanged(folder)
}

// folderKeysPB returns every key of a folder (nil if none).
func (n *Node) folderKeysPB(folder string) []*pb.FolderKey {
	n.keysMu.Lock()
	defer n.keysMu.Unlock()
	return n.folderKeys[folder].list()
}

// keysFor returns the keys of a folder to send to a device, and notes that it
// has them: the most recent ones, to trusted devices only. One that is about to
// be removed gets none, even while it is still in the configuration.
func (n *Node) keysFor(to identity.DeviceID, folder string) ([]*pb.FolderKey, uint32) {
	if d, ok := n.model.Device(to); !ok || d.Trust != model.Trusted || n.leaving(to) {
		return nil, 0
	}
	n.keysMu.Lock()
	defer n.keysMu.Unlock()
	fk := n.folderKeys[folder]
	keys, gen := fk.list(), fk.current()
	if gen > 0 && fk.hold(to, gen) {
		n.saveHolders()
	}
	return keys[max(0, len(keys)-maxFolderKeys):], gen
}

// keyring returns the vault keys of a folder (the model's Keyring hook).
func (n *Node) keyring(folder string) *vault.Keyring {
	n.keysMu.Lock()
	defer n.keysMu.Unlock()
	if r, ok := n.keyrings[folder]; ok {
		return r
	}
	var keys []*vault.Key
	if fk := n.folderKeys[folder]; fk != nil {
		for _, k := range fk.Keys {
			vk, err := vault.NewKey(folder, k.Generation, k.Key)
			if err != nil {
				n.log.Error("folder key", "folder", folder, "err", err)
				continue
			}
			keys = append(keys, vk)
		}
	}
	r := vault.NewKeyring(folder, keys)
	n.keyrings[folder] = r
	return r
}

// uselessKeys lists the keys of the folder of r that its current key replaced
// and under which no node may hold anything: nobody asks any more for a block
// by the ID that it has under one of those.
func (n *Node) uselessKeys(r *runner) (useless [][]byte, err error) {
	ring := n.keyring(r.cfg.ID)
	current := ring.Current()
	var nodes []identity.DeviceID
	for _, d := range n.devicesOf(r) {
		if d.Trust != model.Trusted {
			nodes = append(nodes, d.ID)
		}
	}
	for _, k := range ring.Keys() {
		held := k == current
		for i := 0; i < len(nodes) && !held; i++ {
			if held, err = r.db.NodeMayHold(nodes[i], k.ID, current.ID); err != nil {
				return nil, err
			}
		}
		if !held {
			useless = append(useless, k.ID)
		}
	}
	return useless, nil
}

// receiveFolderKeys merges keys sent by a peer for a folder configured here.
func (n *Node) receiveFolderKeys(from identity.DeviceID, folder string, keys []*pb.FolderKey, _ uint32) {
	if d, ok := n.model.Device(from); !ok || d.Trust != model.Trusted || n.leaving(from) {
		n.setAside(from, folder, nil, nil)
		n.publish(model.Event{Type: "folder-key-rejected", Folder: folder, Device: from.String(),
			Message: "folder key sent by an untrusted device ignored"})
		return
	}
	n.keysMu.Lock()
	var added, conflict bool
	var refused uint32
	err := n.changeKeys(folder, func(fk *folderKey) bool {
		if added, conflict, refused = fk.take(keys); added {
			fk.hold(from, fk.current())
		}
		return added
	})
	gen := n.folderKeys[folder].current()
	n.keysMu.Unlock()
	n.setAside(from, folder, keys, err)
	if refused > 0 {
		n.publish(model.Event{Type: "folder-key-rejected", Folder: folder, Device: from.String(),
			Message: fmt.Sprintf("folder key of generation %d ignored: the current one is %d", refused, gen)})
	}
	if err != nil {
		return
	}
	if conflict {
		n.publish(model.Event{Type: "folder-key-conflict", Folder: folder, Device: from.String(),
			Message: "two keys for the same generation: both are kept, the smaller one seals"})
	}
	if added {
		n.keysAdded(folder)
		n.publish(model.Event{Type: "folder-key-received", Folder: folder, Device: from.String(),
			Message: fmt.Sprintf("generation %d", gen)})
	}
}

// keysAside are keys that a device sent and that could not be saved.
type keysAside struct {
	from   identity.DeviceID
	folder string
	keys   []*pb.FolderKey
	err    error
}

// setAside keeps the last keys that a device sent for a folder when they could
// not be saved (err), and forgets the ones before.
func (n *Node) setAside(from identity.DeviceID, folder string, keys []*pb.FolderKey, err error) {
	n.keysMu.Lock()
	defer n.keysMu.Unlock()
	before := len(n.keysAside)
	n.keysAside = slices.DeleteFunc(n.keysAside, func(a keysAside) bool { return a.from == from && a.folder == folder })
	if err == nil {
		return
	}
	if len(n.keysAside) == before { // once, however many times it is tried
		n.log.Error("folder key received, but not saved", "folder", folder, "device", from.Short(), "err", err)
	}
	n.keysAside = append(n.keysAside, keysAside{from, folder, keys, err})
}

// retryKeys takes again the keys that could not be saved: the device that sent
// them only does it again at the next connection.
func (n *Node) retryKeys() {
	n.keysMu.Lock()
	aside := slices.Clone(n.keysAside)
	n.keysMu.Unlock()
	for _, a := range aside {
		n.receiveFolderKeys(a.from, a.folder, a.keys, 0)
	}
}

// settleRotation clears a pending key rotation once a newer generation
// exists.
func (n *Node) settleRotation(folder string) {
	gen := n.FolderKeyGeneration(folder)
	n.mu.Lock()
	r, ok := n.keyRotation[folder]
	if ok && gen > r.Generation {
		delete(n.keyRotation, folder)
	}
	n.mu.Unlock()
	if ok && gen > r.Generation {
		n.saveState()
	}
}

// FolderKeyGeneration returns the current key generation of a folder (0 if
// no key is known yet).
func (n *Node) FolderKeyGeneration(folder string) uint32 {
	n.keysMu.Lock()
	defer n.keysMu.Unlock()
	return n.folderKeys[folder].current()
}

type rotationNeed struct {
	Since  time.Time `json:"since"`
	Device string    `json:"device"`
	Name   string    `json:"name"`
	// Generation is the key generation the revoked device knew: any later
	// generation, made here or received, settles the need.
	Generation uint32 `json:"generation"`
}

// keysKnownTo returns the generation of the current key of the folders whose
// key a trusted device has: those shared with it, and those that were before.
func (n *Node) keysKnownTo(dev identity.DeviceID) map[string]uint32 {
	id := dev.String()
	known := map[string]uint32{}
	n.keysMu.Lock()
	for folder, fk := range n.folderKeys {
		if gen := fk.current(); gen > 0 && fk.Holders[id] >= gen {
			known[folder] = gen
		}
	}
	n.keysMu.Unlock()
	for _, f := range n.Config().Folders {
		if f.Type != engine.Vault.String() && slices.ContainsFunc(f.Devices, func(s string) bool { return namesDevice(s, dev) }) {
			known[f.ID] = n.FolderKeyGeneration(f.ID)
		}
	}
	return known
}

// currentKeys returns the generation of the current key of every folder that has
// one here: those that a device unknown here may have.
func (n *Node) currentKeys() map[string]uint32 {
	n.keysMu.Lock()
	defer n.keysMu.Unlock()
	keys := map[string]uint32{}
	for folder, fk := range n.folderKeys {
		if gen := fk.current(); gen > 0 {
			keys[folder] = gen
		}
	}
	return keys
}

// needKeyRotation records that a trusted device left the group with the folder
// keys given (keysKnownTo), except those that were renewed since (SPEC.md §14).
// It is called while the device is still in the configuration, so that an
// interruption loses none of them.
func (n *Node) needKeyRotation(dev identity.DeviceID, name string, knew map[string]uint32) {
	maps.DeleteFunc(knew, func(folder string, gen uint32) bool { return n.FolderKeyGeneration(folder) > gen })
	if len(knew) == 0 {
		return
	}
	n.mu.Lock()
	for folder, gen := range knew {
		if r, ok := n.keyRotation[folder]; !ok || r.Generation < gen {
			n.keyRotation[folder] = rotationNeed{Since: n.now(), Device: dev.String(), Name: name, Generation: gen}
		}
	}
	n.mu.Unlock()
	n.saveState()
	for _, folder := range slices.Sorted(maps.Keys(knew)) {
		n.publish(model.Event{Type: "key-rotation-needed", Folder: folder, Device: dev.String(),
			Message: "the folder key must be renewed: " + name + " knew it"})
		n.settleRotation(folder) // it may have been renewed meanwhile
	}
}

// RotateKey creates a new generation of a folder's key and distributes it:
// to trusted devices with the configuration, to untrusted nodes by sealing
// everything again (docs/CRYPTO.md §6.6).
func (n *Node) RotateKey(folder string) (uint32, error) {
	r, err := n.runner(folder)
	if err != nil {
		return 0, err
	}
	if r.vf != nil {
		return 0, errors.New("a vault holds no key")
	}
	k, err := randomKey()
	if err != nil {
		return 0, err
	}
	n.keysMu.Lock()
	gen := n.folderKeys[folder].current()
	if gen == math.MaxUint32 {
		n.keysMu.Unlock()
		return 0, errors.New("the key of this folder can no longer be renewed: a device gave it the last generation there is; remove the folder and add it again under another identifier")
	}
	gen++
	err = n.changeKeys(folder, func(fk *folderKey) bool { return fk.add(gen, k) })
	n.keysMu.Unlock()
	if err != nil {
		return 0, fmt.Errorf("%w: the new key could not be saved, the current one stays: %w", ErrInternal, err)
	}
	n.keysAdded(folder)
	n.publish(model.Event{Type: "key-rotated", Folder: folder, Message: fmt.Sprintf("generation %d", gen)})
	return gen, nil
}
