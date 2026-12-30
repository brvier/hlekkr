// Package model ties a device's folders to its peers: it exchanges cluster
// configurations and index updates, serves blocks, and fetches blocks for
// the engine. It knows nothing about sockets: connections are PeerConn
// values, provided by core/protocol sessions in the daemon and by in-memory
// pipes in the simulator.
package model

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"google.golang.org/protobuf/proto"

	"hlekkr/core/engine"
	"hlekkr/core/identity"
	"hlekkr/core/protocol"
	"hlekkr/core/protocol/pb"
	"hlekkr/core/vault"
)

// Trust is the trust level of a device (SPEC.md §14).
type Trust int

const (
	Trusted Trust = iota
	Untrusted
)

func (t Trust) String() string {
	if t == Untrusted {
		return "untrusted"
	}
	return "trusted"
}

// ParseTrust parses the configuration spelling. What it cannot read is never
// taken for the level that gives access.
func ParseTrust(s string) (Trust, error) {
	switch s {
	case "", "trusted":
		return Trusted, nil
	case "untrusted":
		return Untrusted, nil
	}
	return Untrusted, fmt.Errorf("unknown trust level %q", s)
}

// Device is a known peer.
type Device struct {
	ID        identity.DeviceID
	Name      string
	Addresses []string
	Trust     Trust
	Hub       bool
}

// FolderSpec is a folder's configuration as the model needs it.
type FolderSpec struct {
	Engine  engine.Config
	Devices []identity.DeviceID
	// Held: registered without exchanging anything (see SetHeld).
	Held bool
	// Limit: file size limit from the start (see SetSizeLimit).
	Limit int64
}

// PeerConn is an authenticated connection to a device.
type PeerConn interface {
	DeviceID() identity.DeviceID
	// Send queues a message. It may block for backpressure.
	Send(*pb.Message) error
	// RequestBlock sends a block request and waits for its response, or
	// until ctx ends (the folder is stopped or paused). It does not wait
	// for a device that went silent.
	RequestBlock(ctx context.Context, req *pb.BlockRequest) (*pb.BlockResponse, error)
	Close(reason string)
	// RemoteAddr describes the transport address, for the API.
	RemoteAddr() string
}

// Event is published for the API, the panel and notifications.
type Event struct {
	Type    string            `json:"type"`
	Time    time.Time         `json:"time"`
	Folder  string            `json:"folder,omitempty"`
	Device  string            `json:"device,omitempty"`
	Name    string            `json:"name,omitempty"`
	Message string            `json:"message,omitempty"`
	Count   int               `json:"count,omitempty"`
	Data    map[string]string `json:"data,omitempty"`
}

// Hooks lets the host (daemon, simulator, mobile) react to model activity.
type Hooks struct {
	// FolderNeedsPull is called when remote changes may require a pull.
	FolderNeedsPull func(folder string)
	// Event receives every published event. Must not block.
	Event func(Event)
	// Async runs fn, possibly in another goroutine. The simulator runs it
	// inline to stay deterministic.
	Async func(fn func())
	// Statements receives signed statements from a peer (announcements,
	// revocations), alone or carried by a cluster configuration.
	Statements func(from identity.DeviceID, sts []*pb.SignedStatement)
	// GroupStatements returns the statements to include in every cluster
	// configuration.
	GroupStatements func() []*pb.SignedStatement
	// FolderKeys receives the folder keys sent by a peer for a folder
	// configured here.
	FolderKeys func(from identity.DeviceID, folder string, keys []*pb.FolderKey, generation uint32)
	// KeysFor returns the keys of a folder to send to a device (none for an
	// untrusted device).
	KeysFor func(to identity.DeviceID, folder string) ([]*pb.FolderKey, uint32)
	// Advertise returns what this device says of itself in every cluster
	// configuration: its public addresses and whether it is a hub.
	Advertise func() (addresses []string, hub bool)
	// Advertised receives what a peer says of itself.
	Advertised func(from identity.DeviceID, addresses []string, hub bool)
	// Keyring returns every known key of a folder (nil if none): it seals
	// entries for untrusted nodes and opens what they send back.
	Keyring func(folder string) *vault.Keyring
	// FolderOffered is called when a peer lists a folder that is not shared
	// with it here (an untrusted node adds it as a vault).
	FolderOffered func(from identity.DeviceID, folder string)
	// RecoveryRecords receives the recovery records a peer knows.
	RecoveryRecords func(from identity.DeviceID, records []*pb.RecoveryRecord)
	// Records returns the recovery records to include in every cluster
	// configuration sent to a device.
	Records func(to identity.DeviceID) []*pb.RecoveryRecord
	// PurgeAsked is called on an untrusted node before it forgets the keys
	// that a device names. After an error, it forgets none.
	PurgeAsked func(from identity.DeviceID, vp *pb.VaultPurge) error
	// Shares returns every folder of this device, with the devices it shares
	// each one with, whether the folder is open or not (default: those
	// registered here).
	Shares func() map[string][]identity.DeviceID
}

// Unannounced lists the files of a folder that could not be announced to
// another device it is shared with, by name: an entry too large for a message,
// or a content that cannot be read to be sealed. The first ones only.
func (m *Model) Unannounced(folder string) []engine.FileError {
	m.mu.Lock()
	f := m.folders[folder]
	m.mu.Unlock()
	if f == nil || f.eng == nil {
		return nil
	}
	list, err := f.eng.DB().Unsent(f.spec.Devices, maxUnannounced)
	if err != nil {
		m.log.Warn("entries not sent", "folder", folder, "err", err)
	}
	var out []engine.FileError
	for _, u := range list {
		out = append(out, engine.FileError{Name: u.Name, Message: u.Reason, Time: u.Since})
	}
	return out
}

const maxUnannounced = 1000

type folder struct {
	spec  FolderSpec
	eng   *engine.Folder // nil for a vault
	vault *vault.Folder  // set on an untrusted node
	// held: not exchanged with anyone for now (network policy, SPEC.md
	// §10); peers keep what they know and resume where they stopped.
	held bool
	// limit: files larger than this are neither pulled nor served for now
	// (0: no limit, limits.go).
	limit  int64
	noting sync.Mutex // see noteShare
	// For untrusted nodes (sealed.go). sealing is held while files are read
	// to be sealed; unknown: a node asked for a block that is not recorded
	// here; searched: the key for which the files were then gone through.
	sealing  sync.Mutex
	unknown  bool
	searched []byte
}

// peer is a connected device.
type peer struct {
	conn  PeerConn
	since time.Time

	// listed: the folders of its last cluster configuration, nil before the
	// first one. shared: every folder it says it shares with this device,
	// those it cannot exchange for now included; nil when it does not say
	// (0.14.4 and before).
	listed map[string]*listing
	shared map[string]bool

	// told: the folders of the last configuration sent to it, with their
	// index IDs. order holds back the updates of an index while a
	// configuration goes.
	told  map[string]string
	order sync.Mutex
	// due: a configuration is to be sent; configuring: a goroutine is at it.
	due, configuring bool
	// resend: folders for which the next configuration asks the peer for its
	// index again; asked: those for which it was asked, until an update that
	// follows what is known arrives.
	resend, asked map[string]bool
	// ignored: the last number of the updates that were not taken, because
	// the folder was not here or because of unrecorded (follows).
	ignored map[string]uint64
	// unrecorded: why the updates of a folder are left aside for now
	// (unrecorded.go).
	unrecorded map[string]error

	// words: what is broadcast and not sent to it yet; talking: a goroutine
	// is at it (Broadcast).
	words   []*pb.Message
	talking bool

	// sent: how far the index of each folder was sent, for those it takes;
	// starts counts the times one was started. sending: the folders whose
	// index is being sent, true when there may be more by now.
	sent    map[string]position
	starts  int
	sending map[string]bool

	// With an untrusted node (sealed.go), per folder: when what could not be
	// sent was last tried again, what was last checked for a purge, and when
	// its index was last read again for the conflicts it holds.
	retried map[string]time.Time
	checked map[string]string
	reread  map[string]time.Time
}

func newPeer(c PeerConn, now time.Time) *peer {
	return &peer{
		conn: c, since: now,
		resend: map[string]bool{}, asked: map[string]bool{}, ignored: map[string]uint64{}, unrecorded: map[string]error{},
		told: map[string]string{}, sent: map[string]position{}, sending: map[string]bool{},
		retried: map[string]time.Time{}, checked: map[string]string{}, reread: map[string]time.Time{},
	}
}

// Model is the state of one device.
type Model struct {
	me    identity.DeviceID
	name  string
	now   func() time.Time
	hooks Hooks
	log   *slog.Logger

	mu      sync.Mutex
	devices map[identity.DeviceID]*Device
	folders map[string]*folder
	peers   map[identity.DeviceID]*peer
	left    map[identity.DeviceID]*peer // see lastSaid
	seen    map[identity.DeviceID]time.Time
	// receiving: see lockReceiving.
	receiving map[identity.DeviceID]*sync.Mutex
	// offered: folders peers list that are not configured here, ignored
	// ones included (kept to accept them later with the right devices).
	offered map[string]OfferedFolder
	// ignored: offered folders the person does not want proposed again.
	ignored map[string]bool
	// vstats: per folder and untrusted node, what reading it found.
	vstats map[string]map[identity.DeviceID]*VaultPeer
	// corrupt: stored encrypted blocks already reported corrupt (folder,
	// block ID).
	corrupt map[string]bool

	activity atomic.Uint64
}

// OfferedFolder is a folder a peer shares with us that is not configured.
type OfferedFolder struct {
	ID     string    `json:"id"`
	Label  string    `json:"label"`
	Device string    `json:"device"`
	Time   time.Time `json:"time"`
}

// New creates a model for device me.
func New(me identity.DeviceID, name string, now func() time.Time, hooks Hooks, log *slog.Logger) *Model {
	if now == nil {
		now = time.Now
	}
	if hooks.Async == nil {
		hooks.Async = func(fn func()) { go fn() }
	}
	if hooks.FolderNeedsPull == nil {
		hooks.FolderNeedsPull = func(string) {}
	}
	if hooks.Event == nil {
		hooks.Event = func(Event) {}
	}
	if hooks.Statements == nil {
		hooks.Statements = func(identity.DeviceID, []*pb.SignedStatement) {}
	}
	if hooks.GroupStatements == nil {
		hooks.GroupStatements = func() []*pb.SignedStatement { return nil }
	}
	if hooks.FolderKeys == nil {
		hooks.FolderKeys = func(identity.DeviceID, string, []*pb.FolderKey, uint32) {}
	}
	if hooks.Advertise == nil {
		hooks.Advertise = func() ([]string, bool) { return nil, false }
	}
	if hooks.Advertised == nil {
		hooks.Advertised = func(identity.DeviceID, []string, bool) {}
	}
	if hooks.KeysFor == nil {
		hooks.KeysFor = func(identity.DeviceID, string) ([]*pb.FolderKey, uint32) { return nil, 0 }
	}
	if hooks.Keyring == nil {
		hooks.Keyring = func(string) *vault.Keyring { return nil }
	}
	if hooks.FolderOffered == nil {
		hooks.FolderOffered = func(identity.DeviceID, string) {}
	}
	if hooks.RecoveryRecords == nil {
		hooks.RecoveryRecords = func(identity.DeviceID, []*pb.RecoveryRecord) {}
	}
	if hooks.Records == nil {
		hooks.Records = func(identity.DeviceID) []*pb.RecoveryRecord { return nil }
	}
	if hooks.PurgeAsked == nil {
		hooks.PurgeAsked = func(identity.DeviceID, *pb.VaultPurge) error { return nil }
	}
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	m := &Model{
		me: me, name: name, now: now, hooks: hooks, log: log,
		devices:   map[identity.DeviceID]*Device{},
		folders:   map[string]*folder{},
		peers:     map[identity.DeviceID]*peer{},
		left:      map[identity.DeviceID]*peer{},
		seen:      map[identity.DeviceID]time.Time{},
		receiving: map[identity.DeviceID]*sync.Mutex{},
		offered:   map[string]OfferedFolder{},
		ignored:   map[string]bool{},
		vstats:    map[string]map[identity.DeviceID]*VaultPeer{},
	}
	if hooks.Shares == nil {
		m.hooks.Shares = m.registered
	}
	return m
}

// ID returns this device's ID.
func (m *Model) ID() identity.DeviceID { return m.me }

// Name returns this device's name.
func (m *Model) Name() string { return m.name }

func (m *Model) publish(e Event) {
	if e.Time.IsZero() {
		e.Time = m.now()
	}
	m.hooks.Event(e)
}

// ---------------------------------------------------------------- devices

// SetDevice adds or updates a known device.
func (m *Model) SetDevice(d Device) {
	m.mu.Lock()
	defer m.mu.Unlock()
	cp := d
	cp.Addresses = slices.Clone(d.Addresses)
	m.devices[d.ID] = &cp
}

// RemoveDevice forgets a device and closes its connection.
func (m *Model) RemoveDevice(id identity.DeviceID) {
	m.mu.Lock()
	p := m.peers[id]
	delete(m.devices, id)
	delete(m.left, id)
	var folders []*folder
	for fid, f := range m.folders {
		f.spec.Devices = slices.DeleteFunc(slices.Clone(f.spec.Devices), func(d identity.DeviceID) bool { return d == id })
		folders = append(folders, f)
		delete(m.vstats[fid], id)
	}
	m.withdrawOffersLocked(id, nil)
	m.mu.Unlock()
	if p != nil {
		p.conn.Close("device removed")
	}
	// An update being recorded comes first; none is taken from now on.
	defer m.lockReceiving(id)()
	for _, f := range folders {
		m.forget(f, id)
	}
}

// forget drops what a device that a folder is not shared with announced of
// it: with nobody to give it, it would stay needed for good.
func (m *Model) forget(f *folder, dev identity.DeviceID) {
	err := f.dropRemote(dev)
	if err == nil && f.eng != nil {
		// It may come back with another trust, under which what it said of
		// the folder would mean something else.
		f.noting.Lock()
		err = f.eng.DB().SetMeta(shareMeta(dev), nil)
		f.noting.Unlock()
	}
	if err != nil {
		m.log.Error("forget the index of a device", "folder", f.spec.Engine.ID, "device", dev.Short(), "err", err)
	}
}

// Device returns a known device.
func (m *Model) Device(id identity.DeviceID) (Device, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	d, ok := m.devices[id]
	if !ok {
		return Device{}, false
	}
	return *d, true
}

// Devices lists known devices.
func (m *Model) Devices() []Device {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]Device, 0, len(m.devices))
	for _, d := range m.devices {
		out = append(out, *d)
	}
	slices.SortFunc(out, func(a, b Device) int { return bytes.Compare(a.ID[:], b.ID[:]) })
	return out
}

// IsKnown reports whether id may connect (used by the transport before any
// application message).
func (m *Model) IsKnown(id identity.DeviceID) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	_, ok := m.devices[id]
	return ok
}

// Connected reports whether a session with id is up.
func (m *Model) Connected(id identity.DeviceID) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	_, ok := m.peers[id]
	return ok
}

// PeerStatus describes a device for the API.
type PeerStatus struct {
	Device    Device
	Connected bool
	Address   string
	LastSeen  time.Time
	Since     time.Time
}

// PeerStatuses lists every known device with its connection state.
func (m *Model) PeerStatuses() []PeerStatus {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []PeerStatus
	for id, d := range m.devices {
		ps := PeerStatus{Device: *d, LastSeen: m.seen[id]}
		if p, ok := m.peers[id]; ok {
			ps.Connected, ps.Address, ps.Since = true, p.conn.RemoteAddr(), p.since
			ps.LastSeen = m.now()
		}
		out = append(out, ps)
	}
	slices.SortFunc(out, func(a, b PeerStatus) int { return bytes.Compare(a.Device.ID[:], b.Device.ID[:]) })
	return out
}

// SetLastSeen restores a persisted last-contact time.
func (m *Model) SetLastSeen(id identity.DeviceID, t time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if t.After(m.seen[id]) {
		m.seen[id] = t
	}
}

// LastSeen returns the last contact with a device.
func (m *Model) LastSeen(id identity.DeviceID) time.Time {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.peers[id]; ok {
		return m.now()
	}
	return m.seen[id]
}

// ---------------------------------------------------------------- folders

// AddFolder registers a folder whose engine is ready (Init done).
func (m *Model) AddFolder(spec FolderSpec, eng *engine.Folder) {
	m.addFolder(&folder{spec: spec, eng: eng, held: spec.Held, limit: spec.Limit})
}

// AddVault registers a folder kept as a vault by this untrusted node. The
// host calls LocalIndexChanged when the vault reports "vault-updated", as the
// engine does for a folder.
func (m *Model) AddVault(spec FolderSpec, v *vault.Folder) {
	spec.Engine.Type = engine.Vault
	m.addFolder(&folder{spec: spec, vault: v})
}

func (m *Model) addFolder(f *folder) {
	id := f.spec.Engine.ID
	devices, err := f.index().RemoteDevices()
	if err != nil {
		m.log.Error("devices of the index", "folder", id, "err", err)
	}
	forget := func(devices []identity.DeviceID) {
		for _, d := range devices {
			if !slices.Contains(f.spec.Devices, d) {
				m.forget(f, d)
			}
		}
	}
	forget(devices)
	forget(m.saying(f))
	m.mu.Lock()
	for d, p := range m.left {
		if !slices.Contains(f.spec.Devices, d) {
			delete(p.told, id) // shared with it again, it has yet to answer (OneSided)
		}
	}
	m.folders[id] = f
	delete(m.offered, id)
	peers := m.resumeLocked(f)
	m.mu.Unlock()
	for _, p := range peers {
		m.noteShare(p, f)
	}
	m.configure(peers...)
}

// connected lists the connected devices a folder is shared with (m.mu held).
func (m *Model) connected(f *folder) []*peer {
	var out []*peer
	for _, d := range f.spec.Devices {
		if p := m.peers[d]; p != nil {
			out = append(out, p)
		}
	}
	return out
}

// resumeLocked starts, or starts again, the exchange of a folder with the
// connected devices, which are to be configured next: they send again what
// came while the folder was not here, and get what they were not sent.
func (m *Model) resumeLocked(f *folder) []*peer {
	peers := m.connected(f)
	for _, p := range peers {
		delete(p.told, f.spec.Engine.ID)
		m.askLocked(p, f.spec.Engine.ID)
	}
	return peers
}

// SetHeld stops or resumes every exchange of a folder (network policy).
// While held, the folder is absent from the cluster configurations sent:
// peers stop sending and requesting, and keep what they know.
func (m *Model) SetHeld(folderID string, held bool) {
	m.mu.Lock()
	f := m.folders[folderID]
	if f == nil || f.held == held {
		m.mu.Unlock()
		return
	}
	f.held = held
	peers := m.connected(f)
	if !held {
		m.resumeLocked(f)
	}
	m.mu.Unlock()
	m.configure(peers...)
}

// Held reports whether a folder is held by the network policy.
func (m *Model) Held(folderID string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	f := m.folders[folderID]
	return f != nil && f.held
}

// SharingPeers lists the connected devices exchanging a folder with us now.
func (m *Model) SharingPeers(folderID string) []identity.DeviceID {
	m.mu.Lock()
	defer m.mu.Unlock()
	f := m.folders[folderID]
	if f == nil {
		return nil
	}
	var out []identity.DeviceID
	for _, d := range f.spec.Devices {
		if m.sharingLocked(d, folderID) && m.linkOf(f, d) != linkNone {
			out = append(out, d)
		}
	}
	return out
}

// sharingLocked reports whether a connected device shares a folder with
// us in its latest cluster configuration, in the form that goes with its
// trust: nothing is exchanged otherwise (m.mu held).
func (m *Model) sharingLocked(d identity.DeviceID, folderID string) bool {
	p, dev := m.peers[d], m.devices[d]
	if p == nil || dev == nil {
		return false
	}
	l := p.listed[folderID]
	return l != nil && !otherForm(l.Type, dev.Trust)
}

// RemoveFolder unregisters a folder. The caller closes its database. Unless
// it is about to start again, the devices that share it offer it from now on.
func (m *Model) RemoveFolder(id string) {
	m.mu.Lock()
	var peers []*peer
	if f := m.folders[id]; f != nil {
		peers = m.connected(f)
	}
	delete(m.folders, id)
	m.mu.Unlock()
	m.configure(peers...)
	if _, stays := m.hooks.Shares()[id]; stays {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	d, ok := m.offererLocked(id, m.me)
	if _, known := m.offered[id]; ok && !known && m.folders[id] == nil {
		m.offered[id] = OfferedFolder{ID: id, Label: m.peers[d].listed[id].label, Device: d.String(), Time: m.now()}
	}
}

// registered lists the folders registered here, with the devices they are
// shared with.
func (m *Model) registered() map[string][]identity.DeviceID {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := map[string][]identity.DeviceID{}
	for id, f := range m.folders {
		out[id] = f.spec.Devices
	}
	return out
}

// Folder returns a folder's engine (not for a vault).
func (m *Model) Folder(id string) (*engine.Folder, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	f, ok := m.folders[id]
	if !ok || f.eng == nil {
		return nil, false
	}
	return f.eng, true
}

// Vault returns a vault folder.
func (m *Model) Vault(id string) (*vault.Folder, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	f, ok := m.folders[id]
	if !ok || f.vault == nil {
		return nil, false
	}
	return f.vault, true
}

// FolderIDs lists configured folders.
func (m *Model) FolderIDs() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []string
	for id := range m.folders {
		out = append(out, id)
	}
	slices.Sort(out)
	return out
}

// FolderDevices lists the devices a folder is shared with.
func (m *Model) FolderDevices(id string) []identity.DeviceID {
	m.mu.Lock()
	defer m.mu.Unlock()
	if f, ok := m.folders[id]; ok {
		return slices.Clone(f.spec.Devices)
	}
	return nil
}

// Offered lists folders offered by peers and not configured here, except
// those ignored.
func (m *Model) Offered() []OfferedFolder {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []OfferedFolder
	for _, o := range m.offered {
		if !m.ignored[o.ID] {
			out = append(out, o)
		}
	}
	slices.SortFunc(out, func(a, b OfferedFolder) int { return bytes.Compare([]byte(a.ID), []byte(b.ID)) })
	return out
}

// Offer returns the offer of a folder, ignored or not.
func (m *Model) Offer(id string) (OfferedFolder, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	o, ok := m.offered[id]
	return o, ok
}

// SetIgnoredOffers sets the folders not to propose: Offered leaves them out
// and their offers make no event.
func (m *Model) SetIgnoredOffers(ids []string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ignored = map[string]bool{}
	for _, id := range ids {
		m.ignored[id] = true
	}
}

// withdrawOffersLocked forgets the offers device d made of folders it no
// longer lists (still; nil: none). Another trusted peer that still lists
// one takes the offer over.
func (m *Model) withdrawOffersLocked(d identity.DeviceID, still map[string]*listing) {
	for fid, o := range m.offered {
		if o.Device != d.String() || still[fid] != nil {
			continue
		}
		if other, ok := m.offererLocked(fid, d); ok {
			o.Device = other.String()
			m.offered[fid] = o
			continue
		}
		delete(m.offered, fid)
	}
}

// offererLocked finds a connected trusted peer, other than except, whose
// last cluster configuration lists folder: the one with the lowest ID.
func (m *Model) offererLocked(folder string, except identity.DeviceID) (id identity.DeviceID, ok bool) {
	for pid, p := range m.peers {
		if pid != except && p.listed[folder] != nil && m.isTrusted(pid) && (!ok || bytes.Compare(pid[:], id[:]) < 0) {
			id, ok = pid, true
		}
	}
	return id, ok
}

func (m *Model) isTrusted(id identity.DeviceID) bool {
	d := m.devices[id]
	return d != nil && d.Trust == Trusted
}

// linkKind is what a folder exchanges with a device.
type linkKind int

const (
	linkNone   linkKind = iota
	linkPlain           // between trusted devices: plaintext index and blocks
	linkSealed          // with an untrusted node: sealed entries, encrypted blocks
)

// linkOf tells how a folder is exchanged with a device (SPEC.md §14): in
// plaintext between trusted devices, sealed between a trusted device and an
// untrusted node, never between two untrusted nodes. Called with m.mu held.
func (m *Model) linkOf(f *folder, id identity.DeviceID) linkKind {
	d := m.devices[id]
	if d == nil || f.held || !slices.Contains(f.spec.Devices, id) {
		return linkNone
	}
	switch {
	case f.vault != nil && d.Trust == Trusted:
		return linkSealed
	case f.vault != nil:
		return linkNone
	case d.Trust == Trusted:
		return linkPlain
	}
	return linkSealed
}

// EngineEvent forwards an engine event: the host passes this method as the
// engine's event sink.
func (m *Model) EngineEvent(e engine.Event) {
	if e.Type == engine.EventLocalIndexChange {
		m.LocalIndexChanged(e.Folder)
		return
	}
	if e.Type == engine.EventItemSynced {
		return // too chatty for the event stream
	}
	if e.Type == engine.EventFileError {
		m.log.Warn("file in error", "folder", e.Folder, "name", e.Name, "err", e.Message)
	}
	m.publish(Event{Type: string(e.Type), Time: e.Time, Folder: e.Folder, Name: e.Name, Message: e.Message, Count: e.Count})
}

// LocalIndexChanged sends new local index entries of a folder to every
// connected peer sharing it.
func (m *Model) LocalIndexChanged(folderID string) {
	m.mu.Lock()
	var peers []*peer
	if f := m.folders[folderID]; f != nil {
		peers = m.connected(f)
	}
	m.mu.Unlock()
	for _, p := range peers {
		if _, _, _, ok := m.sending(p, folderID); ok {
			m.hooks.Async(func() { m.sendIndex(p, folderID) })
		}
	}
}

// ---------------------------------------------------------------- sessions

// OnConnected registers an authenticated connection and sends our cluster
// configuration. It returns false if a session with this device already
// exists (the caller closes the new connection).
func (m *Model) OnConnected(c PeerConn) bool {
	id := c.DeviceID()
	m.mu.Lock()
	if _, ok := m.devices[id]; !ok {
		m.mu.Unlock()
		c.Close("unknown device")
		return false
	}
	if _, dup := m.peers[id]; dup {
		m.mu.Unlock()
		return false
	}
	p := newPeer(c, m.now())
	m.peers[id] = p
	m.seen[id] = m.now()
	m.mu.Unlock()
	m.publish(Event{Type: "device-connected", Device: id.String(), Message: c.RemoteAddr()})
	m.configure(p)
	return true
}

// OnDisconnected unregisters a connection.
func (m *Model) OnDisconnected(c PeerConn, reason error) {
	id := c.DeviceID()
	m.mu.Lock()
	p, ok := m.peers[id]
	if !ok || p.conn != c {
		m.mu.Unlock()
		return
	}
	delete(m.peers, id)
	if p.listed != nil {
		m.left[id] = &peer{listed: p.listed, shared: p.shared, told: p.told}
	}
	m.seen[id] = m.now()
	m.mu.Unlock()
	msg := ""
	if reason != nil {
		msg = reason.Error()
	}
	m.publish(Event{Type: "device-disconnected", Device: id.String(), Message: msg})
}

func folderTypeToPB(t engine.FolderType) pb.FolderType {
	switch t {
	case engine.Vault:
		return pb.FolderType_VAULT
	case engine.SendOnly:
		return pb.FolderType_SEND_ONLY
	case engine.ReceiveOnly:
		return pb.FolderType_RECEIVE_ONLY
	}
	return pb.FolderType_SEND_RECEIVE
}

// OnMessage handles a message from an authenticated peer. Block requests
// are answered by the session through HandleBlockRequest instead.
func (m *Model) OnMessage(c PeerConn, msg *pb.Message) error {
	switch b := msg.Body.(type) {
	case *pb.Message_ClusterConfig:
		return m.handleClusterConfig(c, b.ClusterConfig)
	case *pb.Message_IndexUpdate:
		m.activity.Add(1)
		return m.handleIndexUpdate(c, b.IndexUpdate)
	case *pb.Message_SealedIndexUpdate:
		m.activity.Add(1)
		return m.handleSealedIndexUpdate(c, b.SealedIndexUpdate)
	case *pb.Message_VaultPurge:
		return m.handleVaultPurge(c, b.VaultPurge)
	case *pb.Message_DeviceAnnounce:
		m.hooks.Statements(c.DeviceID(), []*pb.SignedStatement{b.DeviceAnnounce.Statement})
		return nil
	case *pb.Message_DeviceRevoke:
		m.hooks.Statements(c.DeviceID(), []*pb.SignedStatement{b.DeviceRevoke.Statement})
		return nil
	case *pb.Message_Ping, *pb.Message_Close:
		return nil
	case *pb.Message_PairRequest:
		// The node answers it (docs/CRYPTO.md §5): nothing here is about it.
		return nil
	default:
		return fmt.Errorf("unexpected message %T", msg.Body)
	}
}

// indexBatch and indexBatchBytes bound the entries per IndexUpdate message:
// up to version 0.14.4, a device gives up on a message that takes more than
// two minutes to go through.
const (
	indexBatch      = 1000
	indexBatchBytes = 1 << 20
)

// sendPlainIndex sends local entries to a trusted device.
func (m *Model) sendPlainIndex(p *peer, folderID string) {
	dev := p.conn.DeviceID()
	skipped := false
	for {
		f, _, at, ok := m.sending(p, folderID)
		if !ok {
			return
		}
		files, err := f.eng.DB().LocalSince(at.sent, indexBatch)
		if err != nil {
			m.notRead(f, err)
			return
		}
		if len(files) == 0 {
			break
		}
		batch, last := m.plainBatch(f, dev, files)
		reached := at.reached
		if len(batch) > 0 {
			if err := m.sendUpdate(p, folderID, at.index, &pb.Message{Body: &pb.Message_IndexUpdate{IndexUpdate: &pb.IndexUpdate{
				Folder: folderID, IndexId: []byte(at.index), Files: batch, PrevSequence: proto.Uint64(reached),
			}}}); err != nil {
				return
			}
			reached = batch[len(batch)-1].Sequence
		}
		skipped = skipped || reached < last
		m.sentUpTo(p, folderID, at, last, reached)
	}
	if skipped {
		// The peer waits for the end of the index that was announced to it,
		// which will not come: it learns the real one.
		m.configure(p)
	}
}

// notRead reports that an index could not be read to be sent, unless the
// folder was stopped meanwhile.
func (m *Model) notRead(f *folder, err error) {
	id := f.spec.Engine.ID
	m.mu.Lock()
	stopped := m.folders[id] != f
	m.mu.Unlock()
	if !stopped {
		m.log.Error("read local index", "folder", id, "err", err)
	}
}

// maxPlainEntry bounds the entry of one file: with the rest of its message,
// it has to fit in a frame.
const maxPlainEntry = protocol.MaxMessageSize - 1<<10

// plainBatch takes the first of the given entries, as many as one message
// carries: an entry for a large file carries one hash per MiB. It returns
// the sequence number up to which they were dealt with. An entry that fits
// in no message is recorded as not sent and does not hold back the others.
func (m *Model) plainBatch(f *folder, dev identity.DeviceID, files []*pb.FileInfo) (batch []*pb.FileInfo, last uint64) {
	unsent := m.newUnsentNotes(f, dev)
	size := 0
	for _, fi := range files {
		n := proto.Size(fi)
		if len(batch) > 0 && size+n > indexBatchBytes {
			break
		}
		last = fi.Sequence
		if n > maxPlainEntry {
			unsent.note(fi.Name, "not sent to the other devices: the file is too large for one index entry")
			continue
		}
		unsent.note(fi.Name, "")
		batch = append(batch, fi)
		size += n
	}
	return batch, last
}

// unsentNotes records which entries could not be sent to a device, writing
// only what changes.
type unsentNotes struct {
	m     *Model
	f     *folder
	dev   identity.DeviceID
	known map[string]string
}

func (m *Model) newUnsentNotes(f *folder, dev identity.DeviceID) *unsentNotes {
	u := &unsentNotes{m: m, f: f, dev: dev, known: map[string]string{}}
	list, err := f.eng.DB().UnsentTo(dev)
	if err != nil {
		m.notRead(f, err)
	}
	for _, e := range list {
		u.known[e.Name] = e.Reason
	}
	return u
}

func (u *unsentNotes) note(name, reason string) error {
	if u.known[name] == reason {
		return nil
	}
	err := u.f.eng.DB().SetUnsent(u.dev, name, reason, u.m.now())
	if err != nil {
		u.m.log.Error("record entry not sent", "folder", u.f.spec.Engine.ID, "err", err)
		return err
	}
	u.known[name] = reason
	return nil
}

// HandleBlockRequest answers a block request from an authenticated peer.
func (m *Model) HandleBlockRequest(from identity.DeviceID, req *pb.BlockRequest) *pb.BlockResponse {
	resp := &pb.BlockResponse{Id: req.Id}
	m.mu.Lock()
	f, ok := m.folders[req.Folder]
	lk := linkNone
	if ok {
		lk = m.linkOf(f, from)
	}
	m.mu.Unlock()
	if req.Encrypted {
		if lk != linkSealed {
			resp.Error = pb.BlockError_BLOCK_NOT_SHARED
			return resp
		}
		data, err := m.encryptedBlock(f, req.Hash, req.Size)
		if err != nil {
			resp.Error = pb.BlockError_BLOCK_NOT_FOUND
			return resp
		}
		m.activity.Add(1)
		resp.Data = data
		return resp
	}
	if lk != linkPlain {
		resp.Error = pb.BlockError_BLOCK_NOT_SHARED
		return resp
	}
	// A file over this device's size limit is not served for now: peers
	// learnt the limit and do not ask, this covers one that just changed.
	if limit := m.SizeLimit(req.Folder); limit > 0 {
		if fi, err := f.eng.DB().Local(req.Name); err == nil && fi != nil && fi.Size > limit {
			resp.Error = pb.BlockError_BLOCK_BUSY
			return resp
		}
	}
	data, err := f.eng.ReadBlock(req.Name, req.Offset, req.Size, req.Hash)
	if errors.Is(err, engine.ErrOutdated) {
		m.hooks.FolderNeedsPull(req.Folder) // which starts with the scan it needs
	}
	if err != nil {
		resp.Error = pb.BlockError_BLOCK_NOT_FOUND
		return resp
	}
	m.activity.Add(1)
	resp.Data = data
	return resp
}

// Broadcast sends a message to every connected peer except one. Each peer gets
// what is broadcast in the order of the calls: a revocation comes before the
// announcement that lifts it, which would be refused otherwise.
func (m *Model) Broadcast(msg *pb.Message, except identity.DeviceID) {
	m.mu.Lock()
	var idle []*peer
	for id, p := range m.peers {
		if id == except {
			continue
		}
		p.words = append(p.words, msg)
		if !p.talking {
			p.talking = true
			idle = append(idle, p)
		}
	}
	m.mu.Unlock()
	for _, p := range idle {
		m.hooks.Async(func() {
			for msg := m.nextWord(p); msg != nil; msg = m.nextWord(p) {
				if err := p.conn.Send(msg); err != nil {
					m.log.Debug("broadcast", "device", p.conn.DeviceID().Short(), "err", err)
				}
			}
		})
	}
}

// nextWord takes the next message broadcast to a peer, nil if there is none.
func (m *Model) nextWord(p *peer) *pb.Message {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(p.words) == 0 {
		p.talking = false
		return nil
	}
	msg := p.words[0]
	p.words = p.words[1:]
	return msg
}

// ResendClusterConfig sends a fresh cluster configuration to every connected
// peer (folder keys or statements changed).
func (m *Model) ResendClusterConfig() {
	m.mu.Lock()
	peers := slices.Collect(maps.Values(m.peers))
	m.mu.Unlock()
	slices.SortFunc(peers, func(a, b *peer) int {
		x, y := a.conn.DeviceID(), b.conn.DeviceID()
		return bytes.Compare(x[:], y[:])
	})
	m.configure(peers...)
}

// ---------------------------------------------------------------- blocks

// Fetch implements engine.BlockSource over the connected peers.
func (m *Model) Fetch(ctx context.Context, devices []identity.DeviceID, folder, name string, off int64, size uint32, hash []byte) ([]byte, error) {
	m.mu.Lock()
	var trusted, nodes []fetcher
	f := m.folders[folder]
	req := &pb.BlockRequest{Folder: folder, Name: name, Offset: off, Size: size, Hash: hash}
	for _, d := range devices {
		p, ok := m.peers[d]
		if !ok || f == nil || !m.sharingLocked(d, folder) {
			continue
		}
		c := p.conn
		switch m.linkOf(f, d) {
		case linkPlain:
			trusted = append(trusted, func() ([]byte, bool, bool) {
				resp, err := c.RequestBlock(ctx, req)
				if err != nil {
					return nil, false, false
				}
				return resp.Data, resp.Error == pb.BlockError_BLOCK_BUSY, resp.Error == pb.BlockError_BLOCK_OK
			})
		case linkSealed:
			// Untrusted nodes come last: a trusted device serves plaintext
			// without decryption, and a node may withhold data.
			nodes = append(nodes, func() ([]byte, bool, bool) { return m.fetchFromNode(ctx, c, f, name, off, size, hash) })
		}
	}
	m.mu.Unlock()
	if data, ok := fetchRetrying(ctx, append(trusted, nodes...)); ok {
		m.activity.Add(1)
		return data, nil
	}
	if err := ctx.Err(); err != nil {
		return nil, err // stopped, not without a source
	}
	return nil, engine.ErrNoSource
}

// fetcher tries one source of a block: data, whether the source is busy,
// and whether it succeeded.
type fetcher func() (data []byte, busy, ok bool)

// fetchRetrying tries every source in order; a busy source is retried a few
// times with a growing pause, any other failure moves on to the next.
func fetchRetrying(ctx context.Context, sources []fetcher) ([]byte, bool) {
	for attempt := 0; attempt < 5 && len(sources) > 0 && ctx.Err() == nil; attempt++ {
		busy := false
		for _, s := range sources {
			data, b, ok := s()
			if ok {
				return data, true
			}
			busy = busy || b
		}
		if !busy {
			break
		}
		select {
		case <-ctx.Done():
		case <-time.After(time.Duration(attempt+1) * 200 * time.Millisecond):
		}
	}
	return nil, false
}

// ---------------------------------------------------------------- helpers

// NeedSources counts, for the devices of a folder that exchange nothing with
// this one now, the needed items that they have; for those that exchange
// files only up to a size for now (a phone on mobile data), the larger ones.
// Used for "waiting for an absent device".
func (m *Model) NeedSources(folderID string) (map[identity.DeviceID]int, error) {
	m.mu.Lock()
	f, ok := m.folders[folderID]
	absent := map[identity.DeviceID]int64{} // and the limit of those that have one
	if ok {
		// A connected device that does not share the folder for now
		// (network policy) is as absent as a disconnected one.
		for _, d := range f.spec.Devices {
			if !m.sharingLocked(d, folderID) {
				absent[d] = 0
			} else if l := m.peerLimitLocked(d, folderID); l > 0 {
				absent[d] = l
			}
		}
	}
	m.mu.Unlock()
	if !ok {
		return nil, fmt.Errorf("unknown folder %s", folderID)
	}
	waiting := map[identity.DeviceID]int{}
	if f.eng == nil {
		return waiting, nil
	}
	for d, limit := range absent {
		within, beyond, err := f.eng.DB().NeedsFrom(d, limit)
		if err != nil {
			return nil, err
		}
		if limit > 0 {
			within = 0
		}
		if n := within + beyond; n > 0 {
			waiting[d] = n
		}
	}
	return waiting, nil
}
