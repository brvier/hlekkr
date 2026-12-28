package node

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"time"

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

type storedKey struct {
	Generation uint32 `json:"generation"`
	Key        []byte `json:"key"`
}

type folderKey struct {
	Keys []storedKey `json:"keys"`
}

// current returns the current generation (0 if none).
func (fk *folderKey) current() uint32 {
	var g uint32
	for _, k := range fk.Keys {
		g = max(g, k.Generation)
	}
	return g
}

func (fk *folderKey) has(gen uint32, key []byte) bool {
	return slices.ContainsFunc(fk.Keys, func(k storedKey) bool { return k.Generation == gen && bytes.Equal(k.Key, key) })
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
		if a.Generation != b.Generation {
			return int(a.Generation) - int(b.Generation)
		}
		return bytes.Compare(a.Key, b.Key)
	})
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

// ensureFolderKey creates generation 1 of a folder's key, unless the folder
// is accepted from a peer's proposal: it then waits for the peer's key.
func (n *Node) ensureFolderKey(folder string, offered bool) error {
	if n.stopping.Load() {
		return errNodeStopped
	}
	n.keysMu.Lock()
	defer n.keysMu.Unlock()
	if fk := n.folderKeys[folder]; fk != nil && len(fk.Keys) > 0 {
		return nil
	}
	if offered {
		return nil
	}
	k, err := randomKey()
	if err != nil {
		return err
	}
	n.folderKeys[folder] = &folderKey{Keys: []storedKey{{Generation: 1, Key: k}}}
	return n.saveFolderKeys()
}

// importFolderKeys adds keys from a recovery sheet.
func (n *Node) importFolderKeys(folder string, keys []*pb.FolderKey) error {
	n.keysMu.Lock()
	fk := n.folderKeys[folder]
	if fk == nil {
		fk = &folderKey{}
		n.folderKeys[folder] = fk
	}
	for _, k := range keys {
		if k.Generation > 0 && len(k.Key) == vault.KeySize && !fk.has(k.Generation, k.Key) {
			fk.Keys = append(fk.Keys, storedKey{Generation: k.Generation, Key: bytes.Clone(k.Key)})
		}
	}
	sortKeys(fk)
	err := n.saveFolderKeys()
	n.keysMu.Unlock()
	return err
}

// folderKeysPB returns every key of a folder (nil if none).
func (n *Node) folderKeysPB(folder string) []*pb.FolderKey {
	n.keysMu.Lock()
	defer n.keysMu.Unlock()
	fk := n.folderKeys[folder]
	if fk == nil {
		return nil
	}
	var out []*pb.FolderKey
	for _, k := range fk.Keys {
		out = append(out, &pb.FolderKey{Generation: k.Generation, Key: bytes.Clone(k.Key)})
	}
	return out
}

// keysFor returns the keys of a folder to send to a device: all of them, to
// trusted devices only.
func (n *Node) keysFor(to identity.DeviceID, folder string) ([]*pb.FolderKey, uint32) {
	if d, ok := n.model.Device(to); !ok || d.Trust != model.Trusted {
		return nil, 0
	}
	keys := n.folderKeysPB(folder)
	return keys, n.FolderKeyGeneration(folder)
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

// receiveFolderKeys merges keys sent by a peer for a folder configured here.
func (n *Node) receiveFolderKeys(from identity.DeviceID, folder string, keys []*pb.FolderKey, _ uint32) {
	if d, ok := n.model.Device(from); !ok || d.Trust != model.Trusted {
		n.publish(model.Event{Type: "folder-key-rejected", Folder: folder, Device: from.String(),
			Message: "folder key sent by an untrusted device ignored"})
		return
	}
	n.keysMu.Lock()
	fk := n.folderKeys[folder]
	if fk == nil {
		fk = &folderKey{}
		n.folderKeys[folder] = fk
	}
	added, conflict := false, false
	for _, k := range keys {
		if k.Generation == 0 || len(k.Key) != vault.KeySize || fk.has(k.Generation, k.Key) {
			continue
		}
		if slices.ContainsFunc(fk.Keys, func(s storedKey) bool { return s.Generation == k.Generation }) {
			conflict = true
		}
		fk.Keys = append(fk.Keys, storedKey{Generation: k.Generation, Key: bytes.Clone(k.Key)})
		added = true
	}
	var err error
	if added {
		sortKeys(fk)
		err = n.saveFolderKeys()
	}
	gen := fk.current()
	n.keysMu.Unlock()
	if err != nil {
		n.log.Error("save folder keys", "folder", folder, "err", err)
	}
	if conflict {
		n.publish(model.Event{Type: "folder-key-conflict", Folder: folder, Device: from.String(),
			Message: "two keys for the same generation: both are kept, the smaller one seals"})
	}
	if added {
		n.settleRotation(folder)
		n.publish(model.Event{Type: "folder-key-received", Folder: folder, Device: from.String(),
			Message: fmt.Sprintf("generation %d", gen)})
		n.model.ResendClusterConfig()
		n.model.KeysChanged(folder)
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
	if fk := n.folderKeys[folder]; fk != nil {
		return fk.current()
	}
	return 0
}

type rotationNeed struct {
	Since  time.Time `json:"since"`
	Device string    `json:"device"`
	Name   string    `json:"name"`
	// Generation is the key generation the revoked device knew: any later
	// generation, made here or received, settles the need.
	Generation uint32 `json:"generation"`
}

// needKeyRotation records that a trusted device that knew a folder's key was
// revoked (SPEC.md §14).
func (n *Node) needKeyRotation(folder string, dev identity.DeviceID, name string) {
	gen := n.FolderKeyGeneration(folder)
	n.mu.Lock()
	if r, ok := n.keyRotation[folder]; !ok || r.Generation < gen {
		n.keyRotation[folder] = rotationNeed{Since: n.now(), Device: dev.String(), Name: name, Generation: gen}
	}
	n.mu.Unlock()
	n.saveState()
	n.publish(model.Event{Type: "key-rotation-needed", Folder: folder, Device: dev.String(),
		Message: "the folder key must be renewed: " + name + " knew it"})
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
	fk := n.folderKeys[folder]
	if fk == nil {
		fk = &folderKey{}
		n.folderKeys[folder] = fk
	}
	gen := fk.current() + 1
	fk.Keys = append(fk.Keys, storedKey{Generation: gen, Key: k})
	err = n.saveFolderKeys()
	n.keysMu.Unlock()
	if err != nil {
		return 0, err
	}
	n.settleRotation(folder)
	n.model.ResendClusterConfig()
	n.model.KeysChanged(folder)
	n.publish(model.Event{Type: "key-rotated", Folder: folder, Message: fmt.Sprintf("generation %d", gen)})
	return gen, nil
}
