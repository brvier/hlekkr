package node

import (
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"

	"hlekkr/core/config"
	"hlekkr/core/engine"
	"hlekkr/core/identity"
	"hlekkr/core/model"
	"hlekkr/core/pairing"
	"hlekkr/core/protocol/pb"
	"hlekkr/core/transport"
)

// Group membership: public keys, signed announcements and revocations
// (docs/CRYPTO.md §4).

func (n *Node) groupPath() string { return filepath.Join(n.paths.StateDir, "group.json") }

func (n *Node) loadGroup() error {
	b, err := os.ReadFile(n.groupPath())
	if err != nil {
		return nil
	}
	if err := n.group.Unmarshal(b); err != nil {
		n.log.Warn("group registry partly unreadable", "err", err)
		return err
	}
	return nil
}

// revalidateGroup applies the same trust boundary to a registry read from
// disk as to statements received from the network. It runs after the model
// and restored state have been loaded, since trustOf needs both.
func (n *Node) revalidateGroup() {
	n.groupMu.Lock()
	changed, err := n.group.Revalidate(n.trustOf, n.historicalIssuer)
	n.groupMu.Unlock()
	if err != nil {
		n.log.Warn("group registry revalidation", "err", err)
	}
	if changed {
		n.saveGroup()
	}
}

func (n *Node) saveGroup() {
	n.groupSaveMu.Lock()
	defer n.groupSaveMu.Unlock()
	b, err := n.group.Marshal()
	if err != nil {
		n.log.Error("group registry", "err", err)
		return
	}
	if err := writeAtomicFile(n.groupPath(), b); err != nil {
		n.log.Error("group registry", "err", err)
	}
}

// trustOf is the local view of a device as an issuer of statements. A
// device an untrusted node knows through a recovery sheet alone is not one
// (docs/CRYPTO.md §6.7).
func (n *Node) trustOf(id identity.DeviceID) (trusted, known bool) {
	d, ok := n.model.Device(id)
	if !ok {
		return false, false
	}
	return d.Trust == model.Trusted && !n.isRestored(id), true
}

// historicalIssuer identifies a device which was known when its statements
// were accepted, but which startup revocation handling has since removed from
// the configuration. Only a device in firstKnown and still revoked in the
// loaded registry qualifies; an arbitrary unknown key does not.
func (n *Node) historicalIssuer(id identity.DeviceID) bool {
	if _, ok := n.model.Device(id); ok {
		return false
	}
	n.mu.Lock()
	_, known := n.firstKnown[id]
	n.mu.Unlock()
	return known && n.group.Revoked(id)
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

// handleStatements evaluates statements received from a device until none
// can be accepted any more, then applies and relays the accepted ones.
func (n *Node) handleStatements(from identity.DeviceID, sts []*pb.SignedStatement) {
	if len(sts) > pairing.MaxStatements {
		sts = sts[:pairing.MaxStatements]
	}
	n.groupMu.Lock()
	defer n.groupMu.Unlock()
	pending := make([]*pairing.Statement, 0, len(sts))
	for _, ss := range sts {
		st, err := pairing.Decode(ss)
		if err != nil {
			n.publish(model.Event{Type: "statement-rejected", Device: from.String(), Message: err.Error()})
			continue
		}
		pending = append(pending, st)
	}
	// Revocations first: an announcement is judged against the revocations
	// that come with it.
	slices.SortStableFunc(pending, func(a, b *pairing.Statement) int {
		switch {
		case a.IsAnnounce() == b.IsAnnounce():
			return 0
		case b.IsAnnounce():
			return -1
		}
		return 1
	})
	// The devices this batch announces count as issuers at once, with the
	// trust of their announcement, so that the batch reaches its fixed
	// point. They join the configuration only afterwards, if the batch
	// did not revoke them as well.
	introduced := map[identity.DeviceID]bool{}
	trust := func(id identity.DeviceID) (trusted, known bool) {
		if t, ok := introduced[id]; ok {
			return t, true
		}
		return n.trustOf(id)
	}
	var accepted []*pairing.Statement
	for progress := true; progress; {
		progress = false
		for i, st := range pending {
			if st == nil {
				continue
			}
			switch v := n.group.Evaluate(st, trust, n.now()); v {
			case pairing.Accepted:
				n.group.Record(st)
				if st.IsAnnounce() && st.Subject != n.id.ID && !n.model.IsKnown(st.Subject) {
					introduced[st.Subject] = st.Body.Trust == pb.TrustLevel_TRUSTED
				}
				accepted = append(accepted, st)
				progress = true
				pending[i] = nil
			case pairing.UnknownIssuer, pairing.Incomplete:
				// Retried in this pass if another statement introduces the
				// issuer or the revocation it overrides, else at the next
				// cluster configuration.
			case pairing.UntrustedIssuer:
				n.untrustedStatement(from, st)
				pending[i] = nil
			case pairing.Invalid, pairing.Postdated:
				n.publish(model.Event{Type: "statement-rejected", Device: from.String(),
					Message: fmt.Sprintf("statement by %s: %s", st.Issuer.Short(), v)})
				pending[i] = nil
			case pairing.Stale:
				// An announcement is retried in this pass: a later revocation
				// of an issuer, in the same batch, may be the one it names.
				if !st.IsAnnounce() {
					pending[i] = nil
				}
			default:
				pending[i] = nil
			}
		}
	}
	if len(accepted) == 0 {
		return
	}
	for _, st := range accepted {
		n.applyStatement(st)
	}
	made := n.settleGroup(false)
	n.saveGroup()
	for _, st := range made {
		n.relay(st, identity.DeviceID{})
	}
	for _, st := range accepted {
		n.relay(st, from)
		if st.IsAnnounce() && st.Subject == n.id.ID {
			// This device just learned it is an untrusted node: folders
			// offered before become vaults.
			for _, o := range n.model.Offered() {
				if id, err := identity.ParseDeviceID(o.Device); err == nil {
					n.folderOffered(id, o.ID)
				}
			}
		}
	}
}

// relay sends a statement to every connected peer except its source.
func (n *Node) relay(st *pairing.Statement, except identity.DeviceID) {
	var msg *pb.Message
	if st.IsAnnounce() {
		msg = &pb.Message{Body: &pb.Message_DeviceAnnounce{DeviceAnnounce: &pb.DeviceAnnounce{Statement: st.Signed}}}
	} else {
		msg = &pb.Message{Body: &pb.Message_DeviceRevoke{DeviceRevoke: &pb.DeviceRevoke{Statement: st.Signed}}}
	}
	n.model.Broadcast(msg, except)
}

func (n *Node) deviceName(id identity.DeviceID) string {
	if id == n.id.ID {
		return n.model.Name()
	}
	if d, ok := n.model.Device(id); ok && d.Name != "" {
		return d.Name
	}
	return id.Short()
}

// applyStatement makes an accepted statement effective locally.
func (n *Node) applyStatement(st *pairing.Statement) {
	issuer := st.Issuer
	if st.IsAnnounce() {
		// Only the announcement the registry retained takes effect, and
		// never for a device the same batch revoked.
		if cur := n.group.Announcement(st.Subject); cur == nil || cur.Hash != st.Hash ||
			st.Subject == n.id.ID || n.group.Revoked(st.Subject) {
			return
		}
		if n.model.IsKnown(st.Subject) {
			// Trust of a known device never changes from the network. A
			// device known through a recovery sheet is now vouched for by
			// the group.
			n.promoteRestored(st.Subject, "announced by "+n.deviceName(issuer))
			return
		}
		b := st.Body
		p := config.Peer{
			ID: st.Subject.String(), Name: b.SubjectName, Addresses: slices.Clone(b.Addresses),
			Trust: trustFromPB(b.Trust).String(), Hub: b.Hub, IntroducedBy: issuer.String(),
		}
		if err := n.addPeerConfig(p); err != nil {
			n.log.Error("introduced device", "device", st.Subject.Short(), "err", err)
			return
		}
		n.startDialer(st.Subject)
		n.publish(model.Event{Type: "device-introduced", Device: st.Subject.String(), Name: b.SubjectName,
			Message: fmt.Sprintf("%s added by %s (%s)", b.SubjectName, n.deviceName(issuer), p.Trust),
			Data:    map[string]string{"by": issuer.String(), "trust": p.Trust}})
		return
	}
	if st.Subject == n.id.ID {
		n.addNotice(Problem{Level: StateWarning, Kind: "self-revoked", Device: issuer.String(),
			Message: "this device was revoked by " + n.deviceName(issuer), Action: "dismiss", Since: st.IssuedAt()})
		n.publish(model.Event{Type: "self-revoked", Device: issuer.String()})
		return
	}
	d, known := n.model.Device(st.Subject)
	if !known {
		return
	}
	n.forgetPeer(st.Subject, d)
	n.publish(model.Event{Type: "device-revoked", Device: st.Subject.String(), Name: d.Name,
		Message: fmt.Sprintf("%s revoked by %s", d.Name, n.deviceName(issuer)),
		Data:    map[string]string{"by": issuer.String()}})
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

// settleGroup signs what this device has to state again (docs/CRYPTO.md
// §4): its own revocation of the devices left revoked by a revoked issuer
// only, and its own announcement of each known device that has none a
// newcomer could use, so that devices paired later learn the whole group.
// With own, of each known device that another one announced as well: a
// device being paired here trusts this one only (docs/CRYPTO.md §5). An
// untrusted or revoked device signs nothing. Called with n.groupMu held;
// the caller saves the registry and relays what is returned.
func (n *Node) settleGroup(own bool) []*pairing.Statement {
	if n.selfUntrusted() || n.group.Revoked(n.id.ID) {
		return nil
	}
	made, err := n.group.TakeOver(n.id, identity.DeviceID{}, n.now())
	if err != nil {
		n.log.Error("take over revocations", "err", err)
	}
	for _, d := range n.model.Devices() {
		keys, ok := n.group.Keys(d.ID)
		if !ok || n.isRestored(d.ID) {
			continue
		}
		st, err := n.group.Refresh(n.id, pairing.AnnounceInfo{Keys: keys, Name: d.Name, Trust: trustToPB(d.Trust),
			Hub: d.Hub, Addresses: d.Addresses}, n.now(), own)
		if err != nil {
			n.log.Error("announce", "device", d.ID.Short(), "err", err)
			continue
		}
		if st != nil {
			n.group.Record(st)
			made = append(made, st)
		}
	}
	return made
}

// announceKnown settles the group description and relays what was signed.
// own: a device is being paired here (settleGroup).
func (n *Node) announceKnown(own bool) {
	n.groupMu.Lock()
	made := n.settleGroup(own)
	n.groupMu.Unlock()
	if len(made) == 0 {
		return
	}
	n.saveGroup()
	for _, st := range made {
		n.relay(st, identity.DeviceID{})
	}
}

// RevokePeer removes a device and signs its revocation, which every member
// applies (SPEC.md §5).
func (n *Node) RevokePeer(id identity.DeviceID) error {
	d, ok := n.model.Device(id)
	if !ok {
		return fmt.Errorf("%w: device %s", ErrNotFound, id.Short())
	}
	n.groupMu.Lock()
	var made []*pairing.Statement
	if !n.selfUntrusted() {
		// First what the device had revoked, then the device itself: a
		// peer never holds the second without the first.
		var err error
		if made, err = n.group.TakeOver(n.id, id, n.now()); err != nil {
			n.groupMu.Unlock()
			return err
		}
	}
	st, err := n.group.Revoke(n.id, id, n.now())
	if err != nil {
		n.groupMu.Unlock()
		return err
	}
	n.group.Record(st)
	made = append(made, st)
	n.groupMu.Unlock()
	n.saveGroup()
	n.forgetPeer(id, d)
	for _, s := range made {
		n.relay(s, identity.DeviceID{})
	}
	n.publish(model.Event{Type: "device-revoked", Device: id.String(), Name: d.Name,
		Message: d.Name + " revoked by this device", Data: map[string]string{"by": n.id.ID.String()}})
	// The devices it had announced get an announcement that still counts.
	n.announceKnown(false)
	return nil
}

// dropRevoked removes, at startup, the devices of the configuration that
// the registry holds revoked: the registry decides (docs/CRYPTO.md §4).
func (n *Node) dropRevoked() {
	for _, d := range n.model.Devices() {
		if !n.group.Revoked(d.ID) {
			continue
		}
		n.log.Warn("device removed: the group registry holds it revoked", "device", d.ID.Short(), "name", d.Name)
		n.forgetPeer(d.ID, d)
		n.publish(model.Event{Type: "device-revoked", Device: d.ID.String(), Name: d.Name,
			Message: d.Name + " removed: the group registry holds it revoked"})
	}
}

// forgetPeer removes a device from the configuration and every folder. A
// trusted device knew the folder keys: those folders need a new key.
func (n *Node) forgetPeer(id identity.DeviceID, d model.Device) {
	n.cfgMu.Lock()
	defer n.cfgMu.Unlock()
	var changed []config.Folder
	_, err := n.updateConfig(func(c *config.Config) error {
		if _, ok := c.Peer(id); !ok {
			return errNoChange
		}
		c.Peers = slices.DeleteFunc(c.Peers, func(p config.Peer) bool { return p.ID == id.String() })
		for i := range c.Folders {
			before := len(c.Folders[i].Devices)
			c.Folders[i].Devices = slices.DeleteFunc(c.Folders[i].Devices, func(s string) bool { return s == id.String() })
			if len(c.Folders[i].Devices) != before {
				changed = append(changed, c.Folders[i])
			}
		}
		return nil
	})
	if err != nil && !errors.Is(err, errNoChange) {
		n.log.Error("remove device", "device", id.Short(), "err", err)
		// Do not remove the model entry when the configuration was not
		// updated: the next Start must see the same peer in both places and
		// can retry the revocation with stopping cleared.
		return
	}
	n.stopDialer(id)
	n.model.RemoveDevice(id)
	n.mu.Lock()
	delete(n.discovered, id)
	n.mu.Unlock()
	for _, fc := range changed {
		if d.Trust == model.Trusted && fc.Type != engine.Vault.String() {
			n.needKeyRotation(fc.ID, id, d.Name)
		}
		n.restartFolder(fc)
	}
}

var errNoChange = errors.New("no change")
