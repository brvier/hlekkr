package node

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"google.golang.org/protobuf/proto"

	"hlekkr/core/identity"
	"hlekkr/core/model"
	"hlekkr/core/protocol"
	"hlekkr/core/protocol/pb"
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
	// maxReportClockSkew bounds a peer clock that is ahead of this node.
	// Later reports are rejected; a small skew is brought back to now so it
	// cannot freeze the report stream.
	maxReportClockSkew = 5 * time.Minute

	maxReportProblems = 200
	maxProblemMessage = 1024
	maxProblemName    = 4096
	maxProblemFolder  = 256
	maxReportContacts = 256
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
}

// reportLoop lists this device's problems after events or a notice, at most
// every interval, and every reportIdle without any; a list that changed
// goes to the connected trusted devices.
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
	if time.Unix(0, n.ownGenerated).After(now.Add(maxReportClockSkew)) {
		// A persisted or previously corrupted future date must not pin all
		// subsequent reports beyond the peers' accepted skew.
		n.ownGenerated = now.Add(-time.Nanosecond).UnixNano()
		n.own = nil
	}
	age := now.Sub(time.Unix(0, n.ownGenerated))
	if n.own != nil && bytes.Equal(key, n.ownKey) && age >= 0 && age < reportRefresh {
		n.mu.Unlock()
		return
	}
	r := &pb.ProblemReport{Device: bytes.Clone(n.id.ID[:]), Generated: now.UnixNano(), Problems: problems, Contacts: contacts}
	if r.Generated <= n.ownGenerated {
		// The clock went back: the lists must still grow.
		r.Generated = n.ownGenerated + 1
	}
	n.own, n.ownKey, n.ownGenerated = r, key, r.Generated
	n.mu.Unlock()
	n.saveState()
	n.broadcast(r, identity.DeviceID{})
}

// ownContacts lists this device's last contact with each other one, in the
// order of their IDs. A connected device has no date: the list then only
// changes when a session opens or closes, and its own date says when.
func (n *Node) ownContacts() []*pb.Contact {
	out := []*pb.Contact{}
	for _, ps := range n.model.PeerStatuses() {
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
		if id == n.id.ID || !n.model.IsKnown(id) {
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

// trustedSessions lists the sessions of connected trusted devices but
// except1 and except2.
func (n *Node) trustedSessions(except1, except2 identity.DeviceID) []*protocol.Session {
	n.mu.Lock()
	var ids []identity.DeviceID
	var sessions []*protocol.Session
	for id, e := range n.sessions {
		if id != except1 && id != except2 {
			ids = append(ids, id)
			sessions = append(sessions, e.s)
		}
	}
	n.mu.Unlock()
	var out []*protocol.Session
	for i, id := range ids {
		if d, ok := n.model.Device(id); ok && d.Trust == model.Trusted {
			out = append(out, sessions[i])
		}
	}
	return out
}

// broadcast sends a device's list to the connected trusted devices but
// that device and except.
func (n *Node) broadcast(r *pb.ProblemReport, except identity.DeviceID) {
	for _, s := range n.trustedSessions(identity.DeviceID(r.Device), except) {
		go s.Send(&pb.Message{Body: &pb.Message_ProblemReport{ProblemReport: proto.CloneOf(r)}})
	}
}

// sendReports gives a trusted device that just connected this device's
// list and those it keeps of others.
func (n *Node) sendReports(peer identity.DeviceID, s *protocol.Session) {
	if d, ok := n.model.Device(peer); !ok || d.Trust != model.Trusted {
		return
	}
	keepRemote := n.canKeepProblemReports()
	n.mu.Lock()
	var reports []*pb.ProblemReport
	if n.own != nil {
		reports = append(reports, proto.CloneOf(n.own))
	}
	if keepRemote {
		for id, r := range n.remote {
			if id != peer {
				reports = append(reports, &pb.ProblemReport{Device: bytes.Clone(id[:]), Generated: r.Generated.UnixNano(),
					Problems: problemsToPB(r.Problems), Contacts: contactsToPB(r.Contacts)})
			}
		}
	}
	n.mu.Unlock()
	for _, r := range reports {
		if s.Send(&pb.Message{Body: &pb.Message_ProblemReport{ProblemReport: r}}) != nil {
			return
		}
	}
}

// boundReportGenerated applies the report clock policy at reception and when
// loading persisted state. The boolean is false for a date too far ahead.
func boundReportGenerated(generated, now time.Time) (time.Time, bool) {
	if generated.After(now.Add(maxReportClockSkew)) {
		return time.Time{}, false
	}
	if generated.After(now) {
		generated = now
	}
	return generated, true
}

// canKeepProblemReports reports whether this node may keep and relay other
// devices' problem lists. An untrusted node only sends its own list; callers
// must invoke this without holding n.mu because hasVaults takes a config
// snapshot.
func (n *Node) canKeepProblemReports() bool {
	return !n.selfUntrusted() && !n.hasVaults()
}

// receiveReport keeps a newer list of a known device and relays it. An
// untrusted device may only send its own.
func (n *Node) receiveReport(from identity.DeviceID, r *pb.ProblemReport) {
	if !n.canKeepProblemReports() || r == nil {
		return
	}
	if len(r.Device) != len(identity.DeviceID{}) {
		return
	}
	origin := identity.DeviceID(r.Device)
	sender, ok := n.model.Device(from)
	if origin == n.id.ID || !ok || !n.model.IsKnown(origin) || (sender.Trust != model.Trusted && origin != from) {
		return
	}
	generated, now := time.Unix(0, r.Generated), n.now()
	generated, ok = boundReportGenerated(generated, now)
	if !ok {
		return
	}
	problems := problemsFromPB(r.Problems)
	// The contacts of an untrusted node are left out: it could make a
	// device look present.
	contacts := map[string]time.Time{}
	if d, ok := n.model.Device(origin); ok && d.Trust == model.Trusted {
		contacts = n.contactsFromPB(r.Contacts, generated, now)
	}
	n.mu.Lock()
	if old := n.remote[origin]; old != nil && !generated.After(old.Generated) {
		n.mu.Unlock()
		return
	}
	n.remote[origin] = &remoteReport{Generated: generated, Received: now, Problems: problems, Contacts: contacts, Via: from.String()}
	n.mu.Unlock()
	n.saveState()
	// Relayed as checked here, not as received.
	n.broadcast(&pb.ProblemReport{Device: bytes.Clone(origin[:]), Generated: generated.UnixNano(), Problems: problemsToPB(problems),
		Contacts: contactsToPB(contacts)}, from)
	n.publish(model.Event{Type: "remote-problems", Device: origin.String(),
		Message: fmt.Sprintf("%d problems reported", len(problems))})
}

// receiveDismiss forgets notices at a trusted device's request, or passes
// the request on to the device it is for, when connected to it.
func (n *Node) receiveDismiss(from identity.DeviceID, d *pb.DismissProblems) {
	if !n.canKeepProblemReports() || d == nil {
		return
	}
	if len(d.Target) != 0 && len(d.Target) != len(identity.DeviceID{}) {
		return
	}
	if dev, ok := n.model.Device(from); !ok || dev.Trust != model.Trusted {
		return
	}
	if len(d.Target) == len(identity.DeviceID{}) {
		if target := identity.DeviceID(d.Target); target != n.id.ID {
			if e := n.sessionEntry(target); e != nil && target != from {
				go e.s.Send(&pb.Message{Body: &pb.Message_DismissProblems{DismissProblems: proto.CloneOf(d)}})
			}
			return
		}
	}
	if removed := n.Dismiss(d.Kind, d.Folder, d.Device); removed > 0 {
		n.log.Info("notices dismissed at a trusted device's request", "device", from.Short(), "kind", d.Kind, "removed", removed)
	}
}

// DismissAt dismisses the notices of the device source (empty: this one). The
// request goes to that device, directly or through the connected trusted
// devices, and its notices are hidden here at once; its next list confirms.
// It returns how many were removed here.
func (n *Node) DismissAt(source, kind, folder, device string) (int, error) {
	if source == "" || source == n.id.ID.String() {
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
	var via []*protocol.Session
	if e := n.sessionEntry(id); e != nil {
		via = []*protocol.Session{e.s}
	} else {
		via = n.trustedSessions(id, identity.DeviceID{})
	}
	if len(via) == 0 {
		return 0, fmt.Errorf("%s is not reachable now, directly or through a connected trusted device", d.Name)
	}
	for _, s := range via {
		go s.Send(&pb.Message{Body: &pb.Message_DismissProblems{DismissProblems: proto.CloneOf(req)}})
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
var sharedKinds = map[string]bool{"conflict": true, "no-recovery-sheet": true}

func shared(p Problem) bool { return p.Device != "" || sharedKinds[p.Kind] }

// sameProblem identifies a problem whichever device sees it.
func sameProblem(p Problem) string {
	return p.Kind + "|" + p.Folder + "|" + p.Device + "|" + p.Name
}

// remoteProblems lists the problems other devices reported, but those about
// this device, those already listed (a device absent for all, say), and the
// absence of a device that present says was seen in time.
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
			if p.Device == self || (p.Kind == "stale-device" && present[p.Device]) {
				continue
			}
			if shared(p) {
				k := sameProblem(p)
				if seen[k] {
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
	out := []*pb.Problem{}
	for i, p := range ps {
		if len(out) == maxReportProblems-1 && len(ps)-i > 1 {
			out = append(out, &pb.Problem{Level: StateWarning, Kind: "problems-truncated",
				Message: fmt.Sprintf("%d more problems on this device", len(ps)-i)})
			break
		}
		q := &pb.Problem{Level: p.Level, Kind: p.Kind, Folder: p.Folder, Device: p.Device, Name: p.Name,
			Message: p.Message, Dismissable: p.Action == "dismiss"}
		if !p.Since.IsZero() {
			q.Since = p.Since.UnixNano()
		}
		out = append(out, q)
	}
	return out
}

func levelRank(level string) int {
	if level == StateError {
		return 0
	}
	return 1
}

var kindPattern = regexp.MustCompile(`^[a-z][a-z0-9-]{0,63}$`)

// problemsFromPB checks what a device reports: a problem of an invalid
// shape is left out, long texts are cut. Only the dismiss action travels:
// the others act on files or keys, on the device itself.
func problemsFromPB(ps []*pb.Problem) []Problem {
	out := []Problem{}
	for _, q := range ps {
		if q == nil {
			continue
		}
		if len(out) == maxReportProblems {
			break
		}
		if !kindPattern.MatchString(q.Kind) || len(q.Folder) > maxProblemFolder || !utf8.ValidString(q.Folder) {
			continue
		}
		p := Problem{Level: StateWarning, Kind: q.Kind, Folder: q.Folder, Name: cut(q.Name, maxProblemName),
			Message: cut(q.Message, maxProblemMessage)}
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
		if q.Dismissable {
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
