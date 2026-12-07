package model

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"slices"
	"time"

	"google.golang.org/protobuf/proto"

	"hlekkr/core/engine"
	"hlekkr/core/identity"
	"hlekkr/core/index"
	"hlekkr/core/protocol/pb"
	"hlekkr/core/vault"
)

// Exchanges with untrusted nodes (SPEC.md §14, docs/CRYPTO.md §6): a trusted
// device seals its entries for them and opens what they send back; an
// untrusted node stores and relays sealed entries and encrypted blocks.

// VaultPeer is what a trusted device knows of an untrusted node for one
// folder.
type VaultPeer struct {
	Device identity.DeviceID `json:"device"`
	// Unreadable counts entries sealed with a key this device lacks, since
	// the last key change.
	Unreadable int `json:"unreadable,omitempty"`
	// Tampered counts failed checks (entries and blocks).
	Tampered     int       `json:"tampered,omitempty"`
	LastTamper   string    `json:"lastTamper,omitempty"`
	LastTamperAt time.Time `json:"lastTamperAt,omitzero"`
	// Retired are the key IDs the node refuses (after a purge).
	Retired [][]byte `json:"-"`
	// KeyRetired: this device's current key is among them.
	KeyRetired bool `json:"keyRetired,omitempty"`
}

// vaultPeer returns the stats of a node for a folder. Called with m.mu held.
func (m *Model) vaultPeer(folder string, dev identity.DeviceID) *VaultPeer {
	byDev := m.vstats[folder]
	if byDev == nil {
		byDev = map[identity.DeviceID]*VaultPeer{}
		m.vstats[folder] = byDev
	}
	vp := byDev[dev]
	if vp == nil {
		vp = &VaultPeer{Device: dev}
		byDev[dev] = vp
	}
	return vp
}

// VaultPeers lists the untrusted nodes sharing a folder, as this trusted
// device sees them.
func (m *Model) VaultPeers(folder string) []VaultPeer {
	cur := m.hooks.Keyring(folder).Current()
	m.mu.Lock()
	defer m.mu.Unlock()
	f := m.folders[folder]
	if f == nil || f.eng == nil {
		return nil
	}
	var out []VaultPeer
	for _, d := range f.spec.Devices {
		if m.linkOf(f, d) != linkSealed {
			continue
		}
		vp := *m.vaultPeer(folder, d)
		vp.KeyRetired = cur != nil && slices.ContainsFunc(vp.Retired, func(k []byte) bool { return bytes.Equal(k, cur.ID) })
		vp.Retired = nil
		out = append(out, vp)
	}
	return out
}

func (m *Model) tamper(folder string, dev identity.DeviceID, name string, err error) {
	m.mu.Lock()
	vp := m.vaultPeer(folder, dev)
	vp.Tampered++
	vp.LastTamper, vp.LastTamperAt = err.Error(), m.now()
	m.mu.Unlock()
	m.log.Warn("tampering detected on an untrusted node", "folder", folder, "device", dev.Short(), "err", err)
	m.publish(Event{Type: "vault-tampered", Folder: folder, Device: dev.String(), Name: name, Message: err.Error()})
}

// corruptBlock reports, once per block, an encrypted block that this node's
// disk altered. It is not served; the trusted devices still have the data.
func (m *Model) corruptBlock(folder string, id []byte) {
	key := folder + "\x00" + string(id)
	m.mu.Lock()
	seen := m.corrupt[key]
	if m.corrupt == nil {
		m.corrupt = map[string]bool{}
	}
	m.corrupt[key] = true
	m.mu.Unlock()
	if seen {
		return
	}
	h := hex.EncodeToString(id)
	m.log.Error("stored encrypted block is corrupt, not served", "folder", folder, "block", h)
	m.publish(Event{Type: "vault-block-corrupt", Folder: folder,
		Message: "encrypted block " + h[:16] + " is corrupt on this node's disk: it is not served (the trusted devices still have the data)"})
}

// sealedIndexID is the index ID an untrusted node knows a folder by: it
// changes with the current key, so that the node drops what it received
// under the previous key and everything is sent again (docs/CRYPTO.md §6.6).
func (m *Model) sealedIndexID(f *folder) []byte {
	id := f.eng.DB().IndexID()
	key := m.hooks.Keyring(f.spec.Engine.ID).Current()
	if key == nil {
		return id
	}
	h := sha256.New()
	h.Write(id)
	h.Write(key.ID)
	return h.Sum(nil)[:8]
}

// ---------------------------------------------------------------- sending

// sendSealedIndex sends local entries, sealed, to an untrusted node.
func (m *Model) sendSealedIndex(p *peer, folderID string) {
	for {
		m.mu.Lock()
		f, ok := m.folders[folderID]
		from, shared := p.sent[folderID]
		cur, live := m.peers[p.conn.DeviceID()]
		m.mu.Unlock()
		if !ok || !shared || !live || cur != p || f.eng == nil {
			return
		}
		key := m.hooks.Keyring(folderID).Current()
		if key == nil {
			return // sent once the folder key arrives (KeysChanged)
		}
		db := f.eng.DB()
		files, err := db.LocalSince(from, indexBatch)
		if err != nil {
			m.log.Error("read local index", "folder", folderID, "err", err)
			return
		}
		if len(files) == 0 {
			return
		}
		var out []*pb.SealedFile
		var made []index.VaultBlock
		known := map[string][]byte{}
		size := 0
		last := from
		for _, fi := range files {
			if size > indexBatchBytes {
				break
			}
			last = fi.Sequence
			if fi.Invalid {
				continue
			}
			sf, err := m.seal(f, key, fi, known, &made)
			if err != nil {
				// Changed on disk since it was indexed: the next scan
				// records a newer entry, sent then.
				m.log.Debug("cannot seal entry", "folder", folderID, "err", err)
				continue
			}
			out = append(out, sf)
			size += proto.Size(sf)
		}
		if err := db.PutVaultBlocks(made); err != nil {
			m.log.Warn("record encrypted blocks", "folder", folderID, "err", err)
		}
		if len(out) > 0 {
			msg := &pb.Message{Body: &pb.Message_SealedIndexUpdate{SealedIndexUpdate: &pb.SealedIndexUpdate{
				Folder: folderID, IndexId: m.sealedIndexID(f), Files: out,
			}}}
			if err := p.conn.Send(msg); err != nil {
				return
			}
			m.activity.Add(1)
		}
		now := m.hooks.Keyring(folderID).Current()
		m.mu.Lock()
		if p.sent[folderID] == from && now != nil && bytes.Equal(now.ID, key.ID) {
			p.sent[folderID] = last
		}
		m.mu.Unlock()
	}
}

// seal seals one local entry, encrypting the blocks whose ID is not known
// yet. New block IDs are added to made.
func (m *Model) seal(f *folder, key *vault.Key, fi *pb.FileInfo, known map[string][]byte, made *[]index.VaultBlock) (*pb.SealedFile, error) {
	c := proto.Clone(fi).(*pb.FileInfo)
	db := f.eng.DB()
	for i, b := range c.Blocks {
		id := known[string(b.Hash)]
		if id == nil {
			var err error
			if id, err = db.VaultBlockID(key.ID, b.Hash); err != nil {
				return nil, err
			}
		}
		if id == nil {
			data, err := f.eng.ReadBlock(fi.Name, int64(i)*index.BlockSize, b.Size, b.Hash)
			if err != nil {
				return nil, err
			}
			if _, id, err = key.EncryptBlock(b.Hash, data); err != nil {
				return nil, err
			}
			*made = append(*made, index.VaultBlock{KeyID: key.ID, Hash: b.Hash, ID: id})
		}
		known[string(b.Hash)] = id
		b.EncryptedHash = id
	}
	return key.Seal(c)
}

// sendVaultIndex sends a vault's entries, as stored, to a trusted device.
func (m *Model) sendVaultIndex(p *peer, folderID string) {
	for {
		m.mu.Lock()
		f, ok := m.folders[folderID]
		from, shared := p.sent[folderID]
		cur, live := m.peers[p.conn.DeviceID()]
		m.mu.Unlock()
		if !ok || !shared || !live || cur != p || f.vault == nil {
			return
		}
		st := f.vault.Store()
		files, err := st.LocalSince(from, indexBatch)
		if err != nil {
			m.log.Error("read vault index", "folder", folderID, "err", err)
			return
		}
		if len(files) == 0 {
			return
		}
		size := 0
		for i, sf := range files {
			size += proto.Size(sf)
			if i > 0 && size > indexBatchBytes {
				files = files[:i]
				break
			}
		}
		msg := &pb.Message{Body: &pb.Message_SealedIndexUpdate{SealedIndexUpdate: &pb.SealedIndexUpdate{
			Folder: folderID, IndexId: st.IndexID(), Files: files,
		}}}
		if err := p.conn.Send(msg); err != nil {
			return
		}
		m.activity.Add(1)
		m.mu.Lock()
		if p.sent[folderID] == from {
			p.sent[folderID] = files[len(files)-1].Sequence
		}
		m.mu.Unlock()
	}
}

// ---------------------------------------------------------------- receiving

func (m *Model) handleSealedIndexUpdate(c PeerConn, u *pb.SealedIndexUpdate) error {
	id := c.DeviceID()
	m.mu.Lock()
	f, ok := m.folders[u.Folder]
	lk := linkNone
	if ok {
		lk = m.linkOf(f, id)
	}
	m.mu.Unlock()
	if lk != linkSealed {
		return nil // folder just removed or unshared here
	}
	if f.vault != nil {
		if err := f.vault.ApplyRemote(id, u.IndexId, u.Files); err != nil {
			return err
		}
	} else if err := m.applySealed(f, id, u); err != nil {
		return err
	}
	m.hooks.FolderNeedsPull(u.Folder)
	return nil
}

// applySealed opens entries sent by an untrusted node and stores them as the
// node's entries (docs/CRYPTO.md §6.4).
func (m *Model) applySealed(f *folder, dev identity.DeviceID, u *pb.SealedIndexUpdate) error {
	folderID := f.spec.Engine.ID
	ring := m.hooks.Keyring(folderID)
	cur := ring.Current()
	db := f.eng.DB()
	storedIdx, _, err := db.RemoteState(dev)
	if err != nil {
		return err
	}
	// The node comes with a new index: its entries are dropped when this
	// update is stored, what it presented before stays held against it.
	reset := storedIdx != nil && !bytes.Equal(storedIdx, u.IndexId)
	// The key this device asked the node to keep: the node had to forget the
	// others up to its generation (docs/CRYPTO.md §6.6).
	var purged *vault.Key
	if id, err := db.Meta(purgeMetaKey(dev)); err != nil {
		return err
	} else if id != nil {
		purged = ring.ByID(id)
	}
	// And whatever the node does, the keys the current one superseded are
	// read for a limited time only.
	expired := false
	if cur != nil {
		since, err := m.currentKeySince(db, cur)
		if err != nil {
			return err
		}
		expired = m.now().Sub(since) > SupersededKeyGrace
	}
	batch := map[string]*index.SealedRef{}
	var files []*pb.FileInfo
	var refs []index.SealedRef
	unreadable, forgotten := 0, 0
	for _, sf := range u.Files {
		o, err := ring.Unseal(sf)
		if errors.Is(err, vault.ErrUnknownKey) {
			unreadable++
			continue
		}
		if err != nil {
			m.tamper(folderID, dev, "", err)
			continue
		}
		if cur != nil && !bytes.Equal(o.Key.ID, cur.ID) &&
			((expired && o.Key.Generation <= cur.Generation) ||
				(purged != nil && o.Key.Generation <= purged.Generation && !bytes.Equal(o.Key.ID, purged.ID))) {
			// Whoever still holds a superseded key must not get a change
			// accepted through the node.
			forgotten++
			continue
		}
		fi := o.File
		// The reference outlives an index reset of the node: an older entry
		// presented under a new index is caught like any other. held: the
		// node presented the referenced entry under its current index.
		prev, held := batch[fi.Name], true
		if prev == nil {
			if prev, err = db.SealedRef(dev, fi.Name); err != nil {
				return err
			}
			held = false
		}
		floor := fi.Version
		if prev != nil {
			cmp := index.Compare(fi.Version, prev.Version)
			// Earlier than something this node presented before, even
			// through another branch of a conflict.
			below := index.Compare(fi.Version, prev.Floor) == index.Lesser
			floor = index.Merge(prev.Floor, fi.Version)
			if bytes.Equal(prev.KeyID, o.Key.ID) {
				// Same key, same file ID: the node only ever moves forward.
				// One that lost its store may come back with the other
				// branch of a conflict, never with an earlier version.
				if cmp == index.Concurrent && !held && !reset {
					now, err := db.Remote(dev, fi.Name)
					if err != nil {
						return err
					}
					held = now != nil
				}
				if cmp == index.Lesser || below || (cmp == index.Concurrent && held) {
					m.tamper(folderID, dev, fi.Name, errors.New("tampering detected: an older entry was presented again"))
					continue
				}
			} else if cmp == index.Lesser || below ||
				((cmp == index.Equal || cmp == index.Concurrent) && (cur == nil || !bytes.Equal(o.Key.ID, cur.ID))) {
				continue // another key's entry is kept (key change in progress)
			}
		}
		ref := index.SealedRef{Name: fi.Name, KeyID: o.Key.ID, Version: fi.Version, Floor: floor}
		plain := proto.Clone(fi).(*pb.FileInfo)
		for _, b := range plain.Blocks {
			ref.Blocks = append(ref.Blocks, b.EncryptedHash)
			b.EncryptedHash = nil
		}
		if err := engine.ValidateRemote(plain); err != nil {
			m.publish(Event{Type: string(engine.EventRemoteRejected), Folder: folderID, Device: dev.String(), Message: err.Error()})
			continue
		}
		batch[fi.Name] = &ref
		files = append(files, plain)
		refs = append(refs, ref)
	}
	if unreadable > 0 {
		m.mu.Lock()
		m.vaultPeer(folderID, dev).Unreadable += unreadable
		m.mu.Unlock()
		m.publish(Event{Type: "vault-unreadable", Folder: folderID, Device: dev.String(), Count: unreadable,
			Message: "entries sealed with a folder key this device does not have"})
	}
	if forgotten > 0 {
		m.log.Warn("entries sealed with a superseded folder key ignored", "folder", folderID, "device", dev.Short(), "count", forgotten)
		m.publish(Event{Type: "vault-purged-key", Folder: folderID, Device: dev.String(), Count: forgotten,
			Message: "entries sealed with a folder key that is no longer the current one were ignored"})
	}
	return f.eng.ApplyRemoteSealed(dev, u.IndexId, files, refs)
}

func (m *Model) handleVaultPurge(c PeerConn, vp *pb.VaultPurge) error {
	id := c.DeviceID()
	m.mu.Lock()
	f, ok := m.folders[vp.Folder]
	lk := linkNone
	if ok {
		lk = m.linkOf(f, id)
	}
	m.mu.Unlock()
	if lk != linkSealed || f.vault == nil {
		return nil
	}
	n, err := f.vault.Store().Purge(vp.KeepKeyId, vp.Generation)
	if err != nil {
		m.log.Warn("vault purge", "folder", vp.Folder, "err", err)
		return nil
	}
	if n == 0 {
		return nil // a request sent again (docs/CRYPTO.md §6.6)
	}
	m.publish(Event{Type: "vault-purged", Folder: vp.Folder, Device: id.String(), Count: n})
	// Trusted devices learn the retired keys from the next configuration.
	m.ResendClusterConfig()
	m.hooks.FolderNeedsPull(vp.Folder)
	return nil
}

// ---------------------------------------------------------------- blocks

var errNoBlock = errors.New("block not available")

// encryptedBlock answers a request for an encrypted block: from the store
// of a vault, or, on a trusted device, by encrypting a local copy.
func (m *Model) encryptedBlock(f *folder, id []byte, size uint32) ([]byte, error) {
	if f.vault != nil {
		data, err := f.vault.Store().ReadBlock(id)
		if errors.Is(err, vault.ErrCorruptBlock) {
			m.corruptBlock(f.spec.Engine.ID, id)
		}
		return data, err
	}
	if size <= vault.Overhead || size > vault.MaxBlockSize {
		return nil, errNoBlock
	}
	db := f.eng.DB()
	vb, err := db.VaultBlockByID(id)
	if err != nil || vb == nil {
		return nil, errNoBlock
	}
	key := m.hooks.Keyring(f.spec.Engine.ID).ByID(vb.KeyID)
	if key == nil {
		return nil, errNoBlock
	}
	locs, err := db.BlockLocations(vb.Hash)
	if err != nil {
		return nil, err
	}
	for _, l := range locs {
		data, err := f.eng.ReadBlock(l.Name, int64(l.Index)*index.BlockSize, size-vault.Overhead, vb.Hash)
		if err != nil {
			continue
		}
		c, cid, err := key.EncryptBlock(vb.Hash, data)
		if err == nil && bytes.Equal(cid, id) {
			return c, nil
		}
	}
	return nil, errNoBlock
}

// fetchFromNode gets a plaintext block of name from an untrusted node:
// encrypted ID from the node's entry, then both checks of docs/CRYPTO.md
// §6.3. A failed check is reported as tampering.
func (m *Model) fetchFromNode(c PeerConn, f *folder, name string, off int64, size uint32, hash []byte) ([]byte, bool, bool) {
	if f.eng == nil {
		return nil, false, false
	}
	dev := c.DeviceID()
	db := f.eng.DB()
	ref, err := db.SealedRef(dev, name)
	if err != nil || ref == nil {
		return nil, false, false
	}
	fi, err := db.Remote(dev, name)
	if err != nil || fi == nil {
		return nil, false, false
	}
	i := int(off / index.BlockSize)
	if i >= len(fi.Blocks) || i >= len(ref.Blocks) || !bytes.Equal(fi.Blocks[i].Hash, hash) {
		return nil, false, false
	}
	key := m.hooks.Keyring(f.spec.Engine.ID).ByID(ref.KeyID)
	if key == nil {
		return nil, false, false
	}
	resp, err := requestBlock(c, &pb.BlockRequest{Folder: f.spec.Engine.ID, Hash: ref.Blocks[i], Size: size + vault.Overhead, Encrypted: true})
	if err != nil {
		return nil, false, false
	}
	switch resp.Error {
	case pb.BlockError_BLOCK_OK:
	case pb.BlockError_BLOCK_BUSY:
		return nil, true, false
	default:
		return nil, false, false
	}
	p, err := key.DecryptBlock(hash, ref.Blocks[i], resp.Data)
	if err != nil {
		m.tamper(f.spec.Engine.ID, dev, name, err)
		return nil, false, false
	}
	return p, false, true
}

// FetchSealed implements vault.Source on an untrusted node: it asks the
// given trusted devices, then any other sharing the folder.
func (m *Model) FetchSealed(devices []identity.DeviceID, folder string, id []byte, size uint32) ([]byte, error) {
	m.mu.Lock()
	f := m.folders[folder]
	var order []identity.DeviceID
	if f != nil {
		order = slices.Clone(devices)
		// Other trusted devices may have the block too, except those that
		// limit the size of what they exchange: the caller left them out.
		for _, d := range f.spec.Devices {
			if !slices.Contains(order, d) && m.peerLimitLocked(d, folder) == 0 {
				order = append(order, d)
			}
		}
	}
	var sources []fetcher
	req := &pb.BlockRequest{Folder: folder, Hash: id, Size: size, Encrypted: true}
	for _, d := range order {
		p, ok := m.peers[d]
		if !ok || m.linkOf(f, d) != linkSealed {
			continue
		}
		c := p.conn
		sources = append(sources, func() ([]byte, bool, bool) {
			resp, err := requestBlock(c, req)
			if err != nil {
				return nil, false, false
			}
			if resp.Error == pb.BlockError_BLOCK_BUSY {
				return nil, true, false
			}
			sum := sha256.Sum256(resp.Data)
			ok := resp.Error == pb.BlockError_BLOCK_OK && len(resp.Data) == int(size) && bytes.Equal(sum[:], id)
			return resp.Data, false, ok
		})
	}
	m.mu.Unlock()
	if data, ok := fetchRetrying(sources); ok {
		m.activity.Add(1)
		return data, nil
	}
	return nil, vault.ErrNoSource
}

// ---------------------------------------------------------------- keys

// KeysChanged is called when the keys of a folder change on this trusted
// device: untrusted nodes get everything again, sealed with the current
// key, and are asked for their whole index (docs/CRYPTO.md §6.6).
func (m *Model) KeysChanged(folder string) {
	m.mu.Lock()
	f := m.folders[folder]
	if f == nil || f.eng == nil {
		m.mu.Unlock()
		return
	}
	var targets []*peer
	for _, d := range f.spec.Devices {
		p := m.peers[d]
		if p == nil || !p.ccReceived || m.linkOf(f, d) != linkSealed {
			continue
		}
		p.resend[folder] = true
		if _, started := p.sent[folder]; started {
			p.sent[folder] = 0
		}
		m.vaultPeer(folder, d).Unreadable = 0
		targets = append(targets, p)
	}
	m.mu.Unlock()
	for _, p := range targets {
		m.hooks.Async(func() {
			m.sendClusterConfig(p.conn)
			m.sendIndex(p, folder)
		})
	}
}

func purgeMetaKey(dev identity.DeviceID) string { return "vault-purged:" + dev.String() }

// SupersededKeyGrace is how long a trusted device goes on reading, from a
// node, entries sealed with the keys its current key superseded
// (docs/CRYPTO.md §6.4, point 7).
const SupersededKeyGrace = 7 * 24 * time.Hour

const keySinceMeta = "vault-key-since"

// currentKeySince returns when cur became this device's current key for
// the folder, as first seen here.
func (m *Model) currentKeySince(db *index.DB, cur *vault.Key) (time.Time, error) {
	v, err := db.Meta(keySinceMeta)
	if err != nil {
		return time.Time{}, err
	}
	if n := len(cur.ID); len(v) == n+8 && bytes.Equal(v[:n], cur.ID) {
		return time.Unix(int64(binary.BigEndian.Uint64(v[n:])), 0), nil
	}
	now := m.now()
	v = binary.BigEndian.AppendUint64(bytes.Clone(cur.ID), uint64(now.Unix()))
	return now, db.SetMeta(keySinceMeta, v)
}

// CheckPurges asks untrusted nodes to forget other keys once this device
// has nothing left to receive and finds all its entries on the node, sealed
// with the current key (docs/CRYPTO.md §6.6). Called after pulls.
func (m *Model) CheckPurges(folder string) {
	m.mu.Lock()
	f := m.folders[folder]
	if f == nil || f.eng == nil {
		m.mu.Unlock()
		return
	}
	var nodes []*peer
	for _, d := range f.spec.Devices {
		if p := m.peers[d]; p != nil && p.ccReceived && m.linkOf(f, d) == linkSealed {
			nodes = append(nodes, p)
		}
	}
	m.mu.Unlock()
	key := m.hooks.Keyring(folder).Current()
	if len(nodes) == 0 || key == nil {
		return
	}
	db := f.eng.DB()
	var local []*pb.FileInfo
	loaded := false
	for _, p := range nodes {
		dev := p.conn.DeviceID()
		purge := &pb.Message{Body: &pb.Message_VaultPurge{VaultPurge: &pb.VaultPurge{
			Folder: folder, Generation: key.Generation, KeepKeyId: key.ID,
		}}}
		done, err := db.Meta(purgeMetaKey(dev))
		if err != nil {
			continue
		}
		if bytes.Equal(done, key.ID) {
			// Asked before: once more per session, in case the request
			// was lost with a connection.
			m.mu.Lock()
			again := !p.purged[folder]
			p.purged[folder] = true
			m.mu.Unlock()
			if again {
				p.conn.Send(purge)
			}
			continue
		}
		m.mu.Lock()
		unreadable := m.vaultPeer(folder, dev).Unreadable
		m.mu.Unlock()
		if unreadable > 0 {
			continue
		}
		if files, dels, _, err := db.NeedTotals(); err != nil || files+dels > 0 {
			return
		}
		if !loaded {
			loaded = true
			if err := db.LocalAll(func(fi *pb.FileInfo) error {
				if !fi.Invalid {
					local = append(local, fi)
				}
				return nil
			}); err != nil {
				return
			}
		}
		refs, err := db.SealedRefs(dev)
		if err != nil {
			return
		}
		covered := true
		for _, fi := range local {
			r, ok := refs[fi.Name]
			if !ok || !bytes.Equal(r.KeyID, key.ID) || !index.VectorEqual(r.Version, fi.Version) {
				covered = false
				break
			}
		}
		if !covered {
			continue
		}
		if err := p.conn.Send(purge); err != nil {
			continue
		}
		m.mu.Lock()
		p.purged[folder] = true
		m.mu.Unlock()
		if err := db.SetMeta(purgeMetaKey(dev), key.ID); err != nil {
			m.log.Warn("record purge", "folder", folder, "err", err)
		}
		m.publish(Event{Type: "vault-purge-requested", Folder: folder, Device: dev.String(), Count: int(key.Generation)})
	}
}
