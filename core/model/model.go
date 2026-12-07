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
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"google.golang.org/protobuf/proto"

	"hlekkr/core/engine"
	"hlekkr/core/identity"
	"hlekkr/core/index"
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

// ParseTrust parses the configuration spelling.
func ParseTrust(s string) (Trust, error) {
	switch s {
	case "", "trusted":
		return Trusted, nil
	case "untrusted":
		return Untrusted, nil
	}
	return 0, fmt.Errorf("unknown trust level %q", s)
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
	// RequestBlock sends a block request and waits for its response.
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
	// configuration.
	Records func() []*pb.RecoveryRecord
}

type folder struct {
	spec  FolderSpec
	eng   *engine.Folder // nil for a vault
	vault *vault.Folder  // set on an untrusted node
	// held: not exchanged with anyone for now (network policy, SPEC.md
	// §10); peers keep what they know and resume where they stopped.
	held bool
	// limit: files larger than this are neither pulled nor served for now
	// (0: no limit, limits.go).
	limit int64
}

type peer struct {
	conn       PeerConn
	since      time.Time
	ccReceived bool
	// lastCC is the peer's latest cluster configuration, replayed when a
	// folder it shares is added here afterwards.
	lastCC *pb.ClusterConfig
	// shared folders, with the last local sequence sent in this session
	sent   map[string]uint64
	sendMu sync.Mutex // serializes index sending to this peer
	// resend: folders for which the next cluster configuration asks the
	// peer (an untrusted node) for its whole index again.
	resend map[string]bool
	// purged: folders whose purge was asked of the peer (an untrusted
	// node) in this session.
	purged map[string]bool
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
	seen    map[identity.DeviceID]time.Time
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
		hooks.Records = func() []*pb.RecoveryRecord { return nil }
	}
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	return &Model{
		me: me, name: name, now: now, hooks: hooks, log: log,
		devices: map[identity.DeviceID]*Device{},
		folders: map[string]*folder{},
		peers:   map[identity.DeviceID]*peer{},
		seen:    map[identity.DeviceID]time.Time{},
		offered: map[string]OfferedFolder{},
		ignored: map[string]bool{},
		vstats:  map[string]map[identity.DeviceID]*VaultPeer{},
	}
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
	var engines []*engine.Folder
	var vaults []*vault.Folder
	for fid, f := range m.folders {
		f.spec.Devices = slices.DeleteFunc(f.spec.Devices, func(d identity.DeviceID) bool { return d == id })
		if f.vault != nil {
			vaults = append(vaults, f.vault)
		} else {
			engines = append(engines, f.eng)
		}
		delete(m.vstats[fid], id)
	}
	m.withdrawOffersLocked(id, nil)
	m.mu.Unlock()
	if p != nil {
		p.conn.Close("device removed")
	}
	for _, e := range engines {
		e.DropRemote(id)
	}
	for _, v := range vaults {
		v.Store().DropRemote(id)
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
	spec := f.spec
	m.mu.Lock()
	m.folders[spec.Engine.ID] = f
	delete(m.offered, spec.Engine.ID)
	var conns []*peer
	for _, d := range spec.Devices {
		if p, ok := m.peers[d]; ok {
			conns = append(conns, p)
		}
	}
	m.mu.Unlock()
	m.startExchange(conns)
}

// startExchange opens a folder's exchange with peers already connected:
// they learn about it through a new cluster configuration; if a peer
// already offered it, sending our index starts now from what its last
// configuration said it has.
func (m *Model) startExchange(conns []*peer) {
	for _, p := range conns {
		m.sendClusterConfig(p.conn)
		m.mu.Lock()
		cc := p.lastCC
		m.mu.Unlock()
		if cc != nil {
			if err := m.processClusterConfig(p.conn, cc, true); err != nil {
				m.log.Warn("replay cluster config", "device", p.conn.DeviceID().Short(), "err", err)
			}
		}
	}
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
	var conns []*peer
	for _, d := range f.spec.Devices {
		if p, ok := m.peers[d]; ok {
			conns = append(conns, p)
		}
	}
	m.mu.Unlock()
	if held {
		for _, p := range conns {
			m.sendClusterConfig(p.conn)
		}
		return
	}
	m.startExchange(conns)
	// Sessions that had started before the hold resume where they were.
	m.LocalIndexChanged(folderID)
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
// us in its latest cluster configuration (m.mu held).
func (m *Model) sharingLocked(d identity.DeviceID, folderID string) bool {
	p, ok := m.peers[d]
	if !ok {
		return false
	}
	_, ok = p.sent[folderID]
	return ok
}

// RemoveFolder unregisters a folder. The caller closes its database.
func (m *Model) RemoveFolder(id string) {
	m.mu.Lock()
	f := m.folders[id]
	delete(m.folders, id)
	var conns []*peer
	if f != nil {
		for _, d := range f.spec.Devices {
			if p, ok := m.peers[d]; ok {
				delete(p.sent, id)
				conns = append(conns, p)
			}
		}
	}
	m.mu.Unlock()
	for _, p := range conns {
		m.sendClusterConfig(p.conn)
	}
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
func (m *Model) withdrawOffersLocked(d identity.DeviceID, still map[string]bool) {
	for fid, o := range m.offered {
		if o.Device != d.String() || still[fid] {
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
// last cluster configuration lists folder.
func (m *Model) offererLocked(folder string, except identity.DeviceID) (identity.DeviceID, bool) {
	for pid, p := range m.peers {
		if pid == except || p.lastCC == nil {
			continue
		}
		if d := m.devices[pid]; d == nil || d.Trust != Trusted {
			continue
		}
		for _, cf := range p.lastCC.Folders {
			if cf.Id == folder {
				return pid, true
			}
		}
	}
	return identity.DeviceID{}, false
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
	m.publish(Event{Type: string(e.Type), Time: e.Time, Folder: e.Folder, Name: e.Name, Message: e.Message, Count: e.Count})
}

// LocalIndexChanged sends new local index entries of a folder to every
// connected peer sharing it.
func (m *Model) LocalIndexChanged(folderID string) {
	m.mu.Lock()
	f, ok := m.folders[folderID]
	var targets []*peer
	if ok {
		for _, d := range f.spec.Devices {
			if p, ok := m.peers[d]; ok && p.ccReceived {
				if _, shared := p.sent[folderID]; shared && m.linkOf(f, d) != linkNone {
					targets = append(targets, p)
				}
			}
		}
	}
	m.mu.Unlock()
	for _, p := range targets {
		m.hooks.Async(func() { m.sendIndex(p, folderID) })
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
	m.peers[id] = &peer{conn: c, since: m.now(), sent: map[string]uint64{}, resend: map[string]bool{}, purged: map[string]bool{}}
	m.seen[id] = m.now()
	m.mu.Unlock()
	m.publish(Event{Type: "device-connected", Device: id.String(), Message: c.RemoteAddr()})
	m.sendClusterConfig(c)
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
	m.seen[id] = m.now()
	m.mu.Unlock()
	msg := ""
	if reason != nil {
		msg = reason.Error()
	}
	m.publish(Event{Type: "device-disconnected", Device: id.String(), Message: msg})
}

func (m *Model) sendClusterConfig(c PeerConn) {
	id := c.DeviceID()
	m.mu.Lock()
	cc := &pb.ClusterConfig{DeviceName: m.name}
	type fl struct {
		id string
		f  *folder
	}
	var list []fl
	resend := map[string]bool{}
	for fid, f := range m.folders {
		if m.linkOf(f, id) != linkNone {
			list = append(list, fl{fid, f})
		}
	}
	if p := m.peers[id]; p != nil && p.conn == c {
		for fid := range p.resend {
			resend[fid] = true
		}
		clear(p.resend)
	}
	m.mu.Unlock()
	slices.SortFunc(list, func(a, b fl) int { return bytes.Compare([]byte(a.id), []byte(b.id)) })
	for _, x := range list {
		cf, err := m.clusterFolder(id, x.id, x.f)
		if err != nil {
			m.log.Error("remote state", "folder", x.id, "err", err)
			continue
		}
		if resend[x.id] {
			cf.Resend, cf.PeerMaxSequence = true, 0
		}
		cc.Folders = append(cc.Folders, cf)
	}
	cc.Statements = m.hooks.GroupStatements()
	cc.Recovery = m.hooks.Records()
	cc.Addresses, cc.Hub = m.hooks.Advertise()
	if err := c.Send(&pb.Message{Body: &pb.Message_ClusterConfig{ClusterConfig: cc}}); err != nil {
		m.log.Debug("send cluster config", "device", id.Short(), "err", err)
	}
}

// clusterFolder describes a folder for a peer. An untrusted node gets no
// label, no device list and no key, and sees an index ID tied to the
// current key.
func (m *Model) clusterFolder(to identity.DeviceID, id string, f *folder) (*pb.ClusterFolder, error) {
	cf := &pb.ClusterFolder{Id: id, Type: folderTypeToPB(f.spec.Engine.Type)}
	if f.vault != nil {
		st := f.vault.Store()
		peerIdx, peerSeq, err := st.RemoteState(to)
		if err != nil {
			return nil, err
		}
		retired, err := st.Retired()
		if err != nil {
			return nil, err
		}
		cf.IndexId, cf.PeerIndexId, cf.PeerMaxSequence, cf.RetiredKeys = st.IndexID(), peerIdx, peerSeq, retired
		return cf, nil
	}
	db := f.eng.DB()
	peerIdx, peerSeq, err := db.RemoteState(to)
	if err != nil {
		return nil, err
	}
	cf.PeerIndexId, cf.PeerMaxSequence = peerIdx, peerSeq
	m.mu.Lock()
	lk := m.linkOf(f, to)
	cf.MaxFileSize = uint64(max(f.limit, 0))
	m.mu.Unlock()
	if lk == linkSealed {
		cf.IndexId = m.sealedIndexID(f)
		return cf, nil
	}
	cf.IndexId = db.IndexID()
	cf.Label = f.spec.Engine.Label
	cf.Keys, cf.KeyGeneration = m.hooks.KeysFor(to, id)
	for _, d := range f.spec.Devices {
		cf.Devices = append(cf.Devices, bytes.Clone(d[:]))
	}
	return cf, nil
}

// indexIDOf is the index ID a peer knows this folder by.
func (m *Model) indexIDOf(f *folder, lk linkKind) []byte {
	switch {
	case f.vault != nil:
		return f.vault.Store().IndexID()
	case lk == linkSealed:
		return m.sealedIndexID(f)
	}
	return f.eng.DB().IndexID()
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
		// A device we already know tries to pair: it reads our cluster
		// configuration as "already paired" (docs/CRYPTO.md §5).
		return nil
	default:
		return fmt.Errorf("unexpected message %T", msg.Body)
	}
}

func (m *Model) handleClusterConfig(c PeerConn, cc *pb.ClusterConfig) error {
	return m.processClusterConfig(c, cc, false)
}

// processClusterConfig applies a peer's cluster configuration. A replay
// (folder added after the configuration was received) skips the statements:
// they were handled when the configuration arrived, and the replay may run
// while they are being applied.
func (m *Model) processClusterConfig(c PeerConn, cc *pb.ClusterConfig, replay bool) error {
	id := c.DeviceID()
	m.mu.Lock()
	p, ok := m.peers[id]
	if !ok || p.conn != c {
		m.mu.Unlock()
		return errors.New("cluster config from an unregistered session")
	}
	if d := m.devices[id]; d != nil && cc.DeviceName != "" && d.Name == "" {
		d.Name = cc.DeviceName
	}
	type start struct {
		folder string
		seq    uint64
	}
	type keys struct {
		folder string
		keys   []*pb.FolderKey
		gen    uint32
	}
	var starts []start
	var received []keys
	var drops []func() error
	var offers []string
	var relaxed []string // started folders whose size limit was lifted or raised
	peerTrusted := m.devices[id] != nil && m.devices[id].Trust == Trusted
	remoteFolders := map[string]bool{}
	for _, cf := range cc.Folders {
		remoteFolders[cf.Id] = true
		f, ok := m.folders[cf.Id]
		lk := linkNone
		if ok {
			lk = m.linkOf(f, id)
		}
		if lk == linkNone {
			offers = append(offers, cf.Id)
		}
		if !ok {
			// A folder offered by an untrusted node is not offered to the
			// user: its keys only ever come from trusted devices.
			if _, known := m.offered[cf.Id]; !known && peerTrusted {
				m.offered[cf.Id] = OfferedFolder{ID: cf.Id, Label: cf.Label, Device: id.String(), Time: m.now()}
				if !m.ignored[cf.Id] {
					defer m.publish(Event{Type: "folder-offered", Folder: cf.Id, Device: id.String(), Message: cf.Label})
				}
			}
			continue
		}
		if lk == linkNone {
			continue
		}
		if lk == linkPlain && len(cf.Keys) > 0 {
			received = append(received, keys{cf.Id, cf.Keys, cf.KeyGeneration})
		}
		if lk == linkSealed && f.vault == nil {
			m.vaultPeer(cf.Id, id).Retired = slices.Clone(cf.RetiredKeys)
		}
		if _, started := p.sent[cf.Id]; started && !cf.Resend {
			if old := m.peerLimitLocked(id, cf.Id); old > 0 && (cf.MaxFileSize == 0 || int64(min(cf.MaxFileSize, 1<<62)) > old) {
				relaxed = append(relaxed, cf.Id)
			}
			continue
		}
		// The peer reset its index: forget what it announced before.
		if f.vault != nil {
			st := f.vault.Store()
			if storedIdx, _, err := st.RemoteState(id); err == nil && storedIdx != nil && !bytes.Equal(storedIdx, cf.IndexId) {
				drops = append(drops, func() error { return st.DropRemote(id) })
			}
		} else if storedIdx, _, err := f.eng.DB().RemoteState(id); err == nil && storedIdx != nil && !bytes.Equal(storedIdx, cf.IndexId) {
			eng := f.eng
			drops = append(drops, func() error { return eng.ResetRemote(id) })
		}
		seq := cf.PeerMaxSequence
		if !bytes.Equal(cf.PeerIndexId, m.indexIDOf(f, lk)) {
			seq = 0
		}
		starts = append(starts, start{cf.Id, seq})
	}
	// Folders the peer no longer shares with us.
	for fid := range p.sent {
		if !remoteFolders[fid] {
			delete(p.sent, fid)
		}
	}
	// Nor offers: a folder stopped there is no longer proposed here.
	m.withdrawOffersLocked(id, remoteFolders)
	p.ccReceived = true
	p.lastCC = cc
	for _, s := range starts {
		p.sent[s.folder] = s.seq
	}
	m.mu.Unlock()
	if len(cc.Statements) > 0 && !replay {
		m.hooks.Statements(id, cc.Statements)
	}
	if !replay {
		m.hooks.Advertised(id, cc.Addresses, cc.Hub)
		if len(cc.Recovery) > 0 {
			m.hooks.RecoveryRecords(id, cc.Recovery)
		}
	}
	for _, k := range received {
		m.hooks.FolderKeys(id, k.folder, k.keys, k.gen)
	}
	for _, drop := range drops {
		if err := drop(); err != nil {
			return err
		}
	}
	if !replay {
		for _, fid := range offers {
			m.hooks.FolderOffered(id, fid)
		}
	}
	for _, fid := range relaxed {
		m.hooks.FolderNeedsPull(fid)
	}
	for _, s := range starts {
		folderID := s.folder
		m.hooks.Async(func() { m.sendIndex(p, folderID) })
		// The peer shares the folder (again): needs left without a source,
		// already in the index, can be served now rather than at the next
		// retry (the peer resends nothing it already announced).
		m.hooks.FolderNeedsPull(folderID)
	}
	return nil
}

// indexBatch and indexBatchBytes bound the entries per IndexUpdate message.
const (
	indexBatch      = 1000
	indexBatchBytes = 4 << 20
)

func (m *Model) sendIndex(p *peer, folderID string) {
	p.sendMu.Lock()
	defer p.sendMu.Unlock()
	m.mu.Lock()
	f, ok := m.folders[folderID]
	lk := linkNone
	if ok {
		lk = m.linkOf(f, p.conn.DeviceID())
	}
	m.mu.Unlock()
	switch {
	case lk == linkSealed && f.vault != nil:
		m.sendVaultIndex(p, folderID)
		return
	case lk == linkSealed:
		m.sendSealedIndex(p, folderID)
		return
	case lk == linkNone:
		return
	}
	for {
		m.mu.Lock()
		f, ok := m.folders[folderID]
		from, shared := p.sent[folderID]
		cur, live := m.peers[p.conn.DeviceID()]
		m.mu.Unlock()
		if !ok || !shared || !live || cur != p || f.eng == nil {
			return
		}
		files, err := f.eng.DB().LocalSince(from, indexBatch)
		if err != nil {
			m.log.Error("read local index", "folder", folderID, "err", err)
			return
		}
		if len(files) == 0 {
			return
		}
		// Keep each message well below the frame limit: an entry for a
		// large file carries one hash per MiB.
		size := 0
		for i, fi := range files {
			size += proto.Size(fi)
			if i > 0 && size > indexBatchBytes {
				files = files[:i]
				break
			}
		}
		msg := &pb.Message{Body: &pb.Message_IndexUpdate{IndexUpdate: &pb.IndexUpdate{
			Folder: folderID, IndexId: f.eng.DB().IndexID(), Files: files,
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

func (m *Model) handleIndexUpdate(c PeerConn, iu *pb.IndexUpdate) error {
	id := c.DeviceID()
	m.mu.Lock()
	f, ok := m.folders[iu.Folder]
	shared := ok && m.linkOf(f, id) == linkPlain
	m.mu.Unlock()
	if !shared {
		// Not an error: the folder may have just been removed here.
		return nil
	}
	if err := f.eng.ApplyRemote(id, iu.IndexId, iu.Files); err != nil {
		return err
	}
	m.hooks.FolderNeedsPull(iu.Folder)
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
	if err != nil {
		resp.Error = pb.BlockError_BLOCK_NOT_FOUND
		return resp
	}
	m.activity.Add(1)
	resp.Data = data
	return resp
}

// Broadcast sends a message to every connected peer except one.
func (m *Model) Broadcast(msg *pb.Message, except identity.DeviceID) {
	m.mu.Lock()
	var conns []PeerConn
	for id, p := range m.peers {
		if id != except {
			conns = append(conns, p.conn)
		}
	}
	m.mu.Unlock()
	for _, c := range conns {
		m.hooks.Async(func() {
			if err := c.Send(msg); err != nil {
				m.log.Debug("broadcast", "device", c.DeviceID().Short(), "err", err)
			}
		})
	}
}

// ResendClusterConfig sends a fresh cluster configuration to every connected
// peer (folder keys or statements changed).
func (m *Model) ResendClusterConfig() {
	m.mu.Lock()
	var conns []PeerConn
	for _, p := range m.peers {
		conns = append(conns, p.conn)
	}
	m.mu.Unlock()
	for _, c := range conns {
		m.hooks.Async(func() { m.sendClusterConfig(c) })
	}
}

// ---------------------------------------------------------------- blocks

// Fetch implements engine.BlockSource over the connected peers.
func (m *Model) Fetch(devices []identity.DeviceID, folder, name string, off int64, size uint32, hash []byte) ([]byte, error) {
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
				resp, err := requestBlock(c, req)
				if err != nil {
					return nil, false, false
				}
				return resp.Data, resp.Error == pb.BlockError_BLOCK_BUSY, resp.Error == pb.BlockError_BLOCK_OK
			})
		case linkSealed:
			// Untrusted nodes come last: a trusted device serves plaintext
			// without decryption, and a node may withhold data.
			nodes = append(nodes, func() ([]byte, bool, bool) { return m.fetchFromNode(c, f, name, off, size, hash) })
		}
	}
	m.mu.Unlock()
	if data, ok := fetchRetrying(append(trusted, nodes...)); ok {
		m.activity.Add(1)
		return data, nil
	}
	return nil, engine.ErrNoSource
}

// fetcher tries one source of a block: data, whether the source is busy,
// and whether it succeeded.
type fetcher func() (data []byte, busy, ok bool)

func requestBlock(c PeerConn, req *pb.BlockRequest) (*pb.BlockResponse, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	return c.RequestBlock(ctx, req)
}

// fetchRetrying tries every source in order; a busy source is retried a few
// times with a growing pause, any other failure moves on to the next.
func fetchRetrying(sources []fetcher) ([]byte, bool) {
	for attempt := 0; attempt < 5 && len(sources) > 0; attempt++ {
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
		time.Sleep(time.Duration(attempt+1) * 200 * time.Millisecond)
	}
	return nil, false
}

// ---------------------------------------------------------------- helpers

// NeedSources reports, for a folder, the devices whose entries are needed and
// which of them are disconnected; used for "waiting for an absent device".
//
// It runs on every status read: while every device of the folder is
// connected (a sync in progress) it reads nothing, and otherwise reads the
// entries of the absent devices in one query.
func (m *Model) NeedSources(folderID string) (waiting map[identity.DeviceID]int, err error) {
	m.mu.Lock()
	f, ok := m.folders[folderID]
	var absent []identity.DeviceID
	// limited: connected devices that exchange files only up to a size
	// for now (a phone on mobile data): absent for the larger ones.
	limited := map[identity.DeviceID]int64{}
	if ok {
		// A connected device that does not share the folder for now
		// (network policy) is as absent as a disconnected one.
		for _, d := range f.spec.Devices {
			if !m.sharingLocked(d, folderID) {
				absent = append(absent, d)
			} else if l := m.peerLimitLocked(d, folderID); l > 0 {
				absent, limited[d] = append(absent, d), l
			}
		}
	}
	m.mu.Unlock()
	if !ok {
		return nil, fmt.Errorf("unknown folder %s", folderID)
	}
	waiting = map[identity.DeviceID]int{}
	if len(absent) == 0 || f.eng == nil {
		return waiting, nil
	}
	needed, err := f.eng.DB().NeededFrom(absent)
	if err != nil {
		return nil, err
	}
	for _, n := range needed {
		for _, r := range n.Remotes {
			if l, ok := limited[r.Device]; ok && r.File.Size <= l {
				continue
			}
			if n.Local == nil {
				waiting[r.Device]++
				continue
			}
			if c := index.Compare(r.File.Version, n.Local.Version); c == index.Greater || c == index.Concurrent {
				waiting[r.Device]++
			}
		}
	}
	return waiting, nil
}
