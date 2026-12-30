package model

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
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
	// Unreadable counts the node's entries sealed with a key this device
	// lacks, or lacked when it read them.
	Unreadable int `json:"unreadable,omitempty"`
	// Tampered counts failed checks (entries and blocks).
	Tampered     int       `json:"tampered,omitempty"`
	LastTamper   string    `json:"lastTamper,omitempty"`
	LastTamperAt time.Time `json:"lastTamperAt,omitzero"`
	// KeyRetired: the node refuses this device's current key (after a
	// purge).
	KeyRetired bool `json:"keyRetired,omitempty"`
	// PurgeBlocked counts the node's entries that exist only under an older
	// key and that this device will not take: the node keeps them, and that
	// key still opens them.
	PurgeBlocked int `json:"purgeBlocked,omitempty"`
	// Error is why nothing more is sent to the node for now, when it is not
	// about a file.
	Error string `json:"error,omitempty"`

	// changes counts what may change the numbers above that come from the
	// index: they are counted again when it moved since counted, or for
	// another key.
	changes, counted uint64
	countedKey       string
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
		vp = &VaultPeer{Device: dev, changes: 1}
		byDev[dev] = vp
	}
	return vp
}

// nodeChanged notes that what is known of a node's entries changed.
func (m *Model) nodeChanged(folder string, dev identity.DeviceID) {
	m.mu.Lock()
	m.vaultPeer(folder, dev).changes++
	m.mu.Unlock()
}

// VaultPeers lists the untrusted nodes that keep a folder, as this trusted
// device sees them: not those that said they no longer do, nor those that have
// it in clear.
func (m *Model) VaultPeers(folder string) []VaultPeer {
	m.mu.Lock()
	f := m.folders[folder]
	if f == nil || f.eng == nil {
		m.mu.Unlock()
		return nil
	}
	var out []VaultPeer
	for _, d := range f.spec.Devices {
		if m.linkOf(f, d) == linkSealed {
			out = append(out, *m.vaultPeer(folder, d))
		}
	}
	m.mu.Unlock()
	out = slices.DeleteFunc(out, func(vp VaultPeer) bool {
		s, err := m.Share(folder, vp.Device)
		return err == nil && !s.Keeps()
	})
	for i := range out {
		if err := m.countNode(f, &out[i]); err != nil {
			m.log.Warn("entries of the untrusted node", "folder", folder, "device", out[i].Device.Short(), "err", err)
		}
	}
	return out
}

// countNode completes vp with what the index says of the node.
func (m *Model) countNode(f *folder, vp *VaultPeer) error {
	folder := f.spec.Engine.ID
	cur := m.hooks.Keyring(folder).Current()
	key := ""
	var gen uint32
	if cur != nil {
		key, gen = string(cur.ID), cur.Generation
	}
	if vp.counted == vp.changes && vp.countedKey == key {
		return nil
	}
	db := f.eng.DB()
	unread, err := db.NodeUnread(vp.Device)
	if err != nil {
		return err
	}
	keys, err := db.NodeKeys(vp.Device, []byte(key))
	if err != nil {
		return err
	}
	retired, err := db.NodeRetired(vp.Device)
	if err != nil {
		return err
	}
	vp.Unreadable, vp.PurgeBlocked = unread, 0
	for _, k := range keys {
		if k.Generation <= gen {
			vp.PurgeBlocked += k.Stuck
		}
	}
	vp.KeyRetired = cur != nil && hasID(retired, cur.ID)
	vp.counted, vp.countedKey = vp.changes, key
	m.mu.Lock()
	defer m.mu.Unlock()
	kept := m.vaultPeer(folder, vp.Device)
	kept.Unreadable, kept.PurgeBlocked, kept.KeyRetired = vp.Unreadable, vp.PurgeBlocked, vp.KeyRetired
	kept.counted, kept.countedKey = vp.counted, vp.countedKey
	return nil
}

func hasID(ids [][]byte, id []byte) bool {
	return slices.ContainsFunc(ids, func(k []byte) bool { return bytes.Equal(k, id) })
}

// tamperedBy records checks that failed on what an untrusted node presented:
// n entries or blocks, name and err being those of the first one.
func (m *Model) tamperedBy(folder string, dev identity.DeviceID, n int, name string, err error) {
	m.mu.Lock()
	vp := m.vaultPeer(folder, dev)
	vp.Tampered += n
	vp.LastTamper, vp.LastTamperAt = err.Error(), m.now()
	m.mu.Unlock()
	m.log.Warn("tampering detected on an untrusted node", "folder", folder, "device", dev.Short(), "count", n, "err", err)
	m.publish(Event{Type: "vault-tampered", Folder: folder, Device: dev.String(), Name: name, Count: n, Message: err.Error()})
}

// corruptBlock reports, once per block, an encrypted block that this node's
// disk lost or altered. It is not served; it is asked again of the devices
// that still have the data (vault.Folder.Pull).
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
		Message: "encrypted block " + h[:16] + " is lost or corrupt on this node's disk: it is not served, and asked again of the devices that have it"})
	m.hooks.FolderNeedsPull(folder)
}

// sealedIndexID is the index ID an untrusted node knows a folder by: it
// changes with the current key, so that the node drops what it received
// under the previous key and everything is sent again (docs/CRYPTO.md §6.6).
func sealedIndexID(f *folder, key *vault.Key) []byte {
	id := f.eng.DB().IndexID()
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
		f, _, at, ok := m.sending(p, folderID)
		if !ok {
			return
		}
		key := m.hooks.Keyring(folderID).Current()
		if key == nil || string(sealedIndexID(f, key)) != at.index {
			return // sent once the node is told of the current key (KeysChanged)
		}
		files, err := f.eng.DB().LocalSince(at.sent, indexBatch)
		if err != nil {
			m.notRead(f, err)
			return
		}
		if len(files) == 0 {
			return
		}
		out, last, err := m.sealBatch(p, f, key, files)
		if err != nil {
			if !errors.Is(err, errGone) {
				m.log.Error("nothing more is sent to the untrusted node for now", "folder", folderID, "device", p.conn.DeviceID().Short(), "err", err)
			}
			return // tried again by sendUnsent, or in the next session
		}
		reached := at.reached
		if s := sealedSpan(out); s.last > 0 {
			if err := m.sendSealed(p, f, key, reached, out); err != nil {
				return
			}
			reached = s.last
		}
		m.sentUpTo(p, folderID, at, last, reached)
	}
}

func (m *Model) sendSealed(p *peer, f *folder, key *vault.Key, reached uint64, u *pb.SealedIndexUpdate) error {
	u.Folder, u.IndexId, u.PrevSequence = f.spec.Engine.ID, sealedIndexID(f, key), proto.Uint64(reached)
	return m.sendUpdate(p, u.Folder, string(u.IndexId), &pb.Message{Body: &pb.Message_SealedIndexUpdate{SealedIndexUpdate: u}})
}

// sealedSpan is what the numbers of a sealed update cover, those of the files
// it withdraws included.
func sealedSpan(u *pb.SealedIndexUpdate) span {
	s, w := spanOf(u.PrevSequence, u.Files), spanOf(nil, u.Withdrawn)
	switch {
	case w.last == 0:
		return s
	case s.last == 0:
		s.first = w.first
	default:
		s.first = min(s.first, w.first)
	}
	s.last = max(s.last, w.last)
	return s
}

// withdrawal is what a node is told of an entry that is not for the others
// (docs/CRYPTO.md §6.4): it may be waiting for the version that it was offered
// before. It is nil for a file that was never offered to anyone.
func withdrawal(key *vault.Key, fi *pb.FileInfo) *pb.WithdrawnFile {
	if !fi.Deleted && len(fi.GetVersion().GetCounters()) == 0 {
		return nil
	}
	return &pb.WithdrawnFile{FileId: key.FileID(fi.Name), Sequence: fi.Sequence}
}

// sealBatch seals the first of the given entries, as many as one message
// takes, and returns the sequence number up to which they were dealt with.
// An entry that cannot be sealed now is recorded as not sent (sendUnsent
// tries it again) and does not hold back the ones after it. After an error,
// nothing may be sent: the session is over, the folder's disk is away, or this
// device cannot record what it encrypts, and would not find the blocks that the
// node asks for.
func (m *Model) sealBatch(p *peer, f *folder, key *vault.Key, files []*pb.FileInfo) (out *pb.SealedIndexUpdate, last uint64, err error) {
	s := m.newSealer(p, f, key)
	defer s.done()
	out = &pb.SealedIndexUpdate{}
	size := 0
	for _, fi := range files {
		if fi.Invalid {
			last = fi.Sequence
			if w := withdrawal(key, fi); w != nil {
				out.Withdrawn = append(out.Withdrawn, w)
				size += proto.Size(w)
			}
			continue
		}
		sf, err := s.seal(fi)
		if s.stopped != nil {
			return nil, 0, s.stopped
		}
		if err == nil && size > 0 && size+proto.Size(sf) > indexBatchBytes {
			break
		}
		if err := s.note(fi.Name, err); err != nil {
			return nil, 0, err
		}
		last = fi.Sequence
		if err != nil {
			continue
		}
		out.Files = append(out.Files, sf)
		size += proto.Size(sf)
		if s.encrypted >= sealedAtOnce {
			break
		}
	}
	return out, last, s.record()
}

// sealedAtOnce is how much is encrypted before the entries that are ready go:
// one message of them may stand for tens of gigabytes (a variable for tests).
var sealedAtOnce = 256 << 20

// recordEvery is how many encrypted blocks are recorded at once.
const recordEvery = 128

// sealer seals local entries for the untrusted nodes of a folder. What it
// encrypts is recorded as it goes: neither a large file nor a session that
// ends has it all read again from the start.
type sealer struct {
	m      *Model
	p      *peer
	f      *folder
	key    *vault.Key
	unsent *unsentNotes

	known     map[string][]byte  // encrypted IDs of the blocks of a file, by hash
	made      []index.VaultBlock // not recorded yet
	encrypted int                // bytes
	// stopped is why nothing more is sealed, whatever the entry.
	stopped error
}

var errGone = errors.New("the session, the folder or its storage is gone")

// newSealer waits for the one at work on the folder: two nodes, or two
// sessions with the same one, do not have the same files read twice.
func (m *Model) newSealer(p *peer, f *folder, key *vault.Key) *sealer {
	f.sealing.Lock()
	return &sealer{m: m, p: p, f: f, key: key, unsent: m.newUnsentNotes(f, p.conn.DeviceID())}
}

// done lets the next one work, and keeps why this one stopped (VaultPeer).
func (s *sealer) done() {
	s.f.sealing.Unlock()
	if errors.Is(s.stopped, errGone) {
		return
	}
	said := ""
	if s.stopped != nil {
		said = s.stopped.Error()
	}
	s.m.mu.Lock()
	s.m.vaultPeer(s.f.spec.Engine.ID, s.p.conn.DeviceID()).Error = said
	s.m.mu.Unlock()
}

// wanted reports whether what is sealed still has someone to go to.
func (s *sealer) wanted() bool {
	dev := s.p.conn.DeviceID()
	s.m.mu.Lock()
	defer s.m.mu.Unlock()
	return s.m.peers[dev] == s.p && s.m.folders[s.f.spec.Engine.ID] == s.f && s.m.linkOf(s.f, dev) == linkSealed
}

// stop ends the work. A folder that was stopped meanwhile has its database
// closed, which is not an error to show.
func (s *sealer) stop(err error) error {
	if !s.wanted() {
		err = errGone
	}
	s.stopped = err
	return err
}

// storageAway stops the work until the first pull of the folder once its
// storage is back. The folder itself shows that it is away.
func (s *sealer) storageAway() error {
	s.m.mu.Lock()
	delete(s.p.retried, s.f.spec.Engine.ID)
	s.m.mu.Unlock()
	return s.stop(errGone)
}

// record records the IDs of the blocks encrypted so far: the node asks for
// them by these.
func (s *sealer) record() error {
	if err := s.f.eng.DB().PutVaultBlocks(s.made); err != nil {
		return s.stop(fmt.Errorf("the encrypted blocks cannot be recorded: %w", err))
	}
	s.made = nil
	return nil
}

// note records why an entry is not sent, nil when it is.
func (s *sealer) note(name string, reason error) error {
	said := ""
	if reason != nil {
		said = reason.Error()
	}
	if err := s.unsent.note(name, said); err != nil {
		return s.stop(fmt.Errorf("a file that is not sent cannot be recorded: %w", err))
	}
	return nil
}

// maxSealedEntry bounds the sealed entry of one file, as maxPlainEntry does
// for a plain one: a large entry travels alone in its message.
const maxSealedEntry = maxPlainEntry

// seal seals one local entry, encrypting the blocks whose ID is not known yet.
func (s *sealer) seal(fi *pb.FileInfo) (*pb.SealedFile, error) {
	c := proto.Clone(fi).(*pb.FileInfo)
	s.known = map[string][]byte{}
	for i, b := range c.Blocks {
		id, err := s.blockID(fi.Name, i, b)
		if err != nil {
			return nil, fmt.Errorf("not sent to the untrusted node: %w", err)
		}
		b.EncryptedHash = id
	}
	sf, err := s.key.Seal(c)
	if err != nil {
		return nil, fmt.Errorf("not sent to the untrusted node: %w", err)
	}
	if proto.Size(sf) > maxSealedEntry {
		return nil, errors.New("not sent to the untrusted node: the file is too large for one index entry")
	}
	return sf, nil
}

// blockID returns the encrypted ID of block i of a file, which takes
// encrypting it the first time.
func (s *sealer) blockID(name string, i int, b *pb.BlockInfo) ([]byte, error) {
	if id := s.known[string(b.Hash)]; id != nil {
		return id, nil
	}
	id, err := s.f.eng.DB().VaultBlockID(s.key.ID, b.Hash)
	if err != nil {
		return nil, err
	}
	if id == nil {
		if !s.wanted() {
			return nil, s.stop(errGone)
		}
		data, err := s.f.eng.ReadBlock(name, int64(i)*index.BlockSize, b.Size, b.Hash)
		if err != nil && s.f.eng.RootMissing() {
			return nil, s.storageAway()
		}
		if err != nil {
			return nil, err
		}
		if _, id, err = s.key.EncryptBlock(b.Hash, data); err != nil {
			return nil, err
		}
		s.made = append(s.made, index.VaultBlock{KeyID: s.key.ID, Hash: b.Hash, ID: id})
		s.encrypted += len(data)
		s.m.activity.Add(1)
		if len(s.made) >= recordEvery {
			if err := s.record(); err != nil {
				return nil, err
			}
		}
	}
	s.known[string(b.Hash)] = id
	return id, nil
}

// unsentRetry is how long what could not be sent waits before it is tried
// again: reading a large file to fail at its end is not free.
const unsentRetry = 10 * time.Minute

// sendUnsent tries again what could not be sent to a node: the entries left
// out, and what follows the one where the sending stopped. It may read many
// files, and waits for the ones being sealed.
func (m *Model) sendUnsent(p *peer, f *folder, key *vault.Key) {
	folder := f.spec.Engine.ID
	if err := m.sealUnsent(p, f, key); err != nil && !errors.Is(err, errGone) {
		m.log.Warn("entries not sent to the untrusted node", "folder", folder, "device", p.conn.DeviceID().Short(), "err", err)
	}
	m.sendIndex(p, folder)
}

// sealUnsent seals the entries left out that can be read now, for sendIndex
// to send them.
func (m *Model) sealUnsent(p *peer, f *folder, key *vault.Key) error {
	db := f.eng.DB()
	_, _, at, ok := m.sending(p, f.spec.Engine.ID)
	if !ok || at.index != string(sealedIndexID(f, key)) {
		return errGone // all of it goes once the node is told of the key
	}
	m.mu.Lock()
	search := f.unknown && !bytes.Equal(f.searched, key.ID)
	m.mu.Unlock()
	list, err := db.UnsentTo(p.conn.DeviceID())
	if err != nil || len(list) == 0 && !search {
		return err
	}
	s := m.newSealer(p, f, key)
	defer s.done()
	for _, u := range list {
		fi, err := db.Local(u.Name)
		if err != nil {
			return err
		}
		if fi == nil || fi.Invalid {
			if err := s.note(u.Name, nil); err != nil {
				return err
			}
			continue
		}
		if fi.Sequence > at.sent {
			continue // about to be sent with the others
		}
		_, err = s.seal(fi)
		if s.stopped != nil {
			return s.stopped
		}
		if err != nil {
			err = s.note(u.Name, err)
		} else {
			// Under its number, the node would not ask for it again if the
			// session ended before it got it.
			err = db.SendAgain(u.Name)
		}
		if err != nil {
			return err
		}
	}
	if search {
		if err := s.recordAgain(at.sent); err != nil {
			return err
		}
		m.mu.Lock()
		f.searched = key.ID
		m.mu.Unlock()
	}
	return s.record()
}

// recordAgain encrypts again the blocks of the entries already sent whose IDs
// are not recorded, for the node to be answered the next time it asks for
// them: up to version 0.14.4, an entry was sent whether they could be recorded
// or not. Once is enough each time the folder is opened.
func (s *sealer) recordAgain(sent uint64) error {
	db := s.f.eng.DB()
	after := ""
	for {
		names, err := db.Unrecorded(s.key.ID, sent, after, indexBatch)
		if err != nil || len(names) == 0 {
			return err
		}
		for _, name := range names {
			fi, err := db.Local(name)
			if err != nil {
				return err
			}
			if fi != nil && !fi.Invalid {
				s.seal(fi) // one that cannot be read any more is left to the scan
			}
			if s.stopped != nil {
				return s.stopped
			}
		}
		after = names[len(names)-1]
	}
}

// sendVaultIndex sends a vault's entries, as stored, to a trusted device.
func (m *Model) sendVaultIndex(p *peer, folderID string) {
	for {
		f, _, at, ok := m.sending(p, folderID)
		if !ok {
			return
		}
		files, err := f.vault.Store().LocalSince(at.sent, indexBatch)
		if err != nil {
			m.notRead(f, err)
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
		if err := m.sendUpdate(p, folderID, at.index, &pb.Message{Body: &pb.Message_SealedIndexUpdate{SealedIndexUpdate: &pb.SealedIndexUpdate{
			Folder: folderID, IndexId: []byte(at.index), Files: files, PrevSequence: proto.Uint64(at.sent),
		}}}); err != nil {
			return
		}
		last := files[len(files)-1].Sequence
		m.sentUpTo(p, folderID, at, last, last)
	}
}

// ---------------------------------------------------------------- receiving

// handleSealedIndexUpdate records sealed entries: in the vault of an untrusted
// node, or opened on a trusted device.
func (m *Model) handleSealedIndexUpdate(c PeerConn, u *pb.SealedIndexUpdate) error {
	id := c.DeviceID()
	err := m.receive(c, u.Folder, linkSealed, sealedSpan(u), func(f *folder, prev *uint64) (bool, error) {
		if f.vault != nil {
			return f.vault.ApplyRemote(id, u.IndexId, prev, u.Files, u.Withdrawn...)
		}
		u.PrevSequence = prev
		return m.applySealed(f, id, u)
	})
	m.mu.Lock()
	p, f := m.peers[id], m.folders[u.Folder]
	opened := p != nil && p.conn == c && f != nil && f.eng != nil && m.linkOf(f, id) == linkSealed
	m.mu.Unlock()
	if err != nil || !opened {
		return err
	}
	// The key of some of these entries may have come while they were opened.
	if err := m.rereadUnread(p, f); err != nil {
		m.notRecorded(p, f, span{}, err)
	}
	return nil
}

// applySealed opens entries sent by an untrusted node and stores them as the
// node's entries (docs/CRYPTO.md §6.4), with the note of what it holds
// (§6.6).
func (m *Model) applySealed(f *folder, dev identity.DeviceID, u *pb.SealedIndexUpdate) (missed bool, err error) {
	folderID := f.spec.Engine.ID
	o, err := m.newOpener(f, dev, u.IndexId)
	if err != nil {
		return false, err
	}
	b := index.Batch{IndexID: u.IndexId, Prev: u.PrevSequence}
	for _, sf := range u.Files {
		b.Last = max(b.Last, sf.Sequence)
		if err := o.open(sf); err != nil {
			return false, err
		}
	}
	b.Files = o.files
	if o.failed > 0 {
		m.tamperedBy(folderID, dev, o.failed, o.failedName, o.failure)
	}
	if o.unreadable > 0 {
		m.publish(Event{Type: "vault-unreadable", Folder: folderID, Device: dev.String(), Count: o.unreadable,
			Message: "entries sealed with a folder key this device does not have"})
	}
	if o.ignored > 0 {
		m.log.Warn("entries sealed with a superseded folder key ignored", "folder", folderID, "device", dev.Short(), "count", o.ignored)
		m.publish(Event{Type: "vault-purged-key", Folder: folderID, Device: dev.String(), Count: o.ignored,
			Message: "entries sealed with a folder key that is no longer the current one were ignored"})
	}
	missed, err = f.eng.ApplyRemoteSealed(dev, b, o.refs, o.held)
	m.nodeChanged(folderID, dev)
	return missed, err
}

// opener opens the entries of one update of an untrusted node and decides
// what to take from them.
type opener struct {
	m    *Model
	dev  identity.DeviceID
	db   *index.DB
	ring *vault.Keyring
	cur  *vault.Key
	// expired: the keys the current one superseded are no longer read;
	// retired: the keys the node itself refuses.
	expired bool
	retired [][]byte
	// reset: the node comes with a new index. Its entries are dropped when
	// the update is stored, what it presented before stays held against it.
	reset bool

	batch map[string]*retained
	files []*pb.FileInfo
	refs  []index.SealedRef
	held  []index.NodeEntry

	unreadable, ignored, failed int
	failedName                  string
	failure                     error
}

// retained is the entry a node is taken to hold for a path.
type retained struct {
	index.SealedRef
	// file is the entry itself, once read (opener.file); nil when the node
	// did not present it under the index it has now.
	file *pb.FileInfo
	read bool
}

func (m *Model) newOpener(f *folder, dev identity.DeviceID, indexID []byte) (*opener, error) {
	o := &opener{m: m, dev: dev, db: f.eng.DB(), ring: m.hooks.Keyring(f.spec.Engine.ID), batch: map[string]*retained{}}
	o.cur = o.ring.Current()
	stored, _, err := o.db.RemoteState(dev)
	if err != nil {
		return nil, err
	}
	o.reset = stored != nil && !bytes.Equal(stored, indexID)
	if o.retired, err = o.db.NodeRetired(dev); err != nil {
		return nil, err
	}
	if o.cur != nil {
		age, err := m.keyAge(o.db, o.cur)
		if err != nil {
			return nil, err
		}
		o.expired = age > SupersededKeyGrace
	}
	return o, nil
}

func (o *opener) fail(name string, err error) {
	if o.failed == 0 {
		o.failedName, o.failure = name, err
	}
	o.failed++
}

// open checks one entry and notes it, taken or not.
func (o *opener) open(sf *pb.SealedFile) error {
	e, err := o.ring.Unseal(sf)
	if e == nil {
		o.fail("", err) // not even an envelope: nothing to note
		return nil
	}
	note := index.NodeEntry{FileID: e.Envelope.FileId, KeyID: e.Envelope.KeyId, Generation: e.Envelope.Generation, Version: e.Envelope.Version}
	switch {
	case errors.Is(err, vault.ErrUnknownKey):
		o.unreadable++
		note.State = index.NodeUnknownKey
	case err != nil:
		o.fail("", err)
		note.State = index.NodeFailed
	default:
		note.Name, note.Content = e.File.Name, engine.ContentDigest(e.File)
		if note.State, err = o.take(e); err != nil {
			return err
		}
	}
	o.held = append(o.held, note)
	return nil
}

func (o *opener) isCurrent(k *vault.Key) bool { return o.cur != nil && bytes.Equal(k.ID, o.cur.ID) }

// superseded: whoever still holds such a key must not get a change accepted
// through the node (docs/CRYPTO.md §6.4, point 7).
func (o *opener) superseded(k *vault.Key) bool {
	if o.cur == nil || o.isCurrent(k) || k.Generation > o.cur.Generation {
		return false
	}
	return o.expired || hasID(o.retired, k.ID)
}

// take retains an opened entry as the node's one for its path, unless the
// one already retained is to be kept.
func (o *opener) take(e *vault.Opened) (index.NodeState, error) {
	fi := e.File
	if o.superseded(e.Key) {
		o.ignored++
		return index.NodeIgnored, nil
	}
	prev, err := o.retained(fi.Name)
	if err != nil {
		return 0, err
	}
	ref := index.SealedRef{Name: fi.Name, KeyID: e.Key.ID, Version: fi.Version, Floor: fi.Version}
	if prev != nil {
		ref.Floor = index.Merge(prev.Floor, fi.Version)
		if bytes.Equal(prev.KeyID, e.Key.ID) {
			back, err := o.goesBack(fi, prev)
			if err != nil {
				return 0, err
			}
			if back {
				o.fail(fi.Name, errors.New("tampering detected: an older entry was presented again"))
				return index.NodeFailed, nil
			}
		} else {
			better, err := o.replaces(e, prev)
			if err != nil || !better {
				return index.NodeRead, err // the entry of the other key is kept
			}
		}
	}
	plain := proto.Clone(fi).(*pb.FileInfo)
	for _, b := range plain.Blocks {
		ref.Blocks = append(ref.Blocks, b.EncryptedHash)
		b.EncryptedHash = nil
	}
	if err := engine.ValidateRemote(plain); err != nil {
		o.m.publish(Event{Type: string(engine.EventRemoteRejected), Folder: o.ring.Folder, Device: o.dev.String(), Message: err.Error()})
		return index.NodeIgnored, nil
	}
	o.batch[fi.Name] = &retained{SealedRef: ref, file: plain, read: true}
	o.files = append(o.files, plain)
	o.refs = append(o.refs, ref)
	return index.NodeRead, nil
}

// retained returns the entry retained for a path, nil if there is none. It
// outlives an index reset of the node: an older entry presented under a new
// index is caught like any other.
func (o *opener) retained(name string) (*retained, error) {
	if r := o.batch[name]; r != nil {
		return r, nil
	}
	ref, err := o.db.SealedRef(o.dev, name)
	if err != nil || ref == nil {
		return nil, err
	}
	return &retained{SealedRef: *ref, read: o.reset}, nil
}

// file is what the node presented as r under its current index, or nil.
func (o *opener) file(r *retained) (*pb.FileInfo, error) {
	if r.read {
		return r.file, nil
	}
	var err error
	r.file, err = o.db.Remote(o.dev, r.Name)
	r.read = err == nil
	return r.file, err
}

// goesBack reports whether an entry comes before the one retained under the
// same key: the node only ever moves a file forward. One that lost its store
// may come back with the other branch of a conflict, never with an entry
// earlier than something it presented.
func (o *opener) goesBack(fi *pb.FileInfo, prev *retained) (bool, error) {
	switch index.Compare(fi.Version, prev.Version) {
	case index.Equal, index.Greater:
		return false, nil
	case index.Lesser:
		return true, nil
	}
	now, err := o.file(prev)
	return now != nil || index.Compare(fi.Version, prev.Floor) == index.Lesser, err
}

// replaces decides between two entries of the node for the same path, sealed
// with different keys (a key change in progress). The two sides of a
// conflict are taken one after the other: the one this device does not have
// yet, which nobody may be left to send again.
func (o *opener) replaces(e *vault.Opened, prev *retained) (bool, error) {
	order := index.Compare(e.File.Version, prev.Version)
	if order == index.Greater {
		return true, nil
	}
	now, err := o.file(prev)
	if err != nil || now == nil {
		return true, err // presented under an earlier index: it may be gone
	}
	if order == index.Lesser {
		return false, nil
	}
	content, other := engine.ContentDigest(e.File), engine.ContentDigest(now)
	if order == index.Concurrent || !bytes.Equal(content, other) {
		local, err := o.db.Local(e.File.Name)
		if err != nil {
			return false, err
		}
		switch {
		case dealtWith(local, e.File.Version, content):
			return false, nil
		case dealtWith(local, prev.Version, other):
			return true, nil
		}
	}
	// A purge removes the entries of the key that comes last: the blocks
	// must be asked for under the other one.
	k := o.ring.ByID(prev.KeyID)
	return k == nil || e.Key.Outranks(k), nil
}

// dealtWith reports whether nothing is left to receive from an entry of this
// version and content: the local entry was made after it, or is that one, or
// it deletes a file this device does not have.
func dealtWith(local *pb.FileInfo, v *pb.Vector, content []byte) bool {
	if local == nil {
		return len(content) == 0
	}
	switch index.Compare(local.Version, v) {
	case index.Greater:
		return true
	case index.Equal:
		return bytes.Equal(engine.ContentDigest(local), content)
	}
	return false
}

// nodeConfigured handles what a node says of a folder it keeps: the keys it
// retired, and whether what it holds is known to its end.
func (m *Model) nodeConfigured(p *peer, f *folder, cf *pb.ClusterFolder) error {
	dev, db := p.conn.DeviceID(), f.eng.DB()
	// Only the keys this device has matter here, and the list is as long as
	// the node wants.
	ring := m.hooks.Keyring(cf.Id)
	var retired [][]byte
	for _, id := range cf.RetiredKeys {
		if ring.ByID(id) != nil {
			retired = append(retired, id)
		}
	}
	if err := db.RetireNodeKeys(dev, retired); err != nil {
		return err
	}
	if err := f.eng.RefreshNeeds(); err != nil {
		return err
	}
	m.nodeChanged(cf.Id, dev)
	idx, _, noted, err := db.NodeRead(dev)
	if err != nil {
		return err
	}
	if noted || !bytes.Equal(idx, cf.IndexId) || cf.MaxSequence == nil {
		// Nothing read yet, all of it noted, or a node of 0.14.4 or before,
		// that no purge is ever asked of.
		return m.rereadUnread(p, f)
	}
	return m.reread(p, f)
}

// rereadUnread asks a node for its index again when it holds entries noted as
// sealed with an unknown key, and this device has that key now: it came while
// they were being opened, or the device stopped between storing it and
// KeysChanged. Read again, an entry is not noted so any more: once is enough.
func (m *Model) rereadUnread(p *peer, f *folder) error {
	db, dev := f.eng.DB(), p.conn.DeviceID()
	for _, k := range m.hooks.Keyring(f.spec.Engine.ID).Keys() {
		if lacked, err := db.NodeLacked(dev, k.Generation, k.ID); err != nil {
			return err
		} else if lacked {
			return m.reread(p, f)
		}
	}
	return nil
}

// reread asks a node for its whole index again.
func (m *Model) reread(p *peer, f *folder) error {
	folder, dev := f.spec.Engine.ID, p.conn.DeviceID()
	if err := f.eng.DB().RereadNode(dev); err != nil {
		return err
	}
	m.nodeChanged(folder, dev)
	m.askIndex(p, folder)
	return nil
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
	n, err := 0, m.hooks.PurgeAsked(id, vp)
	if err == nil {
		n, err = f.vault.Store().Purge(vp)
	}
	if err != nil {
		m.log.Warn("vault purge", "folder", vp.Folder, "device", id.Short(), "err", err)
		return nil
	}
	if n == 0 {
		return nil // a request sent twice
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
	if err == nil && vb == nil {
		m.unknownBlock(f)
	}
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

// unknownBlock notes that a node asked for a block that is not recorded here:
// one of a version that only another device has, or one that this device failed
// to record (sealer.recordAgain).
func (m *Model) unknownBlock(f *folder) {
	m.mu.Lock()
	first := !f.unknown
	f.unknown = true
	m.mu.Unlock()
	if first {
		m.hooks.FolderNeedsPull(f.spec.Engine.ID) // which checks (CheckPurges)
	}
}

// fetchFromNode gets a plaintext block of name from an untrusted node:
// encrypted ID from the node's entry, then both checks of docs/CRYPTO.md
// §6.3. A failed check is reported as tampering.
func (m *Model) fetchFromNode(ctx context.Context, c PeerConn, f *folder, name string, off int64, size uint32, hash []byte) ([]byte, bool, bool) {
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
	resp, err := c.RequestBlock(ctx, &pb.BlockRequest{Folder: f.spec.Engine.ID, Hash: ref.Blocks[i], Size: size + vault.Overhead, Encrypted: true})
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
		m.tamperedBy(f.spec.Engine.ID, dev, 1, name, err)
		return nil, false, false
	}
	return p, false, true
}

// FetchSealed implements vault.Source on an untrusted node: it asks the
// given trusted devices, then any other sharing the folder.
func (m *Model) FetchSealed(ctx context.Context, devices []identity.DeviceID, folder string, id []byte, size uint32) ([]byte, error) {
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
			resp, err := c.RequestBlock(ctx, req)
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
	if data, ok := fetchRetrying(ctx, sources); ok {
		m.activity.Add(1)
		return data, nil
	}
	if err := ctx.Err(); err != nil {
		return nil, err // stopped, not without a source
	}
	return nil, vault.ErrNoSource
}

// ---------------------------------------------------------------- keys

// KeysChanged is called when the keys of a folder change on this trusted
// device: the whole index of the untrusted nodes is read again
// (docs/CRYPTO.md §6.6), at the next connection for one that is away. A new
// current key changes the index ID they are told of: they get everything
// again, sealed with it.
func (m *Model) KeysChanged(folder string) {
	m.mu.Lock()
	f := m.folders[folder]
	if f == nil || f.eng == nil {
		m.mu.Unlock()
		return
	}
	var nodes []identity.DeviceID
	for _, d := range f.spec.Devices {
		if m.linkOf(f, d) == linkSealed {
			nodes = append(nodes, d)
		}
	}
	m.mu.Unlock()
	for _, d := range nodes {
		if err := f.eng.DB().RereadNode(d); err != nil {
			m.log.Error("read the untrusted node again", "folder", folder, "device", d.Short(), "err", err)
		}
		m.nodeChanged(folder, d)
		m.mu.Lock()
		p := m.peers[d]
		m.mu.Unlock()
		if p != nil {
			m.askIndex(p, folder)
		}
	}
}

// SupersededKeyGrace is how long a trusted device goes on reading, from a
// node, entries sealed with the keys its current key superseded
// (docs/CRYPTO.md §6.4, point 7).
const SupersededKeyGrace = 7 * 24 * time.Hour

const keySinceMeta = "vault-key-since"

// keyAge returns for how long cur has been this device's current key for the
// folder, as first seen here. It is counted by the clock of the index, not by
// the one of the computer, which may have been wrong that day.
func (m *Model) keyAge(db *index.DB, cur *vault.Key) (time.Duration, error) {
	now, err := db.Clock(m.now())
	if err != nil {
		return 0, err
	}
	v, err := db.Meta(keySinceMeta)
	if err != nil {
		return 0, err
	}
	if n := len(cur.ID); len(v) == n+8 && bytes.Equal(v[:n], cur.ID) {
		// A version up to 0.14.4 noted the date of the computer. If it is still
		// to come, the time that passed since then is not known.
		if since := int64(binary.BigEndian.Uint64(v[n:])); since <= now {
			return time.Duration(now-since) * time.Second, nil
		}
	}
	return 0, db.SetMeta(keySinceMeta, binary.BigEndian.AppendUint64(bytes.Clone(cur.ID), uint64(now)))
}

// CheckPurges asks the connected untrusted nodes to forget the older keys
// whose every entry this device found again under the current one
// (docs/CRYPTO.md §6.6), and tries again what could not be sent to them.
// Called after pulls.
func (m *Model) CheckPurges(folder string) {
	key := m.hooks.Keyring(folder).Current()
	if key == nil {
		return
	}
	m.mu.Lock()
	f := m.folders[folder]
	var nodes []*peer
	if f != nil && f.eng != nil {
		for _, d := range f.spec.Devices {
			if p := m.peers[d]; p != nil && p.listed != nil && m.linkOf(f, d) == linkSealed {
				nodes = append(nodes, p)
			}
		}
	}
	m.mu.Unlock()
	for _, p := range nodes {
		if m.retryDue(p, folder) {
			m.hooks.Async(func() { m.sendUnsent(p, f, key) })
		}
		if err := m.checkPurge(p, f, key); err != nil {
			m.log.Warn("entries of the untrusted node", "folder", folder, "device", p.conn.DeviceID().Short(), "err", err)
		}
	}
}

// retryDue reports whether it is time to try again what could not be sent.
func (m *Model) retryDue(p *peer, folder string) bool {
	now := m.now()
	m.mu.Lock()
	defer m.mu.Unlock()
	due := now.Sub(p.retried[folder]) >= unsentRetry
	if due {
		p.retried[folder] = now
	}
	return due
}

func (m *Model) checkPurge(p *peer, f *folder, key *vault.Key) error {
	folder, dev, db := f.spec.Engine.ID, p.conn.DeviceID(), f.eng.DB()
	limit := m.ExchangeLimit(folder, dev)
	m.mu.Lock()
	end, said := p.announced(folder)
	got := p.received(folder)
	state := fmt.Sprintf("%d %x %d", m.vaultPeer(folder, dev).changes, key.ID, limit)
	done := p.checked[folder] == state
	m.mu.Unlock()
	if !said || done {
		return nil
	}
	idx, seq, noted, err := db.NodeRead(dev)
	if err != nil || !noted || !bytes.Equal(idx, end.indexID) || seq < end.last {
		return err // what the node holds is not known to its end
	}
	if err := m.sendLacking(p, f, key, got, limit); err != nil {
		return err
	}
	keys, err := db.NodeKeys(dev, key.ID)
	if err != nil {
		return err
	}
	var forget [][]byte
	var crossed, deletions []index.NodeEntry
	for _, k := range keys {
		switch {
		case k.Generation > key.Generation:
		case k.Missing == 0:
			forget = append(forget, k.ID)
		default:
			crossed = append(crossed, k.Crossed...)
			deletions = append(deletions, k.Deletions...)
		}
	}
	settled, err := m.takeCrossed(p, f, crossed)
	if err != nil {
		return err
	}
	sent, err := m.sealDeletions(p, f, key, deletions)
	if err != nil {
		return err
	}
	if len(forget) > 0 {
		if err := p.conn.Send(&pb.Message{Body: &pb.Message_VaultPurge{VaultPurge: &pb.VaultPurge{
			Folder: folder, Generation: key.Generation, KeepKeyId: key.ID, ForgetKeyIds: forget, MaxSequence: seq, IndexId: idx,
		}}}); err != nil {
			return nil // the session just ended: asked again in the next one
		}
		m.publish(Event{Type: "vault-purge-requested", Folder: folder, Device: dev.String(), Count: int(key.Generation)})
	}
	if settled && sent {
		// Not again in this session, unless what the node holds changes.
		m.mu.Lock()
		p.checked[folder] = state
		m.mu.Unlock()
	}
	return nil
}

// sendLacking sends a node the entries it lacks and does not know of, once it
// is known what it holds (docs/CRYPTO.md §6.6). got is what it has received of
// this device's index: it asks for nothing before that. limit is the size of
// the largest file exchanged with it for now.
func (m *Model) sendLacking(p *peer, f *folder, key *vault.Key, got indexEnd, limit int64) error {
	folder, dev, db, id := f.spec.Engine.ID, p.conn.DeviceID(), f.eng.DB(), sealedIndexID(f, key)
	if !bytes.Equal(got.indexID, id) {
		return nil // it is sent this index from its start (open)
	}
	sent, err := db.SentTo(dev)
	if err != nil {
		return err
	}
	above := int64(-1) // the sizes looked at before
	if bytes.Equal(sent.IndexID, id) {
		if above = sent.Limit; above == 0 || limit > 0 && limit <= above {
			return nil
		}
	}
	within := func(fi *pb.FileInfo) bool { return fi.Size > above && (limit == 0 || fi.Size <= limit) }
	again := 0
	for page := (index.Lacking{}); ; {
		if page, err = db.NodeLacks(dev, key.ID, page.Next, got.last, indexBatch, within); err != nil {
			return err
		}
		if len(page.Names) > 0 {
			if err := db.SendAgain(page.Names...); err != nil {
				return err
			}
			again += len(page.Names)
		}
		if page.Next == 0 {
			break
		}
	}
	if err := db.SetSentTo(dev, index.Sent{IndexID: id, Limit: limit}); err != nil {
		return err
	}
	if again > 0 {
		m.log.Info("entries that the untrusted node lacks are sent again", "folder", folder, "device", dev.Short(), "count", again)
		m.hooks.Async(func() { m.sendIndex(p, folder) })
	}
	return nil
}

// crossedRetry is how long a device waits before it reads the index of a node
// once more for the conflicts it holds: what it read is not free.
const crossedRetry = 10 * time.Minute

// takeCrossed deals with the entries of the node in conflict with each other
// under two keys. Only one of them is taken at a time (opener.replaces): once
// nothing is left to receive from it, the node's index is read again and gives
// the other. It reports whether nothing is left to do about them.
func (m *Model) takeCrossed(p *peer, f *folder, crossed []index.NodeEntry) (settled bool, err error) {
	db, dev := f.eng.DB(), p.conn.DeviceID()
	settled = true
	ready := false
	for _, e := range crossed {
		local, err := db.Local(e.Name)
		if err != nil {
			return false, err
		}
		if dealtWith(local, e.Version, e.Content) {
			continue // the version of this device includes it
		}
		settled = false
		now, err := db.Remote(dev, e.Name)
		if err != nil {
			return false, err
		}
		ready = ready || (now != nil && dealtWith(local, now.Version, engine.ContentDigest(now)))
	}
	if !ready {
		return settled, nil
	}
	folder, now := f.spec.Engine.ID, m.now()
	m.mu.Lock()
	last, again := p.reread[folder]
	due := !again || now.Sub(last) >= crossedRetry
	if due {
		p.reread[folder] = now
	}
	m.mu.Unlock()
	if !due {
		return false, nil
	}
	return false, m.reread(p, f)
}

// sealDeletions sends the deletions a node holds under an older key again:
// they are about files this device never had, and are not in the index it
// sends (docs/CRYPTO.md §6.6). Several of the same file, made apart, become a
// single one. It reports whether they went, as many as one message takes: the
// others follow once the node has these.
func (m *Model) sealDeletions(p *peer, f *folder, key *vault.Key, deletions []index.NodeEntry) (sent bool, err error) {
	folder, dev := f.spec.Engine.ID, p.conn.DeviceID()
	versions := map[string]*pb.Vector{}
	for _, e := range deletions {
		versions[e.Name] = index.Merge(versions[e.Name], e.Version)
	}
	var out []*pb.SealedFile
	size := 0
	for _, name := range slices.Sorted(maps.Keys(versions)) {
		fi, err := f.eng.DB().Remote(dev, name)
		if err != nil {
			return false, err
		}
		if fi == nil || !fi.Deleted {
			continue
		}
		fi.Version = index.Merge(fi.Version, versions[name])
		fi.Sequence = 0 // it has none in this device's index
		sf, err := key.Seal(fi)
		if err != nil {
			return false, err
		}
		if size += proto.Size(sf); len(out) > 0 && size > indexBatchBytes {
			break
		}
		out = append(out, sf)
	}
	if len(out) == 0 {
		return true, nil
	}
	return m.sendBetween(p, folder, func(at position) error {
		return m.sendSealed(p, f, key, at.reached, &pb.SealedIndexUpdate{Files: out})
	})
}
