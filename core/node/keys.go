package node

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"time"

	"hlekkr/core/identity"
	"hlekkr/core/model"
	"hlekkr/core/protocol/pb"
)

// Folder keys (docs/CRYPTO.md §6.1): created with a folder, sent to trusted
// devices only, stored as a secret.

const folderKeysSecret = "folder-keys"

type folderKey struct {
	Current uint32            `json:"current"`
	Keys    map[string][]byte `json:"keys"` // generation -> key
}

type storedKeys struct {
	Version int                   `json:"version"`
	Folders map[string]*folderKey `json:"folders"`
}

func (n *Node) loadFolderKeys() error {
	b, err := n.opts.Secrets.Load(folderKeysSecret)
	if errors.Is(err, identity.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	var s storedKeys
	if err := json.Unmarshal(b, &s); err != nil {
		return fmt.Errorf("folder keys: %w", err)
	}
	if s.Folders != nil {
		n.folderKeys = s.Folders
	}
	return nil
}

// saveFolderKeys is called with keysMu held.
func (n *Node) saveFolderKeys() error {
	b, err := json.Marshal(storedKeys{Version: 1, Folders: n.folderKeys})
	if err != nil {
		return err
	}
	return n.opts.Secrets.Save(folderKeysSecret, b)
}

func randomKey() ([]byte, error) {
	k := make([]byte, 32)
	_, err := rand.Read(k)
	return k, err
}

// ensureFolderKey creates generation 1 of a folder's key, unless the folder
// is accepted from a peer's proposal: it then waits for the peer's key.
func (n *Node) ensureFolderKey(folder string, offered bool) error {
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
	n.folderKeys[folder] = &folderKey{Current: 1, Keys: map[string][]byte{"1": k}}
	return n.saveFolderKeys()
}

// keysFor returns the keys of a folder to send to a device: all
// generations, to trusted devices only.
func (n *Node) keysFor(to identity.DeviceID, folder string) ([]*pb.FolderKey, uint32) {
	if d, ok := n.model.Device(to); !ok || d.Trust != model.Trusted {
		return nil, 0
	}
	n.keysMu.Lock()
	defer n.keysMu.Unlock()
	fk := n.folderKeys[folder]
	if fk == nil {
		return nil, 0
	}
	var out []*pb.FolderKey
	for _, g := range slices.Sorted(maps.Keys(fk.Keys)) {
		gen, err := strconv.ParseUint(g, 10, 32)
		if err != nil {
			continue
		}
		out = append(out, &pb.FolderKey{Generation: uint32(gen), Key: bytes.Clone(fk.Keys[g])})
	}
	return out, fk.Current
}

// receiveFolderKeys merges keys sent by a peer for a folder configured here.
func (n *Node) receiveFolderKeys(from identity.DeviceID, folder string, keys []*pb.FolderKey, current uint32) {
	if d, ok := n.model.Device(from); !ok || d.Trust != model.Trusted {
		n.publish(model.Event{Type: "folder-key-rejected", Folder: folder, Device: from.String(),
			Message: "folder key sent by an untrusted device ignored"})
		return
	}
	n.keysMu.Lock()
	fk := n.folderKeys[folder]
	if fk == nil {
		fk = &folderKey{Keys: map[string][]byte{}}
		n.folderKeys[folder] = fk
	}
	changed, conflict := false, false
	for _, k := range keys {
		if k.Generation == 0 || len(k.Key) != 32 {
			continue
		}
		g := strconv.FormatUint(uint64(k.Generation), 10)
		old, ok := fk.Keys[g]
		switch {
		case !ok:
			fk.Keys[g] = bytes.Clone(k.Key)
			changed = true
		case !bytes.Equal(old, k.Key):
			// Both devices created the folder before exchanging keys: keep
			// the smaller key so that the whole group converges.
			conflict = true
			if bytes.Compare(k.Key, old) < 0 {
				fk.Keys[g] = bytes.Clone(k.Key)
				changed = true
			}
		}
		if _, ok := fk.Keys[g]; ok && k.Generation > fk.Current && k.Generation <= current {
			fk.Current = k.Generation
			changed = true
		}
	}
	var err error
	if changed {
		err = n.saveFolderKeys()
	}
	n.keysMu.Unlock()
	if err != nil {
		n.log.Error("save folder keys", "folder", folder, "err", err)
	}
	if conflict {
		n.publish(model.Event{Type: "folder-key-conflict", Folder: folder, Device: from.String(),
			Message: "two keys for the same generation: the smaller one is kept"})
	}
	if changed {
		n.settleRotation(folder)
		n.publish(model.Event{Type: "folder-key-received", Folder: folder, Device: from.String(),
			Message: fmt.Sprintf("generation %d", current)})
		n.model.ResendClusterConfig()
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
		return fk.Current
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

// RotateKey creates a new generation of a folder's key and distributes it to
// the trusted devices (docs/CRYPTO.md §6.6; re-sending to untrusted nodes
// comes with them, in phase 4).
func (n *Node) RotateKey(folder string) (uint32, error) {
	if _, err := n.runner(folder); err != nil {
		return 0, err
	}
	k, err := randomKey()
	if err != nil {
		return 0, err
	}
	n.keysMu.Lock()
	fk := n.folderKeys[folder]
	if fk == nil {
		fk = &folderKey{Keys: map[string][]byte{}}
		n.folderKeys[folder] = fk
	}
	gen := fk.Current + 1
	for {
		if _, used := fk.Keys[strconv.FormatUint(uint64(gen), 10)]; !used {
			break
		}
		gen++
	}
	fk.Keys[strconv.FormatUint(uint64(gen), 10)] = k
	fk.Current = gen
	err = n.saveFolderKeys()
	n.keysMu.Unlock()
	if err != nil {
		return 0, err
	}
	n.settleRotation(folder)
	n.model.ResendClusterConfig()
	n.publish(model.Event{Type: "key-rotated", Folder: folder, Message: fmt.Sprintf("generation %d", gen)})
	return gen, nil
}
