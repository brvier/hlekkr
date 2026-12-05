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

const (
	// DefaultReportInterval is how often a device may list its problems
	// again after an event; reportIdle how often it does without one, for
	// the states that depend on time only.
	DefaultReportInterval = 10 * time.Second
	reportIdle            = time.Minute

	maxReportProblems = 200
	maxProblemMessage = 1024
	maxProblemName    = 4096
	maxProblemFolder  = 256
)

// remoteReport is the latest list of another device.
type remoteReport struct {
	Generated time.Time `json:"generated"`
	Received  time.Time `json:"received"`
	Problems  []Problem `json:"problems"`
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

// refreshReport lists the local problems and, if they changed, makes a new
// report and sends it to every connected trusted device.
func (n *Node) refreshReport() {
	st, _ := n.localStatus()
	problems := problemsToPB(st.Problems)
	key, _ := json.Marshal(problems)
	n.mu.Lock()
	if n.own != nil && bytes.Equal(key, n.ownKey) {
		n.mu.Unlock()
		return
	}
	r := &pb.ProblemReport{Device: bytes.Clone(n.id.ID[:]), Generated: n.now().UnixNano(), Problems: problems}
	if r.Generated <= n.ownGenerated {
		// The clock went back: the lists must still grow.
		r.Generated = n.ownGenerated + 1
	}
	n.own, n.ownKey, n.ownGenerated = r, key, r.Generated
	n.mu.Unlock()
	n.saveState()
	n.broadcast(r, identity.DeviceID{})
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
	n.mu.Lock()
	var reports []*pb.ProblemReport
	if n.own != nil {
		reports = append(reports, proto.CloneOf(n.own))
	}
	for id, r := range n.remote {
		if id != peer {
			reports = append(reports, &pb.ProblemReport{Device: bytes.Clone(id[:]), Generated: r.Generated.UnixNano(),
				Problems: problemsToPB(r.Problems)})
		}
	}
	n.mu.Unlock()
	for _, r := range reports {
		if s.Send(&pb.Message{Body: &pb.Message_ProblemReport{ProblemReport: r}}) != nil {
			return
		}
	}
}

// receiveReport keeps a newer list of a known device and relays it. An
// untrusted device may only send its own.
func (n *Node) receiveReport(from identity.DeviceID, r *pb.ProblemReport) {
	if len(r.Device) != len(identity.DeviceID{}) {
		return
	}
	origin := identity.DeviceID(r.Device)
	sender, ok := n.model.Device(from)
	if origin == n.id.ID || !ok || !n.model.IsKnown(origin) || (sender.Trust != model.Trusted && origin != from) {
		return
	}
	problems := problemsFromPB(r.Problems)
	generated := time.Unix(0, r.Generated)
	n.mu.Lock()
	if old := n.remote[origin]; old != nil && !generated.After(old.Generated) {
		n.mu.Unlock()
		return
	}
	n.remote[origin] = &remoteReport{Generated: generated, Received: n.now(), Problems: problems}
	n.mu.Unlock()
	n.saveState()
	// Relayed as checked here, not as received.
	n.broadcast(&pb.ProblemReport{Device: bytes.Clone(origin[:]), Generated: r.Generated, Problems: problemsToPB(problems)}, from)
	n.publish(model.Event{Type: "remote-problems", Device: origin.String(),
		Message: fmt.Sprintf("%d problems reported", len(problems))})
}

// receiveDismiss forgets notices at a trusted device's request, or passes
// the request on to the device it is for, when connected to it.
func (n *Node) receiveDismiss(from identity.DeviceID, d *pb.DismissProblems) {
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
		n.remote[id] = &remoteReport{Generated: r.Generated, Received: r.Received, Problems: kept}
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
// this device and those already listed (a device absent for all, say).
func (n *Node) remoteProblems(local []Problem) []Problem {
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
			if p.Device == self {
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
