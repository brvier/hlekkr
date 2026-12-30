package node

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"hlekkr/core/config"
	"hlekkr/core/identity"
	"hlekkr/core/model"
	"hlekkr/core/pairing"
	"hlekkr/core/protocol/pb"
	"hlekkr/core/transport"
)

// Group membership: public keys, signed announcements and revocations
// (docs/CRYPTO.md §4).
//
// The registry (core/pairing) decides who is a member, and the rest follows:
// configuration, folders, notices, what this device signs in turn. Following
// waits for folders to stop and for the disk, so it is not done where the
// statements come in: the reader of a session has the registry decide (hear),
// and followLoop does the rest.

// heard is what received statements changed in the registry and this device
// has not followed yet (followGroup).
type heard struct {
	accepted []received
	ignored  []received // signed by an untrusted device
	// changed: devices that may have left the group. returned: those that an
	// announcement, the one given, brought back from a revocation, until the
	// configuration follows it (settleReturned). crossed: revocations that
	// answer another one (pairing.Batch).
	changed  []identity.DeviceID
	returned map[identity.DeviceID]*pairing.Statement
	crossed  []*pairing.Statement
	// knew: the folder keys that the devices known here had when they left
	// (keysKnownTo). What a session brings next, such as the key renewed
	// because of a removal, is read before the removal is followed.
	knew map[identity.DeviceID]map[string]uint32
	// out: this device was put out of the group.
	out bool
	// contested and unverifiable are for settleGroup.
	contested, unverifiable []identity.DeviceID
}

type received struct {
	*pairing.Statement
	from identity.DeviceID
}

func (h heard) empty() bool {
	return len(h.accepted)+len(h.ignored)+len(h.changed)+len(h.returned)+len(h.contested)+len(h.unverifiable) == 0
}

// ---------------------------------------------------------------- files

func (n *Node) groupPath() string { return filepath.Join(n.paths.StateDir, "group.json") }

// loadGroup reads the registry back, before anything runs. A file that cannot
// be read is set aside, or the next save would replace it. It returns the
// problem to report then, nil otherwise.
func (n *Node) loadGroup() (*Problem, error) {
	path := n.groupPath()
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err == nil {
		err = n.group.Unmarshal(b)
	}
	if err == nil {
		return nil, nil
	}
	kept, aside := setAside(path)
	if aside != nil {
		return nil, fmt.Errorf("%s cannot be read (%w) nor set aside: %w", path, err, aside)
	}
	n.log.Error("group registry unreadable", "file", path, "err", err, "kept", kept)
	first, _, _ := strings.Cut(err.Error(), "\n")
	return &Problem{Level: StateWarning, Kind: "state-unreadable", Name: filepath.Base(kept), Action: "dismiss", Since: n.now(),
		Message: fmt.Sprintf("%s could not be read (%s): the other devices of the group will tell again who is in it, and the file is kept as %s", path, first, kept)}, nil
}

// repairGroup reports a registry that was set aside and saves what could be
// read of it. The revocation of a device may be missing where its announcement
// is not.
func (n *Node) repairGroup(p Problem) {
	n.keepOut()
	n.addNotice(p)
	n.saveGroup()
}

// keepOut keeps the members that are missing here out (addMembers), when the
// files no longer tell why they are.
func (n *Node) keepOut() {
	n.mu.Lock()
	defer n.mu.Unlock()
	for _, st := range n.group.Members() {
		if _, ok := n.firstKnown[st.Subject]; !ok {
			n.firstKnown[st.Subject] = n.now()
		}
	}
}

// revalidateGroup checks a registry read from disk and tells it which issuers
// count here. It runs after the model and restored state have been loaded,
// since trustOf needs both.
func (n *Node) revalidateGroup() {
	n.registryMu.Lock()
	changed, err := n.group.Revalidate(n.trustOf)
	n.registryMu.Unlock()
	if err != nil {
		n.log.Warn("group registry revalidation", "err", err)
	}
	if changed {
		n.saveGroup()
	}
}

func (n *Node) saveGroup() error {
	n.groupSaveMu.Lock()
	defer n.groupSaveMu.Unlock()
	b, err := n.group.Marshal()
	if err == nil {
		err = writeAtomicFile(n.groupPath(), b)
	}
	if err != nil {
		n.log.Error("group registry", "err", err)
	}
	n.noteSave(n.groupPath(), err)
	return err
}

// noteSave records whether a file has what was decided here. While one could
// not be written, a problem says so (saveProblems) and it is tried again
// (retrySaves): a restart would undo what it lacks.
func (n *Node) noteSave(path string, err error) {
	n.mu.Lock()
	failed := n.unsaved[path] != nil
	if err != nil {
		n.unsaved[path] = err
	} else {
		delete(n.unsaved, path)
	}
	n.mu.Unlock()
	if failed != (err != nil) {
		signal(n.reportKick)
	}
}

// unsavedErr returns why files could not be written, nil if they all were.
func (n *Node) unsavedErr() error {
	n.mu.Lock()
	defer n.mu.Unlock()
	var errs []error
	for _, path := range slices.Sorted(maps.Keys(n.unsaved)) {
		errs = append(errs, fmt.Errorf("%s: %w", filepath.Base(path), n.unsaved[path]))
	}
	return errors.Join(errs...)
}

func (n *Node) saveProblems() []Problem {
	n.mu.Lock()
	defer n.mu.Unlock()
	var out []Problem
	for _, path := range slices.Sorted(maps.Keys(n.unsaved)) {
		out = append(out, Problem{Level: StateError, Kind: "save-failed", Name: filepath.Base(path),
			Message: fmt.Sprintf("%s cannot be written (%v): a restart would undo what was decided since, such as the removal of a device. It is tried again every few minutes", path, n.unsaved[path])})
	}
	return out
}

// retrySaves writes the files that could not be.
func (n *Node) retrySaves() {
	if n.unsavedErr() == nil {
		return
	}
	n.groupMu.Lock()
	defer n.groupMu.Unlock()
	n.retrySavesLocked()
}

// retrySavesLocked is retrySaves with groupMu held.
func (n *Node) retrySavesLocked() {
	n.mu.Lock()
	unsaved := maps.Clone(n.unsaved)
	n.mu.Unlock()
	if unsaved[n.statePath()] != nil {
		n.saveState()
	}
	if unsaved[n.groupPath()] != nil {
		n.saveGroup()
	}
	if unsaved[n.paths.ConfigFile] != nil {
		n.cfgMu.Lock()
		n.keepConfig(n.Config())
		n.cfgMu.Unlock()
		n.addMembers()
		n.settleReturned(n.returned())
	}
}

// keepConfig makes a configuration current even if it cannot be saved: what
// the registry decided holds here all the same. Called with cfgMu held.
func (n *Node) keepConfig(c *config.Config) error {
	err := n.commitConfig(c)
	if err == nil {
		return nil
	}
	n.log.Error("save the configuration", "err", err)
	n.mu.Lock()
	n.cfg = c
	n.mu.Unlock()
	if !errors.Is(err, config.ErrChanged) { // the user's doing, reported by configProblems
		n.noteSave(n.paths.ConfigFile, err)
	}
	return err
}

// ---------------------------------------------------------------- registry

// trustOf is the local view of a device as an issuer of statements. A device
// an untrusted node knows through a recovery sheet alone is not one
// (docs/CRYPTO.md §6.7). One that the registry holds as a member counts
// already while it waits to be added (addMembers), or to be added again with
// another trust level.
func (n *Node) trustOf(id identity.DeviceID) (trusted, known bool) {
	n.mu.Lock()
	_, had := n.firstKnown[id]
	back := n.heard.returned[id] != nil
	n.mu.Unlock()
	if d, ok := n.model.Device(id); ok && !back {
		return d.Trust == model.Trusted && !n.isRestored(id), true
	}
	if st := n.group.Announcement(id); st != nil && id != n.id.ID && (back || !had) && !n.group.Revoked(id) {
		return st.Body.Trust == pb.TrustLevel_TRUSTED, true
	}
	return false, false
}

func trustToPB(t model.Trust) pb.TrustLevel {
	if t == model.Untrusted {
		return pb.TrustLevel_UNTRUSTED
	}
	return pb.TrustLevel_TRUSTED
}

func trustFromPB(t pb.TrustLevel) model.Trust {
	if t == pb.TrustLevel_UNTRUSTED {
		return model.Untrusted
	}
	return model.Trusted
}

// selfUntrusted reports whether the group announced this device as
// untrusted: such a device never issues statements on its own.
func (n *Node) selfUntrusted() bool {
	st := n.group.Announcement(n.id.ID)
	return st != nil && st.Body.Trust == pb.TrustLevel_UNTRUSTED
}

// learnKeys records the keys of an authenticated peer.
func (n *Node) learnKeys(p transport.Peer) {
	if _, known := n.group.Keys(p.ID); known {
		return
	}
	n.group.AddKeys(pairing.Keys{Ed25519: p.EdPublic, MLDSA: p.MLPublic})
	n.saveGroup()
}

// deviceName returns the name of a device: a removed one has that of its last
// announcement.
func (n *Node) deviceName(id identity.DeviceID) string {
	if id == n.id.ID {
		return n.model.Name()
	}
	if d, ok := n.model.Device(id); ok && d.Name != "" {
		return d.Name
	}
	if st := n.group.Announcement(id); st != nil && st.Body.SubjectName != "" {
		return st.Body.SubjectName
	}
	return id.Short()
}

// ---------------------------------------------------------------- reception

// receiveStatements is called by the reader of a session (the Statements hook
// of the model), which waits for nothing.
func (n *Node) receiveStatements(from identity.DeviceID, sts []*pb.SignedStatement) {
	n.hear(from, sts)
	signal(n.groupKick)
}

// handleStatements takes statements from a device and returns once this one
// followed them.
func (n *Node) handleStatements(from identity.DeviceID, sts []*pb.SignedStatement) {
	n.hear(from, sts)
	n.followGroup()
}

// hear has the registry decide on statements received together. The devices
// that leave are cut off at once: nothing that comes with the statements, nor
// after them, is for these devices.
func (n *Node) hear(from identity.DeviceID, signed []*pb.SignedStatement) {
	var sts []*pairing.Statement
	for _, ss := range signed[:min(len(signed), pairing.MaxStatements)] {
		st, err := pairing.Decode(ss)
		if err != nil {
			n.publish(model.Event{Type: "statement-rejected", Device: from.String(), Message: err.Error()})
			continue
		}
		sts = append(sts, st)
	}
	for _, id := range n.record(from, sts) {
		n.cut(id)
	}
}

// record is hear for decoded statements. It returns the devices to cut off
// (leaving).
func (n *Node) record(from identity.DeviceID, sts []*pairing.Statement) (gone []identity.DeviceID) {
	n.registryMu.Lock()
	defer n.registryMu.Unlock()
	wasLeaving := map[identity.DeviceID]bool{} // for each device known here
	for _, d := range n.model.Devices() {
		wasLeaving[d.ID] = n.leaving(d.ID)
	}
	wasOut := n.group.Revoked(n.id.ID)
	b := n.group.Receive(from, sts, n.trustOf, n.now())
	isOut := n.group.Revoked(n.id.ID)

	n.mu.Lock()
	h := &n.heard
	h.changed = append(h.changed, b.GaveWay...)
	for _, st := range b.Accepted {
		h.accepted = append(h.accepted, received{st, from})
		if !st.IsAnnounce() {
			h.changed = append(h.changed, st.Subject)
		}
	}
	for _, r := range b.Refused {
		if r.Verdict == pairing.Postdated && len(n.postdated) < maxPostdated {
			n.postdated[r.Hash] = received{r.Statement, from}
		}
		switch {
		case r.Verdict != pairing.UntrustedIssuer:
			n.publish(model.Event{Type: "statement-rejected", Device: from.String(),
				Message: fmt.Sprintf("statement by %s: %s", r.Issuer.Short(), r.Verdict)})
		case len(h.ignored) < maxIgnoredStatements:
			h.ignored = append(h.ignored, received{r.Statement, from})
		}
	}
	h.crossed = append(h.crossed, b.Crossed...)
	h.out = h.out || isOut && !wasOut
	h.contested = append(h.contested, b.Contested...)
	for id := range b.Returned {
		if h.returned == nil {
			h.returned = map[identity.DeviceID]*pairing.Statement{}
		}
		h.returned[id] = nil
	}
	for id := range h.returned {
		// The latest one: a second member may have paired it as well.
		h.returned[id] = n.group.Announcement(id)
	}
	maps.DeleteFunc(h.returned, func(_ identity.DeviceID, st *pairing.Statement) bool { return st == nil })
	// A member that is missing here and once was not stays out (addMembers),
	// unless it was out of the group meanwhile, or this device was.
	var back []identity.DeviceID
	for id := range n.firstKnown {
		if wasOut && !isOut || b.Returned[id] || slices.Contains(b.GaveWay, id) {
			back = append(back, id)
		}
	}
	n.mu.Unlock()
	for _, id := range back {
		// Asked now that the registry holds it as a member: one that is still
		// here may be on its way out (dropRevoked).
		if !n.model.IsKnown(id) {
			n.forgetFirst(id)
		}
	}

	for id, was := range wasLeaving {
		if was || !n.leaving(id) {
			continue
		}
		gone = append(gone, id)
		keys := n.keysKnownTo(id)
		n.mu.Lock()
		if n.heard.knew == nil {
			n.heard.knew = map[identity.DeviceID]map[string]uint32{}
		}
		n.heard.knew[id] = keys
		n.heard.changed = append(n.heard.changed, id)
		n.mu.Unlock()
	}
	return gone
}

// described looks at the list by which a device describes the group, once the
// registry decided on it (hear): the members that this device alone can make
// known to that one are to be announced again (settleGroup). The list of a
// device that was away may hold a single statement, or none. That is done once
// for a session: the members would sign in turn, without end, for a device
// that keeps describing nothing.
func (n *Node) described(from identity.DeviceID, list []*pb.SignedStatement) {
	if n.leaving(from) {
		return
	}
	sts := decoded(list)
	n.registryMu.Lock()
	unverifiable := n.group.Unverifiable(from, sts)
	n.registryMu.Unlock()
	if len(unverifiable) == 0 {
		return
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if e := n.sessions[from]; e != nil {
		if e.introduced {
			return
		}
		e.introduced = true
	}
	n.heard.unverifiable = append(n.heard.unverifiable, unverifiable...)
	signal(n.groupKick)
}

// decoded returns the statements of a list that can be read: hear reports the
// others.
func decoded(list []*pb.SignedStatement) (sts []*pairing.Statement) {
	for _, ss := range list[:min(len(list), pairing.MaxStatements)] {
		if st, err := pairing.Decode(ss); err == nil {
			sts = append(sts, st)
		}
	}
	return sts
}

// maxPostdated bounds the announcements kept until the clock reaches them.
const maxPostdated = 200

// hearAgain has the registry decide again on the announcements that were dated
// too far ahead of the clock of this device, once it is close enough: it may
// have been set right.
func (n *Node) hearAgain() {
	limit := n.now().Add(pairing.MaxClockSkew).Unix()
	due := map[identity.DeviceID][]*pairing.Statement{}
	n.mu.Lock()
	maps.DeleteFunc(n.postdated, func(_ [32]byte, r received) bool {
		if r.Body.IssuedAt > limit {
			return false
		}
		due[r.from] = append(due[r.from], r.Statement)
		return true
	})
	n.mu.Unlock()
	for from, sts := range due {
		for _, id := range n.record(from, sts) {
			n.cut(id)
		}
		signal(n.groupKick)
	}
}

// leaving tells whether a device known here is about to be removed: the group
// revoked it, or took it back with another trust level (followGroup).
func (n *Node) leaving(id identity.DeviceID) bool {
	if n.group.Revoked(id) {
		return true
	}
	n.mu.Lock()
	st := n.heard.returned[id]
	n.mu.Unlock()
	if st == nil {
		return false
	}
	d, ok := n.model.Device(id)
	return ok && d.Trust != trustFromPB(st.Body.Trust)
}

// followLoop follows what the readers of the sessions hear.
func (n *Node) followLoop() {
	defer n.wg.Done()
	for {
		select {
		case <-n.groupKick:
			n.followGroup()
		case <-n.ctx.Done():
			return
		}
	}
}

// followGroup makes what was heard effective here, from what the registry
// holds now.
func (n *Node) followGroup() {
	n.groupMu.Lock()
	defer n.groupMu.Unlock()
	n.mu.Lock()
	h := n.heard
	n.heard = heard{returned: maps.Clone(h.returned), contested: h.contested, unverifiable: h.unverifiable}
	n.mu.Unlock()
	if h.empty() {
		return
	}
	if len(h.accepted)+len(h.changed) > 0 {
		// The state first: with the registry alone, a restart would take a
		// device that comes back for one that the user took out by hand.
		n.saveState()
		n.saveGroup()
	}
	for _, r := range h.ignored {
		n.untrustedStatement(r.from, r.Statement)
	}
	if slices.ContainsFunc(h.accepted, func(r received) bool { return !r.IsAnnounce() && !n.group.Revoked(r.Subject) }) {
		// A revocation that is lifted already: alone, it would take effect
		// where it was not known (docs/CRYPTO.md §4).
		n.model.ResendClusterConfig()
	} else {
		for _, r := range h.accepted {
			n.relay(r.Statement, r.from)
		}
	}
	n.noteRevocations(h)
	if n.stopping.Load() {
		return // followRegistry does the rest at the next start
	}

	for _, id := range h.changed {
		n.dropRevoked(id, h.knew[id])
	}
	n.dropReturned(h.returned, h.knew)
	for _, r := range h.accepted {
		d, known := n.model.Device(r.Subject)
		if !known || !r.IsAnnounce() || n.group.Announcement(r.Subject) != r.Statement || n.group.Revoked(r.Subject) {
			continue
		}
		// Trust of a known device never changes from the network. A device
		// known through a recovery sheet is now vouched for by the group.
		if trustFromPB(r.Body.Trust) == d.Trust {
			n.promoteRestored(r.Subject, "announced by "+n.deviceName(r.Issuer))
		} else {
			n.announcedAs(r.Statement)
		}
	}
	n.addMembers()
	n.settleReturned(h.returned)
	n.restate(false)
	if slices.ContainsFunc(h.accepted, func(r received) bool { return r.IsAnnounce() && r.Subject == n.id.ID }) {
		// This device may just have learned that it is an untrusted node:
		// folders offered before become vaults.
		n.keepOffers()
	}
}

// followRegistry is followGroup at startup, for everything the registry holds:
// this device may have stopped before it followed what it heard last, or
// before that could be saved.
func (n *Node) followRegistry() {
	n.groupMu.Lock()
	defer n.groupMu.Unlock()
	for _, d := range n.model.Devices() {
		n.dropRevoked(d.ID, nil)
	}
	returned := n.returned()
	n.dropReturned(returned, nil)
	n.addMembers()
	n.settleReturned(returned)
	n.settleNotices()
	for _, d := range n.model.Devices() {
		// The configuration may be an old one that was put back.
		if st := n.group.Announcement(d.ID); st != nil && trustFromPB(st.Body.Trust) != d.Trust {
			n.announcedAs(st)
		}
	}
}

// announcedAs warns that a member gives a known device another trust level
// than this one does.
func (n *Node) announcedAs(st *pairing.Statement) {
	n.trustNotice(st.Subject, fmt.Sprintf("%s announces %s as %s", n.deviceName(st.Issuer), n.deviceName(st.Subject), trustFromPB(st.Body.Trust)))
}

func (n *Node) returned() map[identity.DeviceID]*pairing.Statement {
	n.mu.Lock()
	defer n.mu.Unlock()
	return maps.Clone(n.heard.returned)
}

// dropReturned removes the devices that came back with another trust level:
// the folders were shared with them under the former one.
func (n *Node) dropReturned(returned map[identity.DeviceID]*pairing.Statement, knew map[identity.DeviceID]map[string]uint32) {
	for id := range returned {
		if d, ok := n.model.Device(id); ok && !n.group.Revoked(id) && n.leaving(id) {
			n.dropPeer(id, d, knew[id])
		}
	}
}

// settleReturned forgets the returns that the configuration follows. One that
// could not be written there waits for the next start (state.json): the file
// still has the device under its former trust level.
func (n *Node) settleReturned(returned map[identity.DeviceID]*pairing.Statement) {
	done := map[identity.DeviceID]bool{}
	for id, st := range returned {
		d, ok := n.model.Device(id)
		done[id] = n.group.Revoked(id) || ok && d.Trust == trustFromPB(st.Body.Trust)
	}
	n.mu.Lock()
	before := len(n.heard.returned)
	maps.DeleteFunc(n.heard.returned, func(id identity.DeviceID, st *pairing.Statement) bool { return returned[id] == st && done[id] })
	settled := len(n.heard.returned) < before
	n.mu.Unlock()
	if settled {
		n.saveState()
	}
}

// dropRevoked removes a device if the registry holds it revoked (dropPeer).
func (n *Node) dropRevoked(id identity.DeviceID, knew map[string]uint32) {
	d, known := n.model.Device(id)
	revs := n.group.Revocations(id)
	if !known || len(revs) == 0 {
		return
	}
	if err := n.dropPeer(id, d, knew); errors.Is(err, errNodeStopped) {
		return
	}
	if !n.group.Revoked(id) {
		// The group took it back meanwhile, while record still saw it here.
		n.forgetFirst(id)
		n.saveState()
	}
	by := revs[0].Issuer
	n.publish(model.Event{Type: "device-revoked", Device: id.String(), Name: d.Name,
		Message: fmt.Sprintf("%s revoked by %s", d.Name, n.deviceName(by)),
		Data:    map[string]string{"by": by.String()}})
}

// decidedHere forgets the return of a device whose trust level the user has
// just decided here.
func (n *Node) decidedHere(id identity.DeviceID) {
	n.mu.Lock()
	delete(n.heard.returned, id)
	n.mu.Unlock()
}

// forgetFirst has addMembers add a device again: it was out of the group, and
// is missing here for that reason.
func (n *Node) forgetFirst(id identity.DeviceID) {
	n.mu.Lock()
	delete(n.firstKnown, id)
	n.mu.Unlock()
}

// addMembers adds the members that this device never had. One that it had and
// that is missing, the user took out of the configuration by hand: it stays
// out until it is paired again.
func (n *Node) addMembers() {
	for _, st := range n.group.Members() {
		id, b := st.Subject, st.Body
		n.mu.Lock()
		_, had := n.firstKnown[id]
		n.mu.Unlock()
		if had || n.model.IsKnown(id) {
			continue
		}
		p := config.Peer{
			ID: id.String(), Name: b.SubjectName, Addresses: slices.Clone(b.Addresses),
			Trust: trustFromPB(b.Trust).String(), Hub: b.Hub, IntroducedBy: st.Issuer.String(),
		}
		if err := n.addPeerConfig(p); errors.Is(err, errNodeStopped) {
			return
		} else if err != nil {
			n.log.Error("introduced device", "device", id.Short(), "err", err)
			if errors.Is(err, ErrInternal) {
				n.noteSave(n.paths.ConfigFile, err)
			}
			continue
		}
		n.startDialer(id)
		n.publish(model.Event{Type: "device-introduced", Device: id.String(), Name: b.SubjectName,
			Message: fmt.Sprintf("%s added by %s (%s)", b.SubjectName, n.deviceName(st.Issuer), p.Trust),
			Data:    map[string]string{"by": st.Issuer.String(), "trust": p.Trust}})
	}
}

// ---------------------------------------------------------------- statements of this device

func statementMessage(st *pairing.Statement) *pb.Message {
	if st.IsAnnounce() {
		return &pb.Message{Body: &pb.Message_DeviceAnnounce{DeviceAnnounce: &pb.DeviceAnnounce{Statement: st.Signed}}}
	}
	return &pb.Message{Body: &pb.Message_DeviceRevoke{DeviceRevoke: &pb.DeviceRevoke{Statement: st.Signed}}}
}

// relay sends a statement to every connected peer except its source.
func (n *Node) relay(st *pairing.Statement, except identity.DeviceID) {
	n.model.Broadcast(statementMessage(st), except)
}

// settleGroup signs what this device has to state again (docs/CRYPTO.md
// §4): its own revocation of the devices left revoked by an issuer that does
// not count any more, and its own announcement of each known device that has
// none a newcomer could use, so that devices paired later learn the whole
// group. With own, of each known device that another one announced as well: a
// device being paired here trusts this one only (docs/CRYPTO.md §5). An
// untrusted or revoked device signs nothing. Called with n.groupMu held;
// the caller saves the registry and relays what is returned.
func (n *Node) settleGroup(own bool) []*pairing.Statement {
	n.settleNotices()
	n.mu.Lock()
	contested, unverifiable := n.heard.contested, n.heard.unverifiable
	n.heard.contested, n.heard.unverifiable = nil, nil
	n.mu.Unlock()
	if n.selfUntrusted() || n.hasVaults() || n.group.Revoked(n.id.ID) {
		return nil
	}

	n.registryMu.Lock()
	n.group.SetTrust(n.trustOf)
	made, err := n.group.Second(n.id, contested, n.now())
	if err != nil {
		n.log.Error("second revocations", "err", err)
	}
	before := n.group.RevokedBy(n.id.ID)
	taken, err := n.group.TakeOver(n.id, identity.DeviceID{}, n.now())
	if err != nil {
		n.log.Error("take over revocations", "err", err)
	}
	made = append(made, taken...)
	for _, d := range n.model.Devices() {
		keys, ok := n.group.Keys(d.ID)
		if !ok || n.isRestored(d.ID) {
			continue
		}
		st, err := n.group.Refresh(n.id, pairing.AnnounceInfo{Keys: keys, Name: d.Name, Trust: trustToPB(d.Trust),
			Hub: d.Hub, Addresses: d.Addresses}, n.now(), own || slices.Contains(unverifiable, d.ID))
		if err != nil {
			n.log.Error("announce", "device", d.ID.Short(), "err", err)
			continue
		}
		if st != nil {
			n.group.Record(st)
			made = append(made, st)
		}
	}
	n.registryMu.Unlock()
	n.noteTakenOver(before, taken)
	return made
}

// announceKnown settles the group description and relays what was signed.
// own: a device is being paired here (settleGroup).
func (n *Node) announceKnown(own bool) {
	n.groupMu.Lock()
	defer n.groupMu.Unlock()
	n.restate(own)
}

// restate is announceKnown with groupMu held.
func (n *Node) restate(own bool) {
	made := n.settleGroup(own)
	if len(made) == 0 {
		return
	}
	n.saveGroup()
	for _, st := range made {
		n.relay(st, identity.DeviceID{})
	}
}

// ---------------------------------------------------------------- removal

// RevokePeer removes a device and signs its revocation, which every member
// applies (SPEC.md §5). The device is out once this returns, whatever the
// error: one that wraps ErrInternal tells that a file could not be written,
// and that a restart would undo it until then.
func (n *Node) RevokePeer(id identity.DeviceID) error {
	shared := n.keepersOf(id)
	err := n.revokePeer(id)
	n.settle(n.opts.StorageWait, shared...)
	return err
}

func (n *Node) revokePeer(id identity.DeviceID) error {
	n.groupMu.Lock()
	defer n.groupMu.Unlock()
	d, known := n.model.Device(id)
	if !known {
		return n.revokeUnknown(id)
	}
	name, how := n.deviceName(id), "revoked by this device"
	const alone = "removed from this device alone"
	node := n.selfUntrusted() || n.hasVaults()
	out := n.group.Revocations(n.id.ID)
	if slices.ContainsFunc(out, func(r *pairing.Statement) bool { return r.Issuer == id && !node }) {
		out = nil // the one revocation that counts from a device that is out
	}
	switch {
	case n.isRestored(id): // known by a recovery sheet, no member
		how, out = alone, nil
	case len(out) > 0:
		how = alone
	case node:
		return errors.New("this device is an untrusted node: the group would not follow it. Remove the device on a trusted one, by its full identifier if that one does not know it")
	default:
		if err := n.revoke(id); err != nil {
			return fmt.Errorf("%w: %w", ErrInternal, err)
		}
	}
	if err := n.forgetPeer(id, d); err != nil && !n.group.Revoked(id) {
		return err // nothing else holds the device out
	}
	if len(out) > 0 {
		n.noteOut(out[0], ": "+name+" is removed from this one alone, the other devices of the group keep it")
	}
	n.publish(model.Event{Type: "device-revoked", Device: id.String(), Name: name,
		Message: name + " " + how, Data: map[string]string{"by": n.id.ID.String()}})
	// The devices it had announced get an announcement that still counts.
	n.restate(false)
	return n.removalErr(id)
}

// revokeUnknown is revokePeer for a device that is not known here: another one
// may hold it, as the untrusted nodes hold the lost devices after a restoration
// (docs/CRYPTO.md §4).
func (n *Node) revokeUnknown(id identity.DeviceID) error {
	switch {
	case n.group.Revoked(id) && n.unsavedErr() != nil:
		n.retrySavesLocked() // the user asks again for a removal that was not written
		return n.removalErr(id)
	case n.group.Revoked(id), id == n.id.ID, n.selfUntrusted(), n.hasVaults(), n.group.Revoked(n.id.ID):
		return fmt.Errorf("%w: device %s", ErrNotFound, id.Short())
	}
	name := n.deviceName(id)
	if st := n.group.Announcement(id); st == nil || trustFromPB(st.Body.Trust) == model.Trusted {
		// Saved before the revocation, after which nobody would ask any more.
		n.needKeyRotation(id, name, n.currentKeys())
	}
	if err := n.revoke(id); err != nil {
		return fmt.Errorf("%w: %w", ErrInternal, err)
	}
	n.publish(model.Event{Type: "device-revoked", Device: id.String(), Name: name,
		Message: name + " revoked by this device, which does not know it", Data: map[string]string{"by": n.id.ID.String()}})
	n.restate(false)
	return n.removalErr(id)
}

// revoke signs the revocation of a device, records it and sends it. What the
// device had revoked itself comes first: a peer never holds the second without
// the first.
func (n *Node) revoke(id identity.DeviceID) error {
	n.registryMu.Lock()
	n.group.SetTrust(n.trustOf)
	before := n.group.RevokedBy(n.id.ID)
	taken, err := n.group.TakeOver(n.id, id, n.now())
	made := slices.Clone(taken)
	if err == nil {
		var st *pairing.Statement
		if st, err = n.group.Revoke(n.id, id, n.now()); err == nil {
			n.group.Record(st)
			made = append(made, st)
		}
	}
	n.registryMu.Unlock()
	if err != nil {
		return err
	}
	n.saveGroup()
	n.cut(id)
	for _, st := range made {
		n.relay(st, identity.DeviceID{})
	}
	n.noteTakenOver(before, taken)
	return nil
}

func (n *Node) removalErr(id identity.DeviceID) error {
	if err := n.unsavedErr(); err != nil {
		return fmt.Errorf("%w: %s is removed, but a restart would undo that until this can be written: %w", ErrInternal, n.deviceName(id), err)
	}
	return nil
}

// forgetPeer is dropPeer for a device that leaves now.
func (n *Node) forgetPeer(id identity.DeviceID, d model.Device) error {
	return n.dropPeer(id, d, nil)
}

// dropPeer cuts a device off and removes it from the configuration, from every
// folder and from the model. It is gone in any case, even if the configuration
// cannot be written, unless the node is stopping. A trusted device knew the
// folder keys: those folders need a new key. knew is what keysKnownTo returned
// when it left the group, nil if that is now.
func (n *Node) dropPeer(id identity.DeviceID, d model.Device, knew map[string]uint32) error {
	if knew == nil {
		knew = n.keysKnownTo(id)
	}
	n.stopDialer(id)
	n.cut(id)
	announced := n.group.Announcement(id) != nil
	n.cfgMu.Lock()
	defer n.cfgMu.Unlock()
	if n.stopping.Load() {
		return errNodeStopped
	}
	is := func(s string) bool { return namesDevice(s, id) }
	c := n.Config()
	c.Peers = slices.DeleteFunc(c.Peers, func(p config.Peer) bool { return is(p.ID) })
	var shared []string
	for i := range c.Folders {
		if f := &c.Folders[i]; slices.ContainsFunc(f.Devices, is) {
			f.Devices = slices.DeleteFunc(f.Devices, is)
			shared = append(shared, f.ID)
		}
	}
	if d.Trust == model.Trusted {
		// Saved before the configuration, which will not tell any more which
		// folders the device had.
		n.needKeyRotation(id, d.Name, knew)
	}
	n.mu.Lock()
	if !announced || n.heard.returned[id] != nil {
		// The group may announce it later, or has done so already, with
		// another trust level: it is then added (addMembers).
		delete(n.firstKnown, id)
	}
	delete(n.discovered, id)
	n.mu.Unlock()
	n.saveState()
	err := n.keepConfig(c)
	if err == nil && n.isRestored(id) {
		// Not before: the configuration would hold an ordinary device.
		n.mu.Lock()
		delete(n.restored, id)
		n.untold[id] = true
		trimMap(n.untold, maxRejectedPeers)
		n.mu.Unlock()
		n.saveState()
	}
	n.model.RemoveDevice(id)
	n.stopWaiting(id.String()) // a restoration may wait for this node
	for _, f := range shared {
		n.restartFolder(f)
	}
	return err
}

// namesDevice tells whether an ID of the configuration, which may be written in
// another form, is the one of a device.
func namesDevice(s string, id identity.DeviceID) bool {
	got, err := identity.ParseDeviceID(s)
	return err == nil && got == id
}

const (
	// farewell bounds how long a removed device is told that it was.
	farewell = 5 * time.Second
	// A removed device that calls is let in again to hear it after tellRetry
	// when it did not hear it to the end, after tellAgain when it did: it may
	// have lost it since.
	tellRetry = time.Minute
	tellAgain = 24 * time.Hour
	// removedReason closes the connections of a removed device.
	removedReason = "removed from the group"
)

// cut ends the session of a device that was removed. It is first told so, if it
// takes it (parting): nobody else tells it.
func (n *Node) cut(id identity.DeviceID) {
	e := n.sessionEntry(id)
	if e == nil || !n.model.Connected(id) {
		return
	}
	n.model.OnDisconnected(e.s, errors.New(removedReason))
	if !n.addWork(1) {
		return // the node is stopping: every session is being closed
	}
	say := n.parting(id)
	go func() {
		defer n.wg.Done()
		defer time.AfterFunc(farewell, func() { e.s.Close(removedReason) }).Stop()
		for _, m := range say {
			if e.s.Send(m) != nil {
				break
			}
		}
		e.s.Close(removedReason)
	}()
}

// parting is what a device that was removed is told: the revocations that say
// so. None names a device that this node only knew through a recovery sheet: it
// is told that nothing is shared with it any more (docs/CRYPTO.md §6.7).
func (n *Node) parting(id identity.DeviceID) (say []*pb.Message) {
	for _, st := range n.group.Revocations(id) {
		say = append(say, statementMessage(st))
	}
	n.mu.Lock()
	_, restored := n.restored[id]
	restored = restored || n.untold[id]
	n.mu.Unlock()
	if len(say) == 0 && restored {
		cc := &pb.ClusterConfig{DeviceName: n.model.Name(), Shared: &pb.FolderList{}}
		cc.Addresses, cc.Hub = n.advertise()
		say = append(say, &pb.Message{Body: &pb.Message_ClusterConfig{ClusterConfig: cc}})
	}
	return say
}

// told is what a removed device that called heard.
type told struct {
	revocation [32]byte
	again      time.Time // not let in for the same one before
}

// letHear reports whether a removed device that calls is let in, to be told so
// (tellRemoved).
func (n *Node) letHear(id identity.DeviceID) bool {
	why := n.group.Revocations(id)
	n.mu.Lock()
	defer n.mu.Unlock()
	var last [32]byte
	if len(why) > 0 {
		last = why[len(why)-1].Hash
	} else if !n.untold[id] {
		return false
	}
	if t := n.told[id]; t.revocation == last && n.now().Before(t.again) {
		return false
	}
	n.told[id] = told{last, n.now().Add(tellRetry)}
	trimMap(n.told, maxRejectedPeers)
	return true
}

// tellRemoved tells the device that calls that it was removed. It was not
// connected then (cut), and would only find its connections refused: its user
// would believe that all is well.
func (n *Node) tellRemoved(c *transport.Conn) {
	defer c.Close()
	defer context.AfterFunc(n.ctx, func() { c.Close() })()
	deadline := time.Now().Add(farewell)
	c.SetWriteDeadline(deadline)
	c.SetReadDeadline(deadline)
	say := append(n.parting(c.Peer.ID), &pb.Message{Body: &pb.Message_Close{Close: &pb.Close{Reason: removedReason}}})
	for _, m := range say {
		if c.WriteMessage(m) != nil {
			return
		}
	}
	// It is describing its folders: hung up on before that is read, it could
	// lose what it was just told. It hangs up once it has read it.
	if _, err := io.Copy(io.Discard, c); err != nil {
		return
	}
	n.mu.Lock()
	n.told[c.Peer.ID] = told{n.told[c.Peer.ID].revocation, n.now().Add(tellAgain)}
	untold := n.untold[c.Peer.ID]
	delete(n.untold, c.Peer.ID)
	n.mu.Unlock()
	if untold {
		n.saveState()
	}
}

// ---------------------------------------------------------------- notices

// noteRevocations reports the revocations received that put this device out,
// and those that two devices made of each other.
func (n *Node) noteRevocations(h heard) {
	if revs := n.group.Revocations(n.id.ID); h.out && len(revs) > 0 {
		n.noteOut(revs[0], "")
		n.publish(model.Event{Type: "self-revoked", Device: revs[0].Issuer.String()})
	}
	for _, st := range h.crossed {
		a, b := st.Issuer, st.Subject
		if b == n.id.ID || !n.group.Revoked(a) || !n.group.Revoked(b) {
			continue
		}
		if bytes.Compare(a[:], b[:]) > 0 {
			a, b = b, a
		}
		both := n.deviceName(a) + ", " + n.deviceName(b)
		n.addNotice(Problem{Level: StateWarning, Kind: "revocation-conflict", Device: a.String(), Other: b.String(), Name: both,
			Message: both + ": each revoked the other, and both are out of the group until one of them is paired again with a device that is still in it",
			Action:  "dismiss", Since: n.now()})
	}
}

// changeGroup has this device, removed from its group and joining the one of
// member, leave the former for good: nobody in the new one will ever name the
// revocation of this device, and those it would go on vouching for would count
// there. It comes before anything else of the pairing: a session opened
// meanwhile would describe the former group. Nothing changes when there, the
// group that the member describes, is the same one (docs/CRYPTO.md §5).
func (n *Node) changeGroup(member identity.DeviceID, name string, there *pairing.Group) {
	n.groupMu.Lock()
	defer n.groupMu.Unlock()
	by := n.group.Revocations(n.id.ID)
	if len(by) == 0 {
		return
	}
	group := n.group.OtherGroup(member, there)
	if group == nil {
		return
	}
	// The configuration first: stopped in between, this device is still out of
	// its former group, and has to be paired again.
	what := "this device was revoked by " + n.deviceName(by[0].Issuer) + ", then left its group for the one of " + name
	var left []string
	here := map[identity.DeviceID]bool{}
	for _, d := range n.model.Devices() {
		if group[d.ID] || n.isRestored(d.ID) {
			here[d.ID] = true
			continue
		}
		name := n.deviceName(d.ID)
		if err := n.forgetPeer(d.ID, d); errors.Is(err, errNodeStopped) {
			return
		}
		left = append(left, name)
		n.publish(model.Event{Type: "device-revoked", Device: d.ID.String(), Name: name,
			Message: name + " removed from this device alone: it is in the group that this one left"})
	}
	if len(left) > 0 {
		what += ". It no longer shares anything with " + strings.Join(left, ", ")
	}

	n.registryMu.Lock()
	n.group.Leave()
	n.mu.Lock()
	n.heard = heard{}
	// One that the user had taken off this device may be a member there.
	maps.DeleteFunc(n.firstKnown, func(id identity.DeviceID, _ time.Time) bool { return !here[id] })
	n.mu.Unlock()
	n.registryMu.Unlock()
	n.saveState()
	n.saveGroup()
	n.settleNotices()
	// Without a device, it stays until the user dismisses it.
	n.addNotice(Problem{Level: StateWarning, Kind: "self-revoked", Message: what, Action: "dismiss", Since: n.now()})
}

// noteOut reports that this device is out of the group, and what follows.
func (n *Node) noteOut(by *pairing.Statement, what string) {
	n.addNotice(Problem{Level: StateWarning, Kind: "self-revoked", Device: by.Issuer.String(),
		Message: "this device was revoked by " + n.deviceName(by.Issuer) + what, Action: "dismiss", Since: n.now()})
}

// noteTakenOver reports the devices that stay out by the word of one that was
// removed: this device repeats it (taken). Not those that it held revoked
// itself (before), that another member revoked as well, or that a conflict
// already tells of.
func (n *Node) noteTakenOver(before map[identity.DeviceID]bool, taken []*pairing.Statement) {
	for _, st := range taken {
		id := st.Subject
		others := slices.ContainsFunc(n.group.Revocations(id), func(r *pairing.Statement) bool { return r.Issuer != n.id.ID })
		if before[id] || others || n.inConflict(id) {
			continue
		}
		n.addNotice(Problem{Level: StateWarning, Kind: "revocation-kept", Device: id.String(), Action: "dismiss", Since: n.now(),
			Message: n.deviceName(id) + " stays out of the group although the device that had revoked it was removed: pair it again if it was not meant to be"})
	}
}

func (n *Node) inConflict(id identity.DeviceID) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	for _, p := range n.notices {
		if p.Kind == "revocation-conflict" && (p.Device == id.String() || p.Other == id.String()) {
			return true
		}
	}
	return false
}

// settleNotices withdraws the notices of revocations that no longer hold.
func (n *Node) settleNotices() {
	back := func(s string) bool {
		id, err := identity.ParseDeviceID(s)
		return err == nil && !n.group.Revoked(id)
	}
	self := n.id.ID.String()
	n.mu.Lock()
	before := len(n.notices)
	maps.DeleteFunc(n.notices, func(_ string, p Problem) bool {
		switch p.Kind {
		case "self-revoked":
			return p.Device != "" && back(self) // without: the group that this device left
		case "revocation-kept":
			return back(p.Device)
		case "revocation-conflict":
			return back(p.Device) || back(p.Other)
		}
		return false
	})
	withdrawn := len(n.notices) < before
	n.mu.Unlock()
	if withdrawn {
		n.saveState()
		signal(n.reportKick)
	}
}

// maxIgnoredStatements bounds the memory of reported untrusted statements.
const maxIgnoredStatements = 256

func (n *Node) untrustedStatement(from identity.DeviceID, st *pairing.Statement) {
	h := hex.EncodeToString(st.Hash[:])
	n.mu.Lock()
	seen := slices.Contains(n.ignoredStatements, h)
	if !seen {
		n.ignoredStatements = append(n.ignoredStatements, h)
		if over := len(n.ignoredStatements) - maxIgnoredStatements; over > 0 {
			n.ignoredStatements = slices.Delete(n.ignoredStatements, 0, over)
		}
	}
	n.mu.Unlock()
	if seen {
		return
	}
	kind := "revocation"
	if st.IsAnnounce() {
		kind = "announcement"
	}
	restored := n.isRestored(st.Issuer)
	who := "untrusted"
	if restored {
		who = "restored"
	}
	msg := fmt.Sprintf("%s of %s issued by the %s device %s was ignored", kind, st.Subject.Short(), who, n.deviceName(st.Issuer))
	// A restored device announces the node as any trusted device would:
	// nothing to look into, an event is enough.
	if !restored {
		n.addNotice(Problem{Level: StateWarning, Kind: "untrusted-statement", Device: st.Issuer.String(),
			Message: msg, Action: "dismiss", Since: n.now()})
	}
	n.publish(model.Event{Type: "untrusted-statement", Device: st.Issuer.String(), Message: msg,
		Data: map[string]string{"relayedBy": from.String(), "subject": st.Subject.String()}})
}

var errNoChange = errors.New("no change")
