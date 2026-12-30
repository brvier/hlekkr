package node

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"google.golang.org/protobuf/proto"

	"hlekkr/core/identity"
	"hlekkr/core/model"
	"hlekkr/core/protocol/pb"
	"hlekkr/core/vault"
)

// Problems shared within the group (docs/PROTOCOL.md, docs/DECISIONS.md
// D38): every device sends the list of its problems to its connected
// trusted devices, which keep the latest list of each device and relay it,
// so that a device nobody looks at (a hub, an untrusted node) is watched
// from the others. Nothing goes to an untrusted node: problems name files.
//
// A list also says when its device last was in contact with each other one
// (D64): a device is only absent when no trusted device has seen it for the
// configured number of days, so that two devices that never reach each other
// (a phone and a node only reachable through a VPN) are not absent to each
// other while a third one links them.

const (
	// DefaultReportInterval is how often a device may list its problems
	// again after an event; reportIdle how often it does without one, for
	// the states that depend on time only.
	DefaultReportInterval = 10 * time.Second
	reportIdle            = time.Minute
	// reportRefresh is the age at which a list is made again although it
	// did not change: its date tells the others when its device was there,
	// and connected to the devices it lists as connected.
	reportRefresh = time.Hour
	// maxReportClockSkew is how far the clocks of two devices may be apart
	// before it is a problem.
	maxReportClockSkew = 5 * time.Minute

	maxReportProblems = 200
	maxProblemMessage = 1024
	maxProblemName    = 4096
	maxProblemFolder  = 256
	maxReportContacts = 256

	// maxDismissals bounds the requests waiting for a device that does not
	// read them.
	maxDismissals = 64
)

// reportLimits bound what is kept of a list: its problems, and the bytes of
// the name and of the message of each one.
type reportLimits struct{ problems, name, message int }

var (
	memberLimits = reportLimits{maxReportProblems, maxProblemName, maxProblemMessage}
	// nodeLimits are those of an untrusted node: the trusted devices relay
	// what it says to each other, a phone on mobile data included.
	nodeLimits = reportLimits{50, 256, 256}
)

// remoteReport is the latest list of another device.
type remoteReport struct {
	Generated time.Time `json:"generated"`
	Received  time.Time `json:"received"`
	Problems  []Problem `json:"problems"`
	// Contacts: when that device last was in contact with each other one,
	// by device ID; only from a trusted device, and never later than its
	// list nor than its reception here.
	Contacts map[string]time.Time `json:"contacts,omitempty"`
	// Via is the device that delivered the list: that device itself, or a
	// trusted device that relayed it.
	Via string `json:"via,omitempty"`
	// Keys: the generation, here, of the folder keys that the list says are to
	// be renewed, when that device first said so (noteKeys).
	Keys map[string]uint32 `json:"keys,omitempty"`
}

// reportLoop lists this device's problems after events or a notice, at most
// every interval, and every reportIdle without any; a list that changed
// goes to the connected trusted devices, and so do those received since the
// last interval.
func (n *Node) reportLoop() {
	defer n.wg.Done()
	_, events, cancel := n.bus.Subscribe(math.MaxInt64) // new events only
	defer cancel()
	t := time.NewTicker(n.opts.ReportInterval)
	defer t.Stop()
	dirty, last := true, time.Time{}
	for {
		select {
		case <-n.ctx.Done():
			return
		case e, ok := <-events:
			if !ok {
				return
			}
			// Another device's list: this device's problems did not change.
			dirty = dirty || e.Type != "remote-problems"
		case <-n.reportKick:
			dirty = true
		case now := <-t.C:
			n.retryKeys()
			n.relayLists()
			if !dirty && now.Sub(last) < reportIdle {
				continue
			}
			n.refreshReport()
			dirty, last = false, now
		}
	}
}

// refreshReport lists the local problems and contacts and, if they changed
// or the last list is reportRefresh old, makes a new report and sends it to
// every connected trusted device.
func (n *Node) refreshReport() {
	st, _ := n.localStatus()
	problems := problemsToPB(st.Problems)
	contacts := n.ownContacts()
	key, _ := json.Marshal(struct {
		P []*pb.Problem
		C []*pb.Contact
	}{problems, contacts})
	now := n.now()
	n.mu.Lock()
	age := now.Sub(time.Unix(0, n.own.GetClock()))
	// Set back, the clock is no longer the one the others compared theirs with.
	setBack := time.Since(n.ownMade)-age > time.Minute
	if n.own != nil && bytes.Equal(key, n.ownKey) && !setBack && age < reportRefresh {
		n.mu.Unlock()
		return
	}
	r := &pb.ProblemReport{Device: bytes.Clone(n.id.ID[:]), Generated: now.UnixNano(), Clock: now.UnixNano(), Problems: problems, Contacts: contacts}
	if r.Generated <= n.ownGenerated {
		// The clock went back: the lists must still grow, a version up to
		// 0.14.4 only takes one dated after the last it has.
		r.Generated = n.ownGenerated + 1
	}
	n.own, n.ownKey, n.ownGenerated, n.ownMade = r, key, r.Generated, time.Now()
	n.mu.Unlock()
	n.saveState()
	n.spread(n.id.ID, identity.DeviceID{})
}

// ownContacts lists this device's last contact with each other one, in the
// order of their IDs. A connected device has no date: the list then only
// changes when a session opens or closes, and its own date says when.
func (n *Node) ownContacts() []*pb.Contact {
	out := []*pb.Contact{}
	for _, ps := range n.peerStatuses() {
		c := &pb.Contact{Device: bytes.Clone(ps.Device.ID[:])}
		if !ps.Connected {
			if ps.LastSeen.IsZero() {
				continue
			}
			c.Last = ps.LastSeen.UnixNano()
		}
		out = append(out, c)
	}
	slices.SortFunc(out, func(a, b *pb.Contact) int { return bytes.Compare(a.Device, b.Device) })
	if len(out) > maxReportContacts {
		out = out[:maxReportContacts]
	}
	return out
}

// contactsFromPB keeps the contacts of a list made at generated: about known
// devices other than this one, never later than the list nor than now (a
// clock ahead cannot make a device present for longer).
func (n *Node) contactsFromPB(cs []*pb.Contact, generated, now time.Time) map[string]time.Time {
	out := map[string]time.Time{}
	for _, c := range cs {
		if len(out) == maxReportContacts {
			break
		}
		if len(c.Device) != len(identity.DeviceID{}) || c.Last < 0 {
			continue
		}
		id := identity.DeviceID(c.Device)
		if _, known := n.trustOf(id); id == n.id.ID || !known {
			continue
		}
		t := generated
		if c.Last > 0 && time.Unix(0, c.Last).Before(generated) {
			t = time.Unix(0, c.Last)
		}
		if t.After(now) {
			t = now
		}
		if old, ok := out[id.String()]; !ok || t.After(old) {
			out[id.String()] = t
		}
	}
	return out
}

// contactsToPB is the list of contacts a kept list is relayed with.
func contactsToPB(m map[string]time.Time) []*pb.Contact {
	out := []*pb.Contact{}
	for s, t := range m {
		if id, err := identity.ParseDeviceID(s); err == nil {
			out = append(out, &pb.Contact{Device: bytes.Clone(id[:]), Last: t.UnixNano()})
		}
	}
	slices.SortFunc(out, func(a, b *pb.Contact) int { return bytes.Compare(a.Device, b.Device) })
	return out
}

// Sighting is the latest sign of a device known through another one: a list
// of that device relayed here, or a trusted device that reported a contact.
type Sighting struct {
	At time.Time `json:"at"`
	// Device gave the sign: the trusted device that reported the contact,
	// or the one that relayed the list.
	Device string `json:"device"`
	Name   string `json:"name,omitempty"`
}

// sightings gives, for each other device, its latest sign through the
// lists kept here.
func (n *Node) sightings() map[string]Sighting {
	out := map[string]Sighting{}
	note := func(id string, at time.Time, via string) {
		if old, ok := out[id]; !at.IsZero() && (!ok || at.After(old.At)) {
			out[id] = Sighting{At: at, Device: via}
		}
	}
	n.mu.Lock()
	for id, r := range n.remote {
		at := r.Generated
		if at.After(r.Received) {
			at = r.Received
		}
		note(id.String(), at, r.Via)
		for d, t := range r.Contacts {
			note(d, t, id.String())
		}
	}
	n.mu.Unlock()
	self := n.id.ID.String()
	delete(out, self)
	for id, s := range out {
		if s.Device == "" || s.Device == self {
			s.Device = id
		}
		if d, ok := n.deviceByString(s.Device); ok {
			s.Name = d.Name
		}
		out[id] = s
	}
	return out
}

// deviceByString finds a known device by its ID in text.
func (n *Node) deviceByString(s string) (model.Device, bool) {
	id, err := identity.ParseDeviceID(s)
	if err != nil {
		return model.Device{}, false
	}
	return n.model.Device(id)
}

// trustedPeers lists the connected trusted devices but except1 and except2.
func (n *Node) trustedPeers(except1, except2 identity.DeviceID) []identity.DeviceID {
	n.mu.Lock()
	connected := slices.Collect(maps.Keys(n.sessions))
	n.mu.Unlock()
	return slices.DeleteFunc(connected, func(id identity.DeviceID) bool {
		d, ok := n.model.Device(id)
		return !ok || d.Trust != model.Trusted || id == except1 || id == except2
	})
}

// outbox is what a connected device has to be told about problems. A single
// goroutine sends it, one message after the other: a device that no longer
// reads holds one of each, however many lists are made meanwhile.
type outbox struct {
	lists    []identity.DeviceID // the devices whose latest list it gets
	requests []*pb.DismissProblems
	sending  bool
}

// tell has the latest list of some devices sent to a connected one, or a
// request to forget notices.
func (n *Node) tell(to identity.DeviceID, lists []identity.DeviceID, req *pb.DismissProblems) {
	n.mu.Lock()
	e := n.sessions[to]
	if e == nil {
		n.mu.Unlock()
		return
	}
	for _, id := range lists {
		if !slices.Contains(e.out.lists, id) {
			e.out.lists = append(e.out.lists, id)
		}
	}
	if req != nil && len(e.out.requests) < maxDismissals {
		e.out.requests = append(e.out.requests, req)
	}
	idle := !e.out.sending
	e.out.sending = true
	n.mu.Unlock()
	if idle && n.addWork(1) {
		go func() {
			defer n.wg.Done()
			for m := n.nextWord(e); m != nil; m = n.nextWord(e) {
				if e.s.Send(m) != nil && e.s.Err() != nil {
					return // the session is over, and its outbox with it
				}
			}
		}()
	}
}

// nextWord takes the next message out of a session's outbox, nil once it is
// empty.
func (n *Node) nextWord(e *sessionEntry) *pb.Message {
	n.mu.Lock()
	defer n.mu.Unlock()
	if len(e.out.requests) > 0 {
		req := e.out.requests[0]
		e.out.requests = e.out.requests[1:]
		return &pb.Message{Body: &pb.Message_DismissProblems{DismissProblems: proto.CloneOf(req)}}
	}
	for len(e.out.lists) > 0 {
		id := e.out.lists[0]
		e.out.lists = e.out.lists[1:]
		var r *pb.ProblemReport
		if kept := n.remote[id]; kept != nil {
			r = &pb.ProblemReport{Device: bytes.Clone(id[:]), Generated: kept.Generated.UnixNano(),
				Problems: problemsToPB(kept.Problems), Contacts: contactsToPB(kept.Contacts)}
		} else if id == n.id.ID && n.own != nil {
			// The list may be an hour old, not the clock it is sent with.
			r = proto.CloneOf(n.own)
			r.Clock = n.now().UnixNano()
		}
		if r != nil {
			return &pb.Message{Body: &pb.Message_ProblemReport{ProblemReport: r}}
		}
	}
	e.out.sending = false
	return nil
}

// spread sends the latest list of a device to the connected trusted devices
// but that device and except.
func (n *Node) spread(origin, except identity.DeviceID) {
	for _, id := range n.trustedPeers(origin, except) {
		n.tell(id, []identity.DeviceID{origin}, nil)
	}
}

// sendReports gives a trusted device that just connected this device's
// list and those it keeps of others.
func (n *Node) sendReports(peer identity.DeviceID) {
	if d, ok := n.model.Device(peer); !ok || d.Trust != model.Trusted {
		return
	}
	lists := []identity.DeviceID{n.id.ID}
	if n.canKeepProblemReports() {
		n.mu.Lock()
		for id := range n.remote {
			if id != peer {
				lists = append(lists, id)
			}
		}
		n.mu.Unlock()
	}
	n.tell(peer, lists, nil)
}

// notAfter brings the date of a list back to now when it is later, its device
// or this one having a wrong clock: kept as it is, it would hide the lists that
// follow once the clocks are right.
func notAfter(generated, now time.Time) time.Time {
	if generated.After(now) {
		return now
	}
	return generated
}

// canKeepProblemReports reports whether this node may keep and relay other
// devices' problem lists. An untrusted node only sends its own list; callers
// must invoke this without holding n.mu because hasVaults takes a config
// snapshot.
func (n *Node) canKeepProblemReports() bool { return !n.isNode() }

// receivedLists is what the lists received leave to do or to show.
type receivedLists struct {
	// due: the devices whose latest list is neither saved nor relayed yet.
	due map[identity.DeviceID]bool
	// ahead: the devices whose clock is too far ahead of this one's.
	ahead map[identity.DeviceID]clockGap
}

func newReceivedLists() receivedLists {
	return receivedLists{due: map[identity.DeviceID]bool{}, ahead: map[identity.DeviceID]clockGap{}}
}

// receiveReport keeps a newer list of a known device, for relayLists to pass
// on. An untrusted device may only send its own.
func (n *Node) receiveReport(from identity.DeviceID, r *pb.ProblemReport) {
	if !n.canKeepProblemReports() || r == nil || len(r.Device) != len(identity.DeviceID{}) {
		return
	}
	origin := identity.DeviceID(r.Device)
	sender, ok := n.model.Device(from)
	trusted, known := n.trustOf(origin) // maybe announced just before
	if origin == n.id.ID || !ok || !known || (sender.Trust != model.Trusted && origin != from) {
		return
	}
	now, keys := n.now(), n.currentKeys()
	if origin == from {
		n.noteClock(from, r.Clock, now)
	}
	generated := notAfter(time.Unix(0, r.Generated), now)
	limits, contacts := nodeLimits, map[string]time.Time{}
	if trusted {
		// The contacts of an untrusted node are left out: it could make a
		// device look present.
		limits, contacts = memberLimits, n.contactsFromPB(r.Contacts, generated, now)
	}
	list := &remoteReport{Generated: generated, Received: now, Problems: problemsFromPB(r.Problems, limits), Contacts: contacts, Via: from.String()}
	n.mu.Lock()
	defer n.mu.Unlock()
	old := n.remote[origin]
	if old != nil && !generated.After(old.Generated) {
		if origin != from || list.says(old) {
			return
		}
		// Its author says something else: its clock went back. The devices
		// that this list is relayed to only follow the dates.
		list.Generated = old.Generated.Add(time.Nanosecond)
	}
	list.noteKeys(old, keys)
	n.remote[origin] = list
	n.received.due[origin] = true
}

// noteKeys notes the generation of the keys to renew, given those here now
// (currentKeys): one made later settles the problem (settled). What the last list
// of the same device, nil if there is none, said already keeps its note: that
// device says so again until it has the new key.
func (r *remoteReport) noteKeys(last *remoteReport, now map[string]uint32) {
	for _, p := range r.Problems {
		if p.Kind != "key-rotation-needed" {
			continue
		}
		gen := now[p.Folder]
		if last != nil && last.Keys[p.Folder] > 0 && slices.ContainsFunc(last.Problems, func(q Problem) bool {
			return sameProblem(q) == sameProblem(p) && q.Since.Equal(p.Since)
		}) {
			gen = last.Keys[p.Folder]
		}
		if r.Keys == nil {
			r.Keys = map[string]uint32{}
		}
		r.Keys[p.Folder] = gen
	}
}

// says reports whether two lists have the same content.
func (r *remoteReport) says(o *remoteReport) bool {
	content := func(r *remoteReport) []byte {
		b, _ := json.Marshal(struct {
			P []*pb.Problem
			C []*pb.Contact
		}{problemsToPB(r.Problems), contactsToPB(r.Contacts)})
		return b
	}
	return bytes.Equal(content(r), content(o))
}

// relayLists saves the lists received since its last call and relays them to
// the other trusted devices. Only the latest list of a device is left by then:
// one that sends them in a loop costs neither writes nor messages.
func (n *Node) relayLists() {
	lists := map[identity.DeviceID]*remoteReport{}
	n.mu.Lock()
	for id := range n.received.due {
		lists[id] = n.remote[id]
	}
	clear(n.received.due)
	n.mu.Unlock()
	if len(lists) == 0 {
		return
	}
	n.saveState()
	for id, r := range lists {
		via, _ := identity.ParseDeviceID(r.Via)
		n.spread(id, via)
		n.publish(model.Event{Type: "remote-problems", Device: id.String(), Message: fmt.Sprintf("%d problems reported", len(r.Problems))})
	}
}

// clockGap is how far the clock of a device is ahead of this one's.
type clockGap struct {
	since time.Time // when it was first seen
	gap   time.Duration
	// at is when gap was measured, by the clock of this device; passed is the
	// same moment, for time.Since, which does not depend on that clock.
	at, passed time.Time
}

// left is what is left of the gap: this device's clock may be the one that
// was set since (a small computer without a battery only gets the time from
// the network, after it has started).
func (c clockGap) left(now time.Time) time.Duration {
	set := now.Round(0).Sub(c.at) - time.Since(c.passed)
	return c.gap - set
}

// noteClock compares the clock a device tells with its own list with the one of
// this device; 0 is a version that does not tell it, up to 0.14.4. Only a clock
// that is ahead shows: the list may have waited before it was sent. The device
// whose clock is late sees the others ahead, and its own list tells them.
func (n *Node) noteClock(id identity.DeviceID, clock int64, now time.Time) {
	var gap time.Duration
	if clock != 0 {
		gap = time.Unix(0, clock).Sub(now)
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	old, was := n.received.ahead[id]
	switch {
	case !was && gap <= maxReportClockSkew:
		return
	case gap <= maxReportClockSkew:
		delete(n.received.ahead, id)
	case was && (gap-old.left(now)).Abs() < time.Minute:
		return // the same gap: what is said of it stays as it is
	default:
		c := clockGap{since: now, gap: gap, at: now.Round(0), passed: time.Now()}
		if was {
			c.since = old.since
		}
		n.received.ahead[id] = c
	}
	signal(n.reportKick)
}

// clockProblems lists the devices whose clock is too far ahead of this one's.
func (n *Node) clockProblems() []Problem {
	n.mu.Lock()
	ahead := maps.Clone(n.received.ahead)
	n.mu.Unlock()
	var out []Problem
	for id, c := range ahead {
		gap := c.left(n.now())
		if d, ok := n.model.Device(id); ok && gap > maxReportClockSkew {
			out = append(out, Problem{Level: StateWarning, Kind: "clock-skew", Device: id.String(), Since: c.since,
				Message: fmt.Sprintf("the clock of %s is %s ahead of the clock of %s: set the wrong one", d.Name,
					strings.TrimSuffix(gap.Round(time.Minute).String(), "0s"), n.Name())})
		}
	}
	slices.SortFunc(out, func(a, b Problem) int { return strings.Compare(a.Device, b.Device) })
	return out
}

// receiveDismiss forgets notices at a trusted device's request, or passes
// the request on to the device it is for, when connected to it.
func (n *Node) receiveDismiss(from identity.DeviceID, d *pb.DismissProblems) {
	if d == nil || (len(d.Target) != 0 && len(d.Target) != len(identity.DeviceID{})) {
		return
	}
	if dev, ok := n.model.Device(from); !ok || dev.Trust != model.Trusted {
		return
	}
	if _, restored := n.restoredKeys(from); restored {
		return // its recovery sheet opens vaults, nothing more
	}
	if d.Kind == "restore-pending" {
		return // the user gives a node up on the device that restores (DismissAt)
	}
	if len(d.Target) > 0 && !bytes.Equal(d.Target, n.id.ID[:]) {
		if target := identity.DeviceID(d.Target); target != from && !n.isNode() {
			n.tell(target, nil, d)
		}
		return
	}
	if removed := n.Dismiss(d.Kind, d.Folder, d.Device); removed > 0 {
		n.log.Info("notices dismissed at a trusted device's request", "device", from.Short(), "kind", d.Kind, "removed", removed)
	}
}

// DismissAt dismisses the notices of the device source (empty: this one). The
// request goes to that device, directly or through the connected trusted
// devices, and its notices are hidden here at once; its next list confirms.
// It returns how many were removed here.
//
// A node that a restoration waits for is given up on the device that restores
// only: it is a loss to agree to, not a notice that somebody else has read.
func (n *Node) DismissAt(source, kind, folder, device string) (int, error) {
	here := source == "" || source == n.id.ID.String()
	switch {
	case kind == "restore-pending" && !here:
		return 0, errors.New("a node is given up on the device that restores from it")
	case kind == "restore-pending" && folder == "":
		return n.giveUpRestore(device)
	case here:
		return n.Dismiss(kind, folder, device), nil
	}
	id, err := identity.ParseDeviceID(source)
	if err != nil {
		return 0, err
	}
	d, ok := n.model.Device(id)
	if !ok {
		return 0, fmt.Errorf("%w: device %s", ErrNotFound, source)
	}
	req := &pb.DismissProblems{Kind: kind, Folder: folder, Device: device, Target: bytes.Clone(id[:])}
	via := []identity.DeviceID{id}
	if n.session(id) == nil {
		via = n.trustedPeers(id, identity.DeviceID{})
	}
	if len(via) == 0 {
		return 0, fmt.Errorf("%s is not reachable now, directly or through a connected trusted device", d.Name)
	}
	for _, v := range via {
		n.tell(v, nil, req)
	}
	removed := 0
	n.mu.Lock()
	if r := n.remote[id]; r != nil {
		// A new list: remoteProblems reads the old one without the lock.
		kept := slices.DeleteFunc(slices.Clone(r.Problems), func(p Problem) bool {
			match := p.Action == "dismiss" && p.Kind == kind && (folder == "" || p.Folder == folder) && (device == "" || p.Device == device)
			if match {
				removed++
			}
			return match
		})
		nr := *r
		nr.Problems = kept
		n.remote[id] = &nr
	}
	n.mu.Unlock()
	return removed, nil
}

// sharedKinds are problems about something all devices of a folder have:
// the same problem seen by several devices is shown once.
var sharedKinds = map[string]bool{"conflict": true, "no-recovery-sheet": true, "sheet-not-received": true}

func shared(p Problem) bool { return p.Device != "" || sharedKinds[p.Kind] }

// sameProblem identifies a problem whichever device sees it.
func sameProblem(p Problem) string {
	return p.Kind + "|" + p.Folder + "|" + p.Device + "|" + p.Name
}

// settled reports whether this device sees that a problem in the list of
// another one is over: the last list of a device that left says nothing of what
// was done here since.
func (n *Node) settled(p Problem, r *remoteReport) bool {
	f, err := n.runner(p.Folder)
	if err != nil || f.eng == nil {
		return false // it does not have the files of that folder
	}
	switch p.Kind {
	case "conflict":
		copied, err := f.db.Local(p.Name)
		return err == nil && copied != nil && copied.Deleted
	case "no-recovery-sheet":
		// The other device may keep the folder on nodes that this one does not
		// know to keep it: a sheet it had not heard of settles that, and so does
		// one that leads to a node where the folder is, as far as is known here.
		nodes := n.nodesKeeping(p.Folder)
		sheets := slices.DeleteFunc(n.recoveryRecords(), func(rec *pb.RecoveryRecord) bool {
			made := time.Unix(0, rec.CreatedNs).After(r.Generated)
			return !made && len(vault.Listing([]*pb.RecoveryRecord{rec}, nodes)) == 0
		})
		key := n.keyring(p.Folder).Current()
		return key != nil && vault.Covers(sheets, p.Folder, key.ID)
	case "sheet-not-received":
		key := n.keyring(p.Folder).Current()
		return key != nil && len(vault.Covering(n.recoveryRecords(), p.Folder, key.ID).GetHeldBy().GetIds()) > 0
	case "key-rotation-needed":
		// The device gets the new key from the first one it meets that has it.
		then := r.Keys[p.Folder]
		return then > 0 && n.FolderKeyGeneration(p.Folder) > then
	}
	return false
}

// remoteProblems lists the problems other devices reported, but those about
// this device, those already listed (a device absent for all, say) or settled
// here, and the absence of a device that present says was seen in time.
func (n *Node) remoteProblems(local []Problem, present map[string]bool) []Problem {
	if !n.canKeepProblemReports() {
		return nil
	}
	seen := map[string]bool{}
	for _, p := range local {
		if shared(p) {
			seen[sameProblem(p)] = true
		}
	}
	type entry struct {
		id   identity.DeviceID
		name string
		r    remoteReport
	}
	var entries []entry
	n.mu.Lock()
	for id, r := range n.remote {
		entries = append(entries, entry{id: id, r: *r})
	}
	n.mu.Unlock()
	entries = slices.DeleteFunc(entries, func(e entry) bool {
		_, ok := n.model.Device(e.id)
		return !ok
	})
	for i := range entries {
		d, _ := n.model.Device(entries[i].id)
		entries[i].name = d.Name
	}
	slices.SortFunc(entries, func(a, b entry) int {
		return cmp.Or(strings.Compare(a.name, b.name), bytes.Compare(a.id[:], b.id[:]))
	})
	self := n.id.ID.String()
	var out []Problem
	for _, e := range entries {
		for _, p := range e.r.Problems {
			// What the others say of this device is theirs to see, but for its
			// clock: only a device whose clock is late can tell.
			if (p.Device == self && p.Kind != "clock-skew") || (p.Kind == "stale-device" && present[p.Device]) {
				continue
			}
			if shared(p) {
				k := sameProblem(p)
				if seen[k] || n.settled(p, &e.r) {
					continue
				}
				seen[k] = true
			}
			p.Source, p.SourceName, p.Reported = e.id.String(), e.name, e.r.Generated
			out = append(out, p)
		}
	}
	return out
}

// problemsToPB makes the list sent to others: errors first, at most
// maxReportProblems, the last one telling how many were left out.
func problemsToPB(ps []Problem) []*pb.Problem {
	ps = slices.Clone(ps)
	slices.SortStableFunc(ps, func(a, b Problem) int {
		return cmp.Compare(levelRank(a.Level), levelRank(b.Level))
	})
	if len(ps) > maxReportProblems {
		ps = append(ps[:maxReportProblems-1], truncated(CountProblems(ps[maxReportProblems-1:])))
	}
	out := []*pb.Problem{}
	for _, p := range ps {
		// The texts name what is on the disk, whatever its bytes, and a
		// protobuf string only holds UTF-8: one name would keep the whole
		// list from being sent.
		q := &pb.Problem{Level: p.Level, Kind: p.Kind, Folder: p.Folder, Device: p.Device, Name: cut(p.Name, maxProblemName),
			Message: cut(p.Message, maxProblemMessage), Dismissable: p.Action == "dismiss", More: uint32(min(max(p.More, 0), maxMore))}
		if !p.Since.IsZero() {
			q.Since = p.Since.UnixNano()
		}
		out = append(out, q)
	}
	return out
}

// truncated stands for the problems left out of a list.
func truncated(n int) Problem {
	return Problem{Level: StateWarning, Kind: "problems-truncated", Message: fmt.Sprintf("%d more problems on this device", n), More: n}
}

// maxMore bounds the number that one problem of a list stands for.
const maxMore = 1_000_000

func levelRank(level string) int {
	if level == StateError {
		return 0
	}
	return 1
}

var kindPattern = regexp.MustCompile(`^[a-z][a-z0-9-]{0,63}$`)

// problemsFromPB checks what a device reports: a problem of an invalid
// shape is left out, long texts are cut, the last problem kept says how many
// there were beyond the limit. Only the dismiss action travels: the others act
// on files or keys, on the device itself.
func problemsFromPB(ps []*pb.Problem, most reportLimits) []Problem {
	out := []Problem{}
	for i, q := range ps {
		if q == nil {
			continue
		}
		if len(out) == most.problems-1 && len(ps)-i > 1 {
			left := 0
			for _, q := range ps[i:] {
				left += int(min(max(q.GetMore(), 1), maxMore))
			}
			out = append(out, truncated(min(left, maxMore)))
			break
		}
		if !kindPattern.MatchString(q.Kind) || len(q.Folder) > maxProblemFolder || !utf8.ValidString(q.Folder) {
			continue
		}
		p := Problem{Level: StateWarning, Kind: q.Kind, Folder: q.Folder, Name: cut(q.Name, most.name),
			Message: cut(q.Message, most.message), More: int(min(q.More, maxMore))}
		if q.Level == StateError {
			p.Level = StateError
		}
		if q.Device != "" {
			id, err := identity.ParseDeviceID(q.Device)
			if err != nil {
				continue
			}
			p.Device = id.String()
		}
		if q.Since > 0 {
			p.Since = time.Unix(0, q.Since)
		}
		if q.Dismissable && q.Kind != "restore-pending" { // as version 0.14.4 has it
			p.Action = "dismiss"
		}
		out = append(out, p)
	}
	return out
}

// cut shortens s to at most max bytes, on a character boundary.
func cut(s string, max int) string {
	s = strings.ToValidUTF8(s, "\uFFFD")
	if len(s) <= max {
		return s
	}
	for max > 0 && !utf8.RuneStart(s[max]) {
		max--
	}
	return s[:max]
}
