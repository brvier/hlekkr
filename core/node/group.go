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

func (n *Node) loadGroup() {
	b, err := os.ReadFile(n.groupPath())
	if err != nil {
		return
	}
	if err := n.group.Unmarshal(b); err != nil {
		n.log.Warn("group registry partly unreadable", "err", err)
	}
}

func (n *Node) saveGroup() {
	b, err := n.group.Marshal()
	if err != nil {
		n.log.Error("group registry", "err", err)
		return
	}
	tmp := n.groupPath() + ".tmp"
	if err := os.MkdirAll(n.paths.StateDir, 0o700); err != nil {
		return
	}
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		n.log.Error("group registry", "err", err)
		return
	}
	os.Rename(tmp, n.groupPath())
}

// trustOf is the local view of a device, for statement evaluation.
func (n *Node) trustOf(id identity.DeviceID) (trusted, known bool) {
	d, ok := n.model.Device(id)
	if !ok {
		return false, false
	}
	return d.Trust == model.Trusted, true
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
// can be accepted any more, applies and relays the accepted ones.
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
	var accepted []*pairing.Statement
	for progress := true; progress; {
		progress = false
		for i, st := range pending {
			if st == nil {
				continue
			}
			switch v := n.group.Evaluate(st, n.trustOf); v {
			case pairing.Accepted:
				n.group.Record(st)
				n.applyStatement(st)
				accepted = append(accepted, st)
				progress = true
				pending[i] = nil
			case pairing.UnknownIssuer:
				// Retried in this pass if another statement introduces the
				// issuer, else at the next cluster configuration.
			case pairing.UntrustedIssuer:
				n.untrustedStatement(from, st)
				pending[i] = nil
			case pairing.Invalid:
				n.publish(model.Event{Type: "statement-rejected", Device: from.String(),
					Message: fmt.Sprintf("statement by %s: %s", st.Issuer.Short(), v)})
				pending[i] = nil
			default:
				pending[i] = nil
			}
		}
	}
	if len(accepted) == 0 {
		return
	}
	n.saveGroup()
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
		if st.Subject == n.id.ID || n.model.IsKnown(st.Subject) {
			return // trust of a known device never changes from the network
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
	msg := fmt.Sprintf("%s of %s issued by the untrusted device %s was ignored", kind, st.Subject.Short(), n.deviceName(st.Issuer))
	n.addNotice(Problem{Level: StateWarning, Kind: "untrusted-statement", Device: st.Issuer.String(),
		Message: msg, Action: "dismiss", Since: n.now()})
	n.publish(model.Event{Type: "untrusted-statement", Device: st.Issuer.String(), Message: msg,
		Data: map[string]string{"relayedBy": from.String(), "subject": st.Subject.String()}})
}

// announceKnown signs an announcement for every known device whose keys are
// known and that nobody announced yet, so that devices paired later learn
// the whole group. An untrusted device never announces.
func (n *Node) announceKnown() {
	if n.selfUntrusted() {
		return
	}
	n.groupMu.Lock()
	var made []*pairing.Statement
	for _, d := range n.model.Devices() {
		if n.group.Announcement(d.ID) != nil || n.group.Revoked(d.ID) {
			continue
		}
		keys, ok := n.group.Keys(d.ID)
		if !ok {
			continue
		}
		st, err := pairing.Announce(n.id, pairing.AnnounceInfo{Keys: keys, Name: d.Name, Trust: trustToPB(d.Trust),
			Hub: d.Hub, Addresses: d.Addresses}, n.now())
		if err != nil {
			n.log.Error("announce", "device", d.ID.Short(), "err", err)
			continue
		}
		n.group.Record(st)
		made = append(made, st)
	}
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
	st, err := pairing.Revoke(n.id, id, n.now())
	if err != nil {
		return err
	}
	n.groupMu.Lock()
	n.group.Record(st)
	n.groupMu.Unlock()
	n.saveGroup()
	n.forgetPeer(id, d)
	n.relay(st, identity.DeviceID{})
	n.publish(model.Event{Type: "device-revoked", Device: id.String(), Name: d.Name,
		Message: d.Name + " revoked by this device", Data: map[string]string{"by": n.id.ID.String()}})
	return nil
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
