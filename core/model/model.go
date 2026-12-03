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
	"time"

	"google.golang.org/protobuf/proto"

	"hlekkr/core/engine"
	"hlekkr/core/identity"
	"hlekkr/core/index"
	"hlekkr/core/protocol/pb"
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
}

type folder struct {
	spec FolderSpec
	eng  *engine.Folder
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
	offered map[string]OfferedFolder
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
	for _, f := range m.folders {
		f.spec.Devices = slices.DeleteFunc(f.spec.Devices, func(d identity.DeviceID) bool { return d == id })
		engines = append(engines, f.eng)
	}
	m.mu.Unlock()
	if p != nil {
		p.conn.Close("device removed")
	}
	for _, e := range engines {
		e.DropRemote(id)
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
	m.mu.Lock()
	m.folders[spec.Engine.ID] = &folder{spec: spec, eng: eng}
	delete(m.offered, spec.Engine.ID)
	var conns []*peer
	for _, d := range spec.Devices {
		if p, ok := m.peers[d]; ok {
			conns = append(conns, p)
		}
	}
	m.mu.Unlock()
	// Peers already connected learn about the folder through a new cluster
	// configuration; if a peer already offered it, sending our index starts
	// now from what its last configuration said it has.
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

// Folder returns a folder's engine.
func (m *Model) Folder(id string) (*engine.Folder, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	f, ok := m.folders[id]
	if !ok {
		return nil, false
	}
	return f.eng, true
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

// Offered lists folders offered by peers and not configured here.
func (m *Model) Offered() []OfferedFolder {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []OfferedFolder
	for _, o := range m.offered {
		out = append(out, o)
	}
	slices.SortFunc(out, func(a, b OfferedFolder) int { return bytes.Compare([]byte(a.ID), []byte(b.ID)) })
	return out
}

// sharedWith reports whether a folder's data may be exchanged with a device.
// Never with an untrusted device: it will only get sealed data, in vault
// mode (SPEC.md §14, phase 4). Called with m.mu held.
func (m *Model) sharedWith(f *folder, id identity.DeviceID) bool {
	if d := m.devices[id]; d == nil || d.Trust != Trusted {
		return false
	}
	return slices.Contains(f.spec.Devices, id)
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
				if _, shared := p.sent[folderID]; shared {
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
	m.peers[id] = &peer{conn: c, since: m.now(), sent: map[string]uint64{}}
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
	for fid, f := range m.folders {
		if m.sharedWith(f, id) {
			list = append(list, fl{fid, f})
		}
	}
	m.mu.Unlock()
	slices.SortFunc(list, func(a, b fl) int { return bytes.Compare([]byte(a.id), []byte(b.id)) })
	for _, x := range list {
		db := x.f.eng.DB()
		peerIdx, peerSeq, err := db.RemoteState(id)
		if err != nil {
			m.log.Error("remote state", "folder", x.id, "err", err)
			continue
		}
		cf := &pb.ClusterFolder{
			Id:              x.id,
			Label:           x.f.spec.Engine.Label,
			Type:            folderTypeToPB(x.f.spec.Engine.Type),
			IndexId:         db.IndexID(),
			PeerIndexId:     peerIdx,
			PeerMaxSequence: peerSeq,
		}
		cf.Keys, cf.KeyGeneration = m.hooks.KeysFor(id, x.id)
		for _, d := range x.f.spec.Devices {
			cf.Devices = append(cf.Devices, bytes.Clone(d[:]))
		}
		cc.Folders = append(cc.Folders, cf)
	}
	cc.Statements = m.hooks.GroupStatements()
	cc.Addresses, cc.Hub = m.hooks.Advertise()
	if err := c.Send(&pb.Message{Body: &pb.Message_ClusterConfig{ClusterConfig: cc}}); err != nil {
		m.log.Debug("send cluster config", "device", id.Short(), "err", err)
	}
}

func folderTypeToPB(t engine.FolderType) pb.FolderType {
	switch t {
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
		return m.handleIndexUpdate(c, b.IndexUpdate)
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
	var drops []*engine.Folder
	remoteFolders := map[string]bool{}
	for _, cf := range cc.Folders {
		remoteFolders[cf.Id] = true
		f, ok := m.folders[cf.Id]
		if !ok {
			if _, known := m.offered[cf.Id]; !known {
				m.offered[cf.Id] = OfferedFolder{ID: cf.Id, Label: cf.Label, Device: id.String(), Time: m.now()}
				defer m.publish(Event{Type: "folder-offered", Folder: cf.Id, Device: id.String(), Message: cf.Label})
			}
			continue
		}
		if !m.sharedWith(f, id) {
			continue
		}
		if len(cf.Keys) > 0 {
			received = append(received, keys{cf.Id, cf.Keys, cf.KeyGeneration})
		}
		if _, started := p.sent[cf.Id]; started {
			continue
		}
		// The peer reset its index: forget what it announced before.
		if storedIdx, _, err := f.eng.DB().RemoteState(id); err == nil && storedIdx != nil && !bytes.Equal(storedIdx, cf.IndexId) {
			drops = append(drops, f.eng)
		}
		seq := cf.PeerMaxSequence
		if !bytes.Equal(cf.PeerIndexId, f.eng.DB().IndexID()) {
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
	}
	for _, k := range received {
		m.hooks.FolderKeys(id, k.folder, k.keys, k.gen)
	}
	for _, e := range drops {
		if err := e.DropRemote(id); err != nil {
			return err
		}
	}
	for _, s := range starts {
		folderID := s.folder
		m.hooks.Async(func() { m.sendIndex(p, folderID) })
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
	for {
		m.mu.Lock()
		f, ok := m.folders[folderID]
		from, shared := p.sent[folderID]
		cur, live := m.peers[p.conn.DeviceID()]
		m.mu.Unlock()
		if !ok || !shared || !live || cur != p {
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
	shared := ok && m.sharedWith(f, id)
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
	shared := ok && m.sharedWith(f, from)
	m.mu.Unlock()
	if !shared || req.Encrypted {
		resp.Error = pb.BlockError_BLOCK_NOT_SHARED
		return resp
	}
	data, err := f.eng.ReadBlock(req.Name, req.Offset, req.Size, req.Hash)
	if err != nil {
		resp.Error = pb.BlockError_BLOCK_NOT_FOUND
		return resp
	}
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
	var conns []PeerConn
	for _, d := range devices {
		if p, ok := m.peers[d]; ok {
			conns = append(conns, p.conn)
		}
	}
	m.mu.Unlock()
	if len(conns) == 0 {
		return nil, engine.ErrNoSource
	}
	req := &pb.BlockRequest{Folder: folder, Name: name, Offset: off, Size: size, Hash: hash}
	// A busy peer is retried a few times with a growing pause; any other
	// failure moves on to the next device.
	for attempt := 0; attempt < 5; attempt++ {
		busy := false
		for _, c := range conns {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			resp, err := c.RequestBlock(ctx, req)
			cancel()
			if err != nil {
				continue
			}
			switch resp.Error {
			case pb.BlockError_BLOCK_OK:
				return resp.Data, nil
			case pb.BlockError_BLOCK_BUSY:
				busy = true
			}
		}
		if !busy {
			break
		}
		time.Sleep(time.Duration(attempt+1) * 200 * time.Millisecond)
	}
	return nil, engine.ErrNoSource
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
	if ok {
		for _, d := range f.spec.Devices {
			if _, connected := m.peers[d]; !connected {
				absent = append(absent, d)
			}
		}
	}
	m.mu.Unlock()
	if !ok {
		return nil, fmt.Errorf("unknown folder %s", folderID)
	}
	waiting = map[identity.DeviceID]int{}
	if len(absent) == 0 {
		return waiting, nil
	}
	needed, err := f.eng.DB().NeededFrom(absent)
	if err != nil {
		return nil, err
	}
	for _, n := range needed {
		for _, r := range n.Remotes {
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
