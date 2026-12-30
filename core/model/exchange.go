package model

import (
	"bytes"
	"errors"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"hlekkr/core/identity"
	"hlekkr/core/index"
	"hlekkr/core/protocol"
	"hlekkr/core/protocol/pb"
)

// The exchange of a folder with a peer (docs/PROTOCOL.md). In its cluster
// configurations, each side tells the other which folders it shares with it,
// the ID of its index of each one, and what it received of the other's. Once
// both have listed a folder, each sends its index, after what the other has
// of it.

// ---------------------------------------------------------- what a peer says

// listing is a folder as the last cluster configuration of a peer lists it.
type listing struct {
	*pb.ClusterFolder
	label string // fit to be shown
	// heard: when something of its index last came, or was asked for.
	heard time.Time
	// came: an update did, which says more of the index than this
	// configuration (forgetOlder).
	came bool
	// keyed: the folder keys it carries were taken; again: the index is
	// asked for again, by this configuration or by an earlier one that found
	// the folder away.
	keyed, again bool
}

// indexEnd is where a peer says its index of a folder ends.
type indexEnd struct {
	indexID []byte
	last    uint64
}

// announced is where a peer says its index of a folder ends, if it does.
func (p *peer) announced(folder string) (end indexEnd, said bool) {
	l := p.listed[folder]
	if l == nil || l.MaxSequence == nil {
		return indexEnd{}, false
	}
	return indexEnd{indexID: l.IndexId, last: *l.MaxSequence}, true
}

// received is what a peer says it has of this device's index of a folder.
func (p *peer) received(folder string) indexEnd {
	l := p.listed[folder]
	if l == nil {
		return indexEnd{}
	}
	return indexEnd{indexID: l.PeerIndexId, last: l.PeerMaxSequence}
}

// indexWait is how long the rest of a peer's index is waited for, when
// nothing of it comes any more: a peer may announce more than it sends.
const indexWait = 10 * time.Minute

// IndexPending reports whether the index of a connected device is still
// being received for a folder: what is known of it is then incomplete. Always
// false for a device that does not say where its index ends, and for one of
// which nothing came for a while.
func (m *Model) IndexPending(folder string) bool {
	m.mu.Lock()
	f := m.folders[folder]
	pending := map[identity.DeviceID]indexEnd{}
	if f != nil && f.eng != nil {
		for _, d := range f.spec.Devices {
			p := m.peers[d]
			if !m.sharingLocked(d, folder) || m.linkOf(f, d) == linkNone {
				continue
			}
			if end, said := p.announced(folder); said && end.last > 0 && m.now().Sub(p.listed[folder].heard) < indexWait {
				pending[d] = end
			}
		}
	}
	m.mu.Unlock()
	for d, end := range pending {
		idx, seq, err := f.eng.DB().RemoteState(d)
		if err != nil || !bytes.Equal(idx, end.indexID) || seq < end.last {
			return true
		}
	}
	return false
}

// lastSaid returns a device with the last folders that it listed since this
// one started, nil if it listed none yet. It may have left since: what is wrong
// between the two still is, and does not come and go with the sessions of a
// phone that wakes up now and then.
func (m *Model) lastSaid(d identity.DeviceID) *peer {
	if p := m.peers[d]; p != nil && p.listed != nil {
		return p
	}
	return m.left[d]
}

// OneSided lists the devices this device shares a folder with and that do not
// share it back, by what they said last: nothing is exchanged with them, and
// neither side sees an error. A device of version 0.14.4 or before does not
// say: one that does not list the folder may only wait for its network, unless
// it is an untrusted node, whose vaults wait for none. One that has left has yet
// to answer for a folder shared with it since.
func (m *Model) OneSided(folder string) []identity.DeviceID {
	m.mu.Lock()
	defer m.mu.Unlock()
	f := m.folders[folder]
	if f == nil {
		return nil
	}
	var out []identity.DeviceID
	for _, d := range f.spec.Devices {
		p, lk := m.lastSaid(d), m.linkOf(f, d)
		if p == nil || lk == linkNone {
			continue
		}
		if _, told := p.told[folder]; !told && m.peers[d] != p {
			continue
		}
		back := p.shared[folder]
		if p.shared == nil {
			back = p.listed[folder] != nil || lk != linkSealed || f.vault != nil
		}
		if !back {
			out = append(out, d)
		}
	}
	return out
}

// OfferedBy lists the trusted devices that share with this one, by what they
// said last, a folder that it has and does not share with them.
func (m *Model) OfferedBy(folder string) []identity.DeviceID {
	m.mu.Lock()
	defer m.mu.Unlock()
	f := m.folders[folder]
	if f == nil || f.vault != nil {
		return nil // a node takes what it is offered
	}
	var out []identity.DeviceID
	for d := range m.devices {
		if p := m.lastSaid(d); p != nil && p.listed[folder] != nil && m.isTrusted(d) && !slices.Contains(f.spec.Devices, d) {
			out = append(out, d)
		}
	}
	slices.SortFunc(out, func(a, b identity.DeviceID) int { return bytes.Compare(a[:], b[:]) })
	return out
}

// handleClusterConfig applies what a peer says of itself, of the group and of
// the folders it shares with this device.
func (m *Model) handleClusterConfig(c PeerConn, cc *pb.ClusterConfig) error {
	id := c.DeviceID()
	m.mu.Lock()
	p := m.peers[id]
	m.mu.Unlock()
	if p == nil || p.conn != c {
		return nil // the session was replaced
	}
	// First: a device that the peer says revoked must not be given the
	// folder keys that come in the same message.
	if len(cc.Statements) > 0 {
		m.hooks.Statements(id, cc.Statements)
	}
	shares := m.hooks.Shares()

	var linked, others, relaxed []string
	var events []Event
	ignored := 0
	m.mu.Lock()
	d := m.devices[id]
	if d == nil || m.peers[id] != p {
		m.mu.Unlock()
		return nil // gone, maybe by these statements
	}
	if d.Name == "" {
		d.Name = protocol.Printable(cc.DeviceName, maxTextSize)
	}
	before := p.listed
	p.listed = map[string]*listing{}
	for _, cf := range cc.Folders {
		if !protocol.ValidFolderID(cf.Id) || p.listed[cf.Id] != nil || len(p.listed) == maxListed {
			ignored++
			continue
		}
		l := &listing{ClusterFolder: cf, label: protocol.Printable(cf.Label, maxTextSize), heard: m.now(), again: cf.Resend}
		if old := before[cf.Id]; old != nil {
			l.again = l.again || old.again
			// Up to version 0.14.4, a configuration can be late: the updates
			// that came say better which index the peer has.
			l.came = old.came && cc.Shared == nil
			if bytes.Equal(old.IndexId, l.IndexId) {
				l.heard = old.heard
			}
			if old.limit() > 0 && (l.limit() == 0 || l.limit() > old.limit()) {
				relaxed = append(relaxed, cf.Id)
			}
		}
		p.listed[cf.Id] = l
		f := m.folders[cf.Id]
		if f != nil && m.linkOf(f, id) != linkNone {
			linked = append(linked, cf.Id)
			continue
		}
		others = append(others, cf.Id)
		_, here := shares[cf.Id]
		_, known := m.offered[cf.Id]
		switch {
		case d.Trust != Trusted:
			// Not offered to the user: the keys of a folder only ever come
			// from trusted devices.
		case f == nil && !here && !known:
			m.offered[cf.Id] = OfferedFolder{ID: cf.Id, Label: l.label, Device: id.String(), Time: m.now()}
			if !m.ignored[cf.Id] {
				events = append(events, Event{Type: "folder-offered", Folder: cf.Id, Device: id.String(), Message: l.label})
			}
		case f != nil && f.eng != nil && before[cf.Id] == nil && !slices.Contains(f.spec.Devices, id):
			events = append(events, Event{Type: "share-one-sided", Folder: cf.Id, Device: id.String(),
				Message: "shares this folder, which is here but not shared with it"})
		}
	}
	if p.shared = nil; cc.Shared != nil {
		p.shared = map[string]bool{}
		for _, fid := range cc.Shared.Ids {
			if protocol.ValidFolderID(fid) && len(p.shared) < maxListed {
				p.shared[fid] = true
			}
		}
	}
	// What the peer no longer shares starts over if it does again.
	maps.DeleteFunc(p.sent, func(fid string, _ position) bool { return p.listed[fid] == nil })
	// Nor offers: a folder stopped there is no longer proposed here.
	m.withdrawOffersLocked(id, p.listed)
	here := slices.Collect(maps.Values(m.folders))
	m.mu.Unlock()

	if ignored > 0 {
		m.log.Warn("folders ignored: invalid ID, listed twice, or too many", "device", id.Short(), "count", ignored)
	}
	for _, e := range events {
		m.publish(e)
	}
	m.hooks.Advertised(id, cc.Addresses, cc.Hub)
	if len(cc.Recovery) > 0 {
		m.hooks.RecoveryRecords(id, cc.Recovery)
	}
	for _, f := range here {
		m.noteShare(p, f)
	}
	for _, fid := range linked {
		m.follow(p, fid)
	}
	for _, fid := range others {
		m.hooks.FolderOffered(id, fid)
	}
	for _, fid := range relaxed {
		m.hooks.FolderNeedsPull(fid)
	}
	return nil
}

// maxTextSize bounds the names and labels taken from another device, in
// bytes, and maxListed the folders: what it lists is kept with its session.
const (
	maxTextSize = 256
	maxListed   = 10_000
)

// ------------------------------------------------------ what a peer is told

// configure has a cluster configuration sent to peers. For each one, a single
// goroutine builds and sends them one after the other: the peer goes by the
// last one it reads. The caller waits for nobody, and what several of them
// change meanwhile goes in the same one.
func (m *Model) configure(peers ...*peer) {
	for _, p := range peers {
		m.mu.Lock()
		p.due = true
		busy := p.configuring
		p.configuring = true
		m.mu.Unlock()
		if !busy {
			m.hooks.Async(func() { m.sendConfigs(p) })
		}
	}
}

func (m *Model) sendConfigs(p *peer) {
	for {
		cc := m.nextConfig(p)
		if cc == nil {
			return
		}
		news, err := m.sendConfig(p, cc)
		if err == nil {
			for _, folder := range news {
				m.follow(p, folder)
			}
			continue
		}
		log := m.log.Debug // the session ends
		if errors.Is(err, protocol.ErrNotSent) {
			log = m.log.Error
		}
		log("send cluster config", "device", p.conn.DeviceID().Short(), "err", err)
		m.mu.Lock()
		for _, cf := range cc.Folders {
			if cf.Resend {
				p.resend[cf.Id] = true
			}
		}
		m.mu.Unlock()
	}
}

// nextConfig builds the configuration due to a peer, nil if there is none.
func (m *Model) nextConfig(p *peer) *pb.ClusterConfig {
	dev := p.conn.DeviceID()
	type entry struct {
		f  *folder
		lk linkKind
		cf *pb.ClusterFolder
	}
	var list []entry
	m.mu.Lock()
	if m.peers[dev] != p || !p.due {
		p.configuring = false
		m.mu.Unlock()
		return nil
	}
	p.due = false
	for id, f := range m.folders {
		lk := m.linkOf(f, dev)
		if lk == linkNone {
			continue
		}
		cf := &pb.ClusterFolder{Id: id, Type: folderTypeToPB(f.spec.Engine.Type), Resend: p.resend[id]}
		delete(p.resend, id)
		if f.vault == nil {
			cf.MaxFileSize = uint64(max(f.limit, 0))
		}
		if lk == linkPlain {
			cf.Label = f.spec.Engine.Label
			for _, d := range f.spec.Devices {
				cf.Devices = append(cf.Devices, bytes.Clone(d[:]))
			}
		}
		list = append(list, entry{f, lk, cf})
	}
	m.mu.Unlock()
	slices.SortFunc(list, func(a, b entry) int { return strings.Compare(a.cf.Id, b.cf.Id) })
	cc := &pb.ClusterConfig{DeviceName: m.name, Shared: &pb.FolderList{}}
	for _, x := range list {
		if err := m.describe(x.cf, x.f, x.lk, dev); err != nil {
			m.mu.Lock()
			here := m.folders[x.cf.Id] == x.f
			p.resend[x.cf.Id] = p.resend[x.cf.Id] || x.cf.Resend
			m.mu.Unlock()
			if here {
				m.log.Error("state of the index", "folder", x.cf.Id, "err", err)
			}
			continue
		}
		cc.Folders = append(cc.Folders, x.cf)
	}
	for id, devices := range m.hooks.Shares() {
		if slices.Contains(devices, dev) {
			cc.Shared.Ids = append(cc.Shared.Ids, id)
		}
	}
	slices.Sort(cc.Shared.Ids)
	cc.Statements = m.hooks.GroupStatements()
	cc.Recovery = m.hooks.Records(dev)
	cc.Addresses, cc.Hub = m.hooks.Advertise()
	return cc
}

// describe completes what a peer is told of a folder with the state of its
// index. An untrusted node gets no key, and sees an index ID tied to the
// current one.
func (m *Model) describe(cf *pb.ClusterFolder, f *folder, lk linkKind, dev identity.DeviceID) (err error) {
	if cf.PeerIndexId, cf.PeerMaxSequence, err = f.index().RemoteState(dev); err != nil {
		return err
	}
	var last uint64
	switch {
	case f.vault != nil:
		if cf.RetiredKeys, err = f.vault.Store().Retired(); err != nil {
			return err
		}
		last, err = f.vault.Store().LastEntry()
		cf.MaxSequence = &last
	case lk == linkPlain:
		last, err = f.eng.DB().LastSendable(dev)
		cf.MaxSequence = &last
		cf.Keys, cf.KeyGeneration = m.hooks.KeysFor(dev, cf.Id)
	}
	cf.IndexId = m.indexIDOf(f, lk)
	return err
}

// sendConfig sends a configuration, and notes what the peer was told. news are
// the folders it was not told of before, or under another index ID.
func (m *Model) sendConfig(p *peer, cc *pb.ClusterConfig) (news []string, err error) {
	p.order.Lock()
	defer p.order.Unlock()
	if err := p.conn.Send(&pb.Message{Body: &pb.Message_ClusterConfig{ClusterConfig: cc}}); err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	before := p.told
	p.told = map[string]string{}
	for _, cf := range cc.Folders {
		p.told[cf.Id] = string(cf.IndexId)
		if before[cf.Id] != string(cf.IndexId) {
			news = append(news, cf.Id)
		}
	}
	return news, nil
}

// askIndex asks a peer for its index of a folder again, from what is
// recorded of it.
func (m *Model) askIndex(p *peer, folder string) {
	m.mu.Lock()
	m.askLocked(p, folder)
	m.mu.Unlock()
	m.configure(p)
}

func (m *Model) askLocked(p *peer, folder string) {
	p.resend[folder], p.asked[folder] = true, true
	if l := p.listed[folder]; l != nil {
		l.heard = m.now()
	}
}

// ---------------------------------------------------------- the two together

// follow goes on with the exchange of a folder after a configuration was
// received from a peer or sent to it. It does what is left to do once both
// are there.
func (m *Model) follow(p *peer, folder string) {
	dev := p.conn.DeviceID()
	m.mu.Lock()
	f, l := m.folders[folder], p.listed[folder]
	lk := linkNone
	if f != nil && m.peers[dev] == p && m.sharingLocked(dev, folder) {
		lk = m.linkOf(f, dev)
	}
	keys := lk == linkPlain && len(l.Keys) > 0 && !l.keyed
	if keys {
		l.keyed = true
	}
	m.mu.Unlock()
	if lk == linkNone {
		return
	}
	if keys {
		m.hooks.FolderKeys(dev, folder, l.Keys, l.KeyGeneration)
	}
	err := m.forgetOlder(p, f, l)
	if err == nil && lk == linkSealed && f.vault == nil {
		err = m.nodeConfigured(p, f, l.ClusterFolder)
	}
	if err == nil {
		err = m.open(p, f, l)
	}
	if err != nil {
		m.notRecorded(p, f, span{}, err)
	}
}

// forgetOlder drops what was received of a peer's index of a folder when it
// has a new one, unless something came of it already.
func (m *Model) forgetOlder(p *peer, f *folder, l *listing) error {
	dev := p.conn.DeviceID()
	defer m.lockReceiving(dev)()
	m.mu.Lock()
	outdated := m.peers[dev] != p || p.listed[l.Id] != l || m.folders[l.Id] != f || l.came
	m.mu.Unlock()
	if outdated {
		return nil
	}
	known, _, err := f.index().RemoteState(dev)
	if err != nil || known == nil || bytes.Equal(known, l.IndexId) {
		return err
	}
	return f.resetRemote(dev)
}

// open sends a peer the index of a folder: from where it was, or after what
// the peer says it has when it was not sent any yet, asks for it again, or
// knew another index. Nothing goes before the configuration that tells the
// peer the ID of the index.
func (m *Model) open(p *peer, f *folder, l *listing) error {
	dev := p.conn.DeviceID()
	m.mu.Lock()
	lk := m.linkOf(f, dev)
	m.mu.Unlock()
	pos := position{index: string(m.indexIDOf(f, lk))}
	if string(l.PeerIndexId) == pos.index {
		lost, err := f.index().Lost(l.PeerMaxSequence)
		if err != nil {
			return err
		}
		if lost {
			m.hooks.Async(func() { m.renew(p, f) })
			return nil
		}
		pos.sent, pos.reached = l.PeerMaxSequence, l.PeerMaxSequence
	}
	m.mu.Lock()
	now, started := p.sent[l.Id]
	starts := (!started || now.index != pos.index || l.again) &&
		m.peers[dev] == p && p.listed[l.Id] == l && m.folders[l.Id] == f && p.told[l.Id] == pos.index
	if starts {
		p.starts++
		pos.start = p.starts
		p.sent[l.Id] = pos
		l.again = false
	}
	m.mu.Unlock()
	if starts && pos.sent == 0 && lk == linkSealed && f.vault == nil {
		// What is left out of it will be noted (sealBatch, sendLacking).
		if err := f.eng.DB().SetSentTo(dev, index.Sent{IndexID: []byte(pos.index)}); err != nil {
			return err
		}
	}
	m.hooks.Async(func() { m.sendIndex(p, l.Id) })
	if starts {
		// The peer shares the folder (again): needs left without a source,
		// already in the index, can be served now rather than at the next
		// retry (the peer resends nothing it already announced).
		m.hooks.FolderNeedsPull(l.Id)
	}
	return nil
}

// renew gives a new ID to an index that went back to an earlier state: a peer
// has numbers that it does not remember giving, and would never ask for what
// it gives under them now (index.Numbers). Every peer gets all of it again.
func (m *Model) renew(p *peer, f *folder) {
	id := f.spec.Engine.ID
	renewed, err := f.renew()
	if err != nil {
		m.notRecorded(p, f, span{}, err)
		return
	}
	if !renewed {
		return // another peer had shown it already
	}
	m.log.Warn("the index of a folder went back to an earlier state: a new one is made of it", "folder", id, "device", p.conn.DeviceID().Short())
	m.mu.Lock()
	peers := m.connected(f)
	m.mu.Unlock()
	m.configure(peers...)
	m.hooks.FolderNeedsPull(id)
}

// ---------------------------------------------------------------- sending

// position is how far the index of a folder was sent to a peer.
type position struct {
	// index is the ID of that index, and start tells apart the times it was
	// started over.
	index string
	start int
	// sent is the last local sequence dealt with; reached the last one
	// actually sent (some entries are not), or the one resumed from.
	sent, reached uint64
}

// sendIndex sends a peer what is new in the index of a folder. One goroutine
// does it at a time, and takes up what comes meanwhile.
func (m *Model) sendIndex(p *peer, folder string) {
	if m.takeTurn(p, folder) {
		m.sendOn(p, folder)
	}
}

// sendBetween sends something else of the index of a folder. It is not sent,
// and sendBetween reports false, when the peer does not take the index now, or
// when a goroutine is at it: that may take hours.
func (m *Model) sendBetween(p *peer, folder string, send func(at position) error) (sent bool, err error) {
	if !m.takeTurn(p, folder) {
		return false, nil
	}
	defer m.hooks.Async(func() { m.sendOn(p, folder) }) // what came meanwhile
	_, _, at, ok := m.sending(p, folder)
	if !ok {
		return false, nil
	}
	return true, send(at)
}

// takeTurn reports whether nobody was sending the index of a folder to a peer:
// the caller is now, and ends with sendOn. Whoever was looks at it again.
func (m *Model) takeTurn(p *peer, folder string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	_, busy := p.sending[folder]
	p.sending[folder] = busy
	return !busy
}

func (m *Model) sendOn(p *peer, folder string) {
	for again := true; again; {
		if f, lk, _, ok := m.sending(p, folder); ok {
			switch {
			case f.vault != nil:
				m.sendVaultIndex(p, folder)
			case lk == linkSealed:
				m.sendSealedIndex(p, folder)
			default:
				m.sendPlainIndex(p, folder)
			}
		}
		m.mu.Lock()
		if again = p.sending[folder]; again {
			p.sending[folder] = false
		} else {
			delete(p.sending, folder)
		}
		m.mu.Unlock()
	}
}

// sending tells where the index of a folder is to be sent on from to a peer.
// It is not when the peer does not take it now, or was not told yet of the
// index that this one has become.
func (m *Model) sending(p *peer, folder string) (f *folder, lk linkKind, at position, ok bool) {
	dev := p.conn.DeviceID()
	m.mu.Lock()
	defer m.mu.Unlock()
	f = m.folders[folder]
	at, ok = p.sent[folder]
	if f == nil || !ok || m.peers[dev] != p || p.told[folder] != at.index {
		return nil, linkNone, position{}, false
	}
	lk = m.linkOf(f, dev)
	return f, lk, at, lk != linkNone
}

var errOtherIndex = errors.New("model: the peer was told of another index")

// sendUpdate sends a peer a part of the index index of a folder, unless it was
// told meanwhile of another one: it would drop what it has of that one, and
// one of version 0.14.4 would not notice.
func (m *Model) sendUpdate(p *peer, folder, index string, update *pb.Message) error {
	p.order.Lock()
	defer p.order.Unlock()
	m.mu.Lock()
	told := p.told[folder] == index
	m.mu.Unlock()
	if !told {
		return errOtherIndex
	}
	if err := p.conn.Send(update); err != nil {
		return err
	}
	m.activity.Add(1)
	return nil
}

// sentUpTo moves on the position of a folder's index, unless it was started
// over meanwhile.
func (m *Model) sentUpTo(p *peer, folder string, from position, sent, reached uint64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if p.sent[folder] == from {
		from.sent, from.reached = sent, reached
		p.sent[folder] = from
	}
}

// ---------------------------------------------------------------- receiving

// lockReceiving takes the lock under which the index of a device is written,
// one update at a time. A device has one for all its sessions: what is left
// of the previous one must not mix with the next.
func (m *Model) lockReceiving(dev identity.DeviceID) (unlock func()) {
	m.mu.Lock()
	mu := m.receiving[dev]
	if mu == nil {
		mu = new(sync.Mutex)
		m.receiving[dev] = mu
	}
	m.mu.Unlock()
	mu.Lock()
	return mu.Unlock
}

// span is what the numbers of an update cover.
type span struct {
	// prev is the last number sent before it; nil when the peer does not say
	// (0.14.4 and before).
	prev        *uint64
	first, last uint64
}

func spanOf[E interface{ GetSequence() uint64 }](prev *uint64, files []E) span {
	s := span{prev: prev}
	if n := len(files); n > 0 {
		s.first, s.last = files[0].GetSequence(), files[n-1].GetSequence()
	}
	return s
}

// receive hands over an update of a peer's index of a folder, sent over a
// link of kind lk, to the function that records it. That function gets the
// number that the update follows, and reports whether one was missed.
func (m *Model) receive(c PeerConn, folder string, lk linkKind, s span, record func(f *folder, prev *uint64) (missed bool, err error)) error {
	dev := c.DeviceID()
	unlock := m.lockReceiving(dev)
	m.mu.Lock()
	p, f := m.peers[dev], m.folders[folder]
	current := p != nil && p.conn == c
	taken := current && f != nil && m.linkOf(f, dev) == lk && p.unrecorded[folder] == nil
	if current {
		s.prev = p.follows(folder, s, taken)
	}
	if taken {
		if l := p.listed[folder]; l != nil {
			l.came = true
			if s.last > 0 {
				l.heard = m.now()
			}
		}
	}
	m.mu.Unlock()
	if !taken {
		// Not an error: the folder may have just been removed here, the
		// session replaced, or an earlier update not recorded.
		unlock()
		return nil
	}
	missed, err := record(f, s.prev)
	if err != nil {
		m.notRecorded(p, f, s, err)
	}
	unlock()
	if err != nil {
		return nil
	}
	m.mu.Lock()
	ask := missed && !p.asked[folder]
	p.asked[folder] = missed
	m.mu.Unlock()
	if ask {
		m.log.Info("index update missed, asked again", "folder", folder, "device", dev.Short())
		m.askIndex(p, folder)
	}
	m.hooks.FolderNeedsPull(folder)
	return nil
}

// follows is what an update follows. A peer that does not say sends its
// updates in order, but some may not have been taken (ignored): those that
// come after them are not all there is, until the peer starts again from
// before.
func (p *peer) follows(folder string, s span, taken bool) *uint64 {
	if s.prev != nil || s.last == 0 {
		return s.prev
	}
	if !taken {
		if p.listed[folder] != nil {
			p.ignored[folder] = s.last
		}
		return nil
	}
	last, ok := p.ignored[folder]
	if ok && s.first > last {
		return &last
	}
	delete(p.ignored, folder)
	return nil
}

// handleIndexUpdate records entries sent by a trusted device.
func (m *Model) handleIndexUpdate(c PeerConn, u *pb.IndexUpdate) error {
	return m.receive(c, u.Folder, linkPlain, spanOf(u.PrevSequence, u.Files), func(f *folder, prev *uint64) (bool, error) {
		return f.eng.ApplyRemote(c.DeviceID(), index.NewBatch(u.IndexId, prev, u.Files))
	})
}

// ------------------------------------------------------------- the indexes

// folderIndex is what the exchange needs of the index of a folder, or of a
// vault.
type folderIndex interface {
	IndexID() []byte
	RemoteState(dev identity.DeviceID) (indexID []byte, last uint64, err error)
	RemoteDevices() ([]identity.DeviceID, error)
	Lost(received uint64) (bool, error)
}

func (f *folder) index() folderIndex {
	if f.vault != nil {
		return f.vault.Store()
	}
	return f.eng.DB()
}

// resetRemote drops what a device announced under an earlier index.
func (f *folder) resetRemote(dev identity.DeviceID) error {
	if f.vault != nil {
		return f.vault.Store().DropRemote(dev)
	}
	return f.eng.ResetRemote(dev)
}

// dropRemote forgets a device that the folder is no longer shared with.
func (f *folder) dropRemote(dev identity.DeviceID) error {
	if f.vault != nil {
		return f.vault.Store().DropRemote(dev)
	}
	return f.eng.DropRemote(dev)
}

func (f *folder) renew() (bool, error) {
	if f.vault != nil {
		return f.vault.Store().Renew()
	}
	return f.eng.RenewIndex()
}

// indexIDOf is the index ID a peer knows this folder by.
func (m *Model) indexIDOf(f *folder, lk linkKind) []byte {
	if f.vault == nil && lk == linkSealed {
		return sealedIndexID(f, m.hooks.Keyring(f.spec.Engine.ID).Current())
	}
	return f.index().IndexID()
}
