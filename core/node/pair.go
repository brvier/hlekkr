package node

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"slices"
	"time"

	"google.golang.org/protobuf/proto"

	"hlekkr/core/config"
	"hlekkr/core/discovery"
	"hlekkr/core/engine"
	"hlekkr/core/identity"
	"hlekkr/core/model"
	"hlekkr/core/pairing"
	"hlekkr/core/protocol"
	"hlekkr/core/protocol/pb"
	"hlekkr/core/transport"
)

// Pairing (SPEC.md §5, docs/CRYPTO.md §5).

// A pairing session (docs/CRYPTO.md §5): pairTimeout bounds the exchange
// after the handshake, maxPairRequest the only message an unknown device may
// send and pairRequestTimeout the wait for it, maxPairSessions how many such
// sessions wait at a time. Only the request of a member that adopts this
// device describes a group, which maxPairStatements bounds, well under what
// the other side reads: without a "join" token, maxPlainRequest is enough.
// pairAnswerWait bounds the wait for a creator that knows this device: an
// older version does not answer. pairTries is how many times the user of a
// payload asks, when connections end without an answer. maxDeviceName bounds a
// name, as in a signed announcement.
const (
	pairTimeout        = 20 * time.Second
	pairRequestTimeout = 5 * time.Second
	pairAnswerWait     = 5 * time.Second
	pairTries          = 4
	maxPairRequest     = 2 << 20
	maxPlainRequest    = 64 << 10
	maxPairSessions    = 20
	maxPairStatements  = 512 << 10
	maxDeviceName      = 256
)

// PairingOffer is a token ready to be shown.
type PairingOffer struct {
	Kind    pairing.Kind `json:"kind"`
	Payload string       `json:"payload"`
	Expires time.Time    `json:"expires"`
	Trust   string       `json:"trust,omitempty"`
	Folders []string     `json:"folders,omitempty"`
	QR      pairing.QR   `json:"qr"`
	SVG     string       `json:"svg"`
}

// PairResult describes a completed pairing.
type PairResult struct {
	Device  string `json:"device"`
	Name    string `json:"name"`
	Trust   string `json:"trust"`
	Already bool   `json:"already,omitempty"`
	// SelfTrust is the trust this device was granted ("pair" direction).
	SelfTrust string `json:"selfTrust,omitempty"`
}

// ErrPairingRefused means the other device did not accept the token.
var ErrPairingRefused = errors.New("pairing refused: the token is wrong, expired or already used")

// maxDeviceAddresses bounds the addresses given to another device: what a payload
// and a signed announcement hold.
const maxDeviceAddresses = 16

// AdvertisedAddresses are the addresses other devices can dial, the most
// useful first and maxDeviceAddresses at most: a machine with containers has many
// more, which nobody else reaches.
func (n *Node) AdvertisedAddresses() []string {
	var addrs []string
	if ips := n.hostAddresses(); ips != nil {
		addrs = discovery.ListenAddresses(n.ListenAddrs(), ips)
	} else {
		addrs = discovery.LocalAddresses(n.ListenAddrs())
	}
	slices.SortStableFunc(addrs, func(a, b string) int { return cmp.Compare(addressRank(a), addressRank(b)) })
	// The configured address is the only one that works from outside: it
	// always has its place.
	if pub := n.Config().Device.PublicAddress; pub != "" && !slices.Contains(addrs, pub) {
		addrs = append(addrs[:min(len(addrs), maxDeviceAddresses-1)], pub)
	}
	return addrs[:min(len(addrs), maxDeviceAddresses)]
}

var (
	// bridgeNet is where containers get their networks first.
	bridgeNet = netip.MustParsePrefix("172.16.0.0/12")
	// carrierNet is shared by carriers and by VPNs between devices.
	carrierNet = netip.MustParsePrefix("100.64.0.0/10")
)

// addressRank orders this device's addresses by the chance that another one
// reaches them, best first.
func addressRank(addr string) int {
	host, _, _ := net.SplitHostPort(addr)
	ip, err := netip.ParseAddr(host)
	if err != nil {
		return 0
	}
	ip = ip.Unmap()
	switch {
	case ip.IsLoopback() || ip.IsLinkLocalUnicast():
		return 5
	case bridgeNet.Contains(ip):
		return 4
	case carrierNet.Contains(ip) || (ip.Is6() && ip.IsPrivate()):
		return 3
	case ip.Is6():
		return 2
	}
	return 1
}

// hubAddresses lists public addresses of known hubs (and of this device if
// it is one).
func (n *Node) hubAddresses() []string {
	var out []string
	cfg := n.Config()
	if cfg.Device.Hub && cfg.Device.PublicAddress != "" {
		out = append(out, cfg.Device.PublicAddress)
	}
	for _, d := range n.model.Devices() {
		if d.Hub {
			out = append(out, d.Addresses...)
		}
	}
	return out
}

// member reports whether a device takes part in the group as this one sees
// it: configured, and not about to be removed because of what the registry
// holds, which decides (docs/CRYPTO.md §4). Not to be called with n.mu held.
func (n *Node) member(id identity.DeviceID) bool {
	return n.model.IsKnown(id) && !n.leaving(id)
}

// isNode reports whether this device is an untrusted node: the group
// announced it as one, or it keeps vaults. Not to be called with n.mu held:
// hasVaults takes a snapshot of the configuration.
func (n *Node) isNode() bool { return n.selfUntrusted() || n.hasVaults() }

// CreatePairing makes a token. KindPair: this device is a member and grants
// the given trust and folders to the device that redeems it. KindJoin: this
// device is new and waits to be adopted by a member.
func (n *Node) CreatePairing(kind pairing.Kind, g pairing.Grant) (PairingOffer, error) {
	if kind != pairing.KindPair && kind != pairing.KindJoin {
		return PairingOffer{}, fmt.Errorf("unknown pairing kind %q", kind)
	}
	if kind == pairing.KindPair {
		if n.isNode() {
			// The device that used the code would hold this one as trusted.
			return PairingOffer{}, fmt.Errorf("this device is an untrusted node: it cannot bring another one into the group. "+
				"To pair it with a device, make a %q code here and adopt it there, as an untrusted device", pairing.KindJoin)
		}
		trust, err := model.ParseTrust(g.Trust)
		if err != nil {
			return PairingOffer{}, err
		}
		g.Trust = trust.String()
		if err := n.checkGrant(trust, g.Folders); err != nil {
			return PairingOffer{}, err
		}
	} else {
		g = pairing.Grant{}
	}
	p := pairing.Payload{Kind: kind, ID: n.id.ID, Token: make([]byte, pairing.TokenSize), Addresses: validAddresses(n.AdvertisedAddresses())}
	if len(p.Addresses) == 0 {
		return PairingOffer{}, errors.New("this device does not listen on the network: the other device cannot reach it (set device.listen)")
	}
	if kind == pairing.KindPair {
		p.Hubs = validAddresses(n.hubAddresses())
	}
	// Checked with a placeholder of the same encoded size before a token is
	// made, so that a payload that cannot be shown has no side effect.
	p = p.Fit()
	if _, err := p.Marshal(); err != nil {
		return PairingOffer{}, err
	}
	token, expires, err := n.tokens.Create(kind, g)
	if err != nil {
		return PairingOffer{}, err
	}
	p.Token = token
	s, err := p.Marshal()
	if err != nil {
		return PairingOffer{}, err
	}
	q, err := pairing.EncodeQR(s)
	if err != nil {
		return PairingOffer{}, err
	}
	n.publish(model.Event{Type: "pairing-created", Message: string(kind), Data: map[string]string{"trust": g.Trust}})
	return PairingOffer{Kind: kind, Payload: s, Expires: expires, Trust: g.Trust, Folders: g.Folders, QR: q, SVG: q.SVG()}, nil
}

// CancelPairing invalidates every pending token.
func (n *Node) CancelPairing() { n.tokens.Cancel() }

// ---------------------------------------------------------------- creator

// servePairing handles a connection from a device that is no member while a
// token is valid: one PairRequest, then the connection is closed.
func (n *Node) servePairing(c *transport.Conn) {
	defer c.Close()
	// Anyone may open such a session while a token is valid: few wait for
	// their request at a time, not for long, and with no more memory for
	// each than a group description needs. A device that holds the token
	// sends its request at once; when the sessions are all taken, the one
	// that has waited longest gives way, so that strangers who say nothing
	// push each other out, not the expected device.
	n.mu.Lock()
	if len(n.pairWaiting) >= maxPairSessions {
		n.pairWaiting[0].Close()
		n.pairWaiting = n.pairWaiting[1:]
	}
	n.pairWaiting = append(n.pairWaiting, c)
	n.mu.Unlock()
	c.SetReadDeadline(time.Now().Add(pairRequestTimeout))
	c.SetWriteDeadline(time.Now().Add(pairTimeout))
	size := maxPlainRequest
	if n.tokens.Awaits(pairing.KindJoin, c.Peer.ID) {
		size = maxPairRequest
	}
	req, err := c.ReadPairRequest(size)
	n.mu.Lock()
	n.pairWaiting = slices.DeleteFunc(n.pairWaiting, func(w *transport.Conn) bool { return w == c })
	n.mu.Unlock()
	if err != nil {
		if n.letHear(c.Peer.ID) { // it came for an ordinary session
			n.tellRemoved(c)
		}
		return
	}
	resp, then := n.answerPairing(c.Peer, req)
	if resp == nil {
		n.publish(model.Event{Type: "pairing-refused", Device: c.Peer.ID.String(), Name: c.Peer.Name,
			Message: "wrong, expired or used pairing token from " + c.Peer.Name})
		// Told, or the device would take the end of the connection for an
		// accident, and ask again.
		resp, then = &pb.PairResponse{}, func() {}
	}
	c.WriteMessage(&pb.Message{Body: &pb.Message_PairResponse{PairResponse: resp}})
	c.Close()
	then()
}

// pairingAsked answers a PairRequest that a member sends in its session
// (docs/CRYPTO.md §5). It runs on the session's reader, which must not send:
// the answer has its own goroutine, one at a time per session.
func (n *Node) pairingAsked(s *protocol.Session, req *pb.PairRequest) {
	id := s.DeviceID()
	n.mu.Lock()
	e := n.sessions[id]
	free := e != nil && e.s == s && !e.answering
	if free {
		e.answering = true
	}
	n.mu.Unlock()
	if !free || !n.addWork(1) {
		return
	}
	go func() {
		defer n.wg.Done()
		defer func() {
			n.mu.Lock()
			e.answering = false
			n.mu.Unlock()
		}()
		keys, _ := n.group.Keys(id)
		name := n.deviceName(id)
		resp, then := n.answerPairing(transport.Peer{ID: id, EdPublic: keys.Ed25519, MLPublic: keys.MLDSA, Name: name}, req)
		if resp == nil {
			if n.firstRejection(id) {
				n.publish(model.Event{Type: "pairing-refused", Device: id.String(), Name: name,
					Message: "wrong, expired or used pairing token from " + name})
			}
			// The session goes on, and the member is waiting.
			resp, then = &pb.PairResponse{}, func() {}
		}
		s.Send(&pb.Message{Body: &pb.Message_PairResponse{PairResponse: resp}})
		then()
	}()
}

// answerPairing is the creator's part of an exchange (docs/CRYPTO.md §5). It
// uses the token up, registers the other device and returns the answer, nil
// if the token is not valid, and what is left to do once the answer is sent:
// sharing folders reopens them, which the other device need not wait for.
func (n *Node) answerPairing(p transport.Peer, req *pb.PairRequest) (resp *pb.PairResponse, then func()) {
	// A request made again finds the first one done.
	n.answerMu.Lock()
	defer n.answerMu.Unlock()
	known := n.member(p.ID)
	d, _ := n.model.Device(p.ID)
	kind, grant, ok := n.tokens.Redeem(req.Token, p.ID)
	if !ok {
		// A member that did not get the answer asks again.
		if kind, ok = n.tokens.Used(req.Token, p.ID); !ok || !known {
			return nil, nil
		}
		return n.pairResponse(kind, d.Trust), func() {}
	}
	n.learnKeys(p)
	if kind == pairing.KindPair {
		n.hearRemoval(p.ID, req.Statements)
		known = n.member(p.ID)
		d, _ = n.model.Device(p.ID)
	}
	peer := config.Peer{ID: p.ID.String(), Name: cut(firstNonEmpty(req.DeviceName, p.Name), maxDeviceName),
		Addresses: validAddresses(req.Addresses), Hub: req.Hub}
	if known {
		peer.Name = n.deviceName(p.ID)
	}
	// Whatever keeps this device out, the token still serves the one it is
	// meant for.
	refuse := func(held pb.TrustLevel) (*pb.PairResponse, func()) {
		n.tokens.Release(req.Token)
		return &pb.PairResponse{Trust: held}, func() {}
	}
	failed := func(err error) (*pb.PairResponse, func()) {
		n.log.Error("pairing", "device", p.ID.Short(), "err", err)
		n.publish(model.Event{Type: "pairing-refused", Device: p.ID.String(), Name: peer.Name,
			Message: fmt.Sprintf("%s was not paired: %v", peer.Name, err)})
		return refuse(pb.TrustLevel_TRUST_UNSPECIFIED)
	}

	if kind == pairing.KindJoin {
		// This device is new: the redeemer is the member adopting it.
		if known && d.Trust == model.Untrusted {
			n.trustNotice(p.ID, peer.Name+" used the code shown here to adopt this device, which an untrusted device cannot do")
			return refuse(trustToPB(d.Trust))
		}
		self := trustFromPB(req.Trust)
		if err := n.joinMember(p, peer, self, req.Statements); err != nil {
			return failed(err)
		}
		if n.selfUntrusted() {
			self = model.Untrusted // the group had said so since that member heard of it
		}
		return n.pairResponse(kind, model.Trusted), func() {
			n.publish(model.Event{Type: "device-paired", Device: p.ID.String(), Name: peer.Name,
				Message: fmt.Sprintf("adopted by %s (this device: %s)", peer.Name, self),
				Data:    map[string]string{"trust": model.Trusted.String(), "selfTrust": self.String(), "role": "new"}})
			n.dialSoon(p.ID)
		}
	}

	// This device is the member: register the new device, announce it and
	// describe the group. A pairing does not change the trust of a device
	// that is already in the group.
	if n.group.Revoked(n.id.ID) && !n.heardOf(p.ID) {
		resp, then := failed(errors.New("this device was removed from its group, and cannot bring another one into it"))
		resp.Statements = n.group.Statements() // for the newcomer to say why
		return resp, then
	}
	trust, err := model.ParseTrust(grant.Trust)
	if err != nil {
		return failed(err)
	}
	if known && d.Trust != trust {
		n.trustNotice(p.ID, fmt.Sprintf("%s used a code that grants the trust level %s", peer.Name, trust))
		if trust == model.Untrusted {
			// It would get in clear what was meant to reach a node sealed.
			return refuse(trustToPB(d.Trust))
		}
		trust = d.Trust
	}
	made, err := n.addPairedDevice(p, peer, trust)
	if err != nil {
		return failed(err)
	}
	return n.pairResponse(kind, trust), func() {
		n.publish(model.Event{Type: "device-paired", Device: p.ID.String(), Name: peer.Name,
			Message: fmt.Sprintf("%s paired (%s)", peer.Name, trust), Data: map[string]string{"trust": trust.String(), "role": "member"}})
		for _, st := range made {
			n.relay(st, p.ID)
		}
		if err := n.shareAll(grant.Folders, p.ID); err != nil {
			n.log.Error("share folders with a paired device", "device", p.ID.Short(), "err", err)
		}
		n.dialSoon(p.ID)
	}
}

// pairResponse accepts a pairing. "pair" direction: with the trust the other
// device has here and the description of the group.
func (n *Node) pairResponse(kind pairing.Kind, trust model.Trust) *pb.PairResponse {
	resp := &pb.PairResponse{Accepted: true, DeviceName: n.model.Name(), Addresses: n.AdvertisedAddresses(), Hub: n.Config().Device.Hub}
	if kind == pairing.KindPair {
		resp.Trust, resp.Statements = trustToPB(trust), n.group.Statements()
	} else {
		resp.Statements = n.removal()
	}
	return resp
}

// addPairedDevice registers a device paired by this member and announces it
// to the group. It returns the statements to relay to the other members.
func (n *Node) addPairedDevice(p transport.Peer, peer config.Peer, trust model.Trust) ([]*pairing.Statement, error) {
	n.groupMu.Lock()
	defer n.groupMu.Unlock()
	if d, _ := n.model.Device(p.ID); n.member(p.ID) && d.Trust != trust {
		return nil, otherTrust(n.deviceName(p.ID), d.Trust) // heard of just now
	}
	// An explicit pairing: the announcement overrides the revocations of
	// the device recorded here (docs/CRYPTO.md §4). Signed first: a device
	// that cannot be announced is not added.
	st, err := n.group.Announce(n.id, pairing.AnnounceInfo{Keys: pairing.Keys{Ed25519: p.EdPublic, MLDSA: p.MLPublic},
		Name: peer.Name, Trust: trustToPB(trust), Hub: peer.Hub, Addresses: peer.Addresses}, n.now())
	if err != nil {
		return nil, err
	}
	peer.Trust = trust.String()
	if err := n.addPeerConfig(peer); err != nil {
		return nil, err
	}
	n.decidedHere(p.ID)
	n.group.Record(st)
	// Every other known device gets an announcement by this one, so that
	// the new device, which trusts this one only, learns the whole group.
	made := append([]*pairing.Statement{st}, n.settleGroup(true)...)
	n.saveGroup()
	return made, nil
}

// joinMember registers the member this device is paired with, as a trusted
// device, and learns the group from its description. self is the trust that
// member grants to this device.
func (n *Node) joinMember(p transport.Peer, peer config.Peer, self model.Trust, sts []*pb.SignedStatement) error {
	there := n.heardFrom(p, sts)
	if there.Revoked(p.ID) && !n.heardOf(p.ID) {
		return removedMember(peer.Name) // and nothing is kept of a group that this device never was in
	}
	n.changeGroup(p.ID, peer.Name, there)
	n.hearRemoval(p.ID, sts)
	peer.Trust = model.Trusted.String()
	if err := n.addPeerConfig(peer); err != nil {
		return err
	}
	n.decidedHere(p.ID)
	// A device known through a recovery sheet becomes an ordinary one.
	n.promoteRestored(p.ID, "paired on this node")
	if n.group.Revoked(p.ID) {
		// Before its statements: those of a revoked device do not count.
		if err := n.readmit(p, peer, self); err != nil {
			return err
		}
	}
	n.handleStatements(p.ID, sts)
	if !n.member(p.ID) {
		return removedMember(peer.Name)
	}
	return nil
}

// removedMember is the failure of a pairing with a member that its group
// removed: the newcomer would join a group that does not count it. The other
// way round, it becomes a trusted device: not what a server is meant to be.
func removedMember(name string) error {
	return fmt.Errorf("its group removed %[1]s, which cannot bring this device into it: use the code of another member. "+
		"Only if this device is to be a trusted one, it may adopt %[1]s instead: make a %[2]q code there, and use it here", name, pairing.KindJoin)
}

// heardFrom is the group that a member describes, judged on its word alone.
func (n *Node) heardFrom(p transport.Peer, sts []*pb.SignedStatement) *pairing.Group {
	return n.group.HeardFrom(pairing.Keys{Ed25519: p.EdPublic, MLDSA: p.MLPublic}, decoded(sts), n.now())
}

// heardOf tells whether the group of this device ever had the given one.
func (n *Node) heardOf(id identity.DeviceID) bool {
	return n.model.IsKnown(id) || n.group.Announcement(id) != nil || len(n.group.Revocations(id)) > 0
}

// removal returns what is said of a removal of this device, for the other end of
// a pairing (hearRemoval).
func (n *Node) removal() (sts []*pb.SignedStatement) {
	size := 0
	for _, st := range n.group.Removal(n.id.ID) {
		if size += proto.Size(st.Signed); size > maxPlainRequest/2 {
			break
		}
		sts = append(sts, st.Signed)
	}
	return sts
}

// hearRemoval applies what the other end of a pairing tells of its own removal.
// This device may not have heard of it. The announcement that it is about to
// sign would not name the revocations, and the pairing would be undone as soon
// as the two describe the group to each other.
func (n *Node) hearRemoval(id identity.DeviceID, told []*pb.SignedStatement) {
	sts := n.group.Unheard(id, decoded(told))
	if len(sts) == 0 {
		return
	}
	for _, gone := range n.record(id, sts) {
		n.cut(gone)
	}
	n.followGroup()
}

// readmit brings back, on an explicit pairing, a member this device holds
// revoked: without it the registry would take that member out at the next
// start. An untrusted node signs nothing: it forgets the revocations
// (docs/CRYPTO.md §5).
func (n *Node) readmit(p transport.Peer, peer config.Peer, self model.Trust) error {
	// Signed with the lock held: what another device tells meanwhile would be
	// recorded without being named by this announcement.
	n.groupMu.Lock()
	defer n.groupMu.Unlock()
	if self == model.Untrusted {
		n.group.Forget(p.ID)
		n.saveGroup()
		return nil
	}
	st, err := n.group.Announce(n.id, pairing.AnnounceInfo{Keys: pairing.Keys{Ed25519: p.EdPublic, MLDSA: p.MLPublic},
		Name: peer.Name, Trust: pb.TrustLevel_TRUSTED, Hub: peer.Hub, Addresses: peer.Addresses}, n.now())
	if err != nil {
		return err
	}
	n.group.Record(st)
	n.saveGroup()
	n.relay(st, p.ID)
	return nil
}

// shareAll shares the folders granted to a paired device with it.
func (n *Node) shareAll(folders []string, id identity.DeviceID) error {
	var errs []error
	for _, f := range folders {
		if err := n.ShareFolder(f, id); err != nil {
			errs = append(errs, fmt.Errorf("folder %s is not shared with %s: %w", f, n.deviceName(id), err))
		}
	}
	return errors.Join(errs...)
}

// trustNotice warns that a pairing or an announcement gives a known device
// another trust level than the one it has here, which stands
// (docs/CRYPTO.md §4 and §5).
func (n *Node) trustNotice(id identity.DeviceID, what string) {
	d, ok := n.model.Device(id)
	if !ok {
		return
	}
	n.addNotice(Problem{Level: StateWarning, Kind: "trust-mismatch", Device: id.String(), Action: "dismiss", Since: n.now(),
		Message: fmt.Sprintf("%s; it stays %s here: to change that, remove it, then pair it again", what, d.Trust)})
}

// ---------------------------------------------------------------- redeemer

// UsePairing redeems a payload made by another device: "pair" (this device
// joins the member's group) or "join" (this member adopts the new device,
// with the given trust and folders).
func (n *Node) UsePairing(ctx context.Context, payload string, g pairing.Grant) (PairResult, error) {
	p, err := pairing.Parse(payload)
	if err != nil {
		return PairResult{}, err
	}
	if p.ID == n.id.ID {
		return PairResult{}, errors.New("this payload was created by this device")
	}
	trust, err := n.checkUse(p, g)
	if err != nil {
		return PairResult{}, err
	}
	// One payload at a time: the calls of its creator are expected in a
	// single place (redeem).
	if !n.pairMu.TryLock() {
		return PairResult{}, errors.New("another pairing is in progress on this device")
	}
	defer n.pairMu.Unlock()
	known := n.member(p.ID)
	m := &meeting{n: n, ctx: ctx, p: p}
	defer m.end()
	var link *creatorLink
	var req *pb.PairRequest
	var resp *pb.PairResponse
	var mutual bool
	for try := 1; ; try++ {
		if link, err = m.link(); err != nil {
			return PairResult{}, n.explainRefusal(p, err, known)
		}
		if req == nil {
			if req, err = n.pairRequest(p, link.peer, trust); err != nil {
				return PairResult{}, err
			}
		}
		// Whether the creator got the request before or not, it is the same.
		if resp, mutual, err = link.ask(req); !errors.Is(err, errLinkLost) || try == pairTries {
			break
		}
	}
	switch {
	case errors.Is(err, errLinkLost) && mutual:
		err = fmt.Errorf("the connection with %s was lost before it answered: try again", link.peer.Name)
	case errors.Is(err, errLinkLost):
		err = ErrPairingRefused // how a version up to 0.14.4 refuses
	case errors.Is(err, errNoAnswer):
		err = fmt.Errorf("%s: %w", link.peer.Name, err)
	case err == nil && !resp.Accepted && n.heardFrom(link.peer, resp.Statements).Revoked(p.ID):
		err = removedMember(link.peer.Name)
	case err == nil && !resp.Accepted:
		err = refusedTrust(link.peer.Name, resp.Trust)
	}
	if err != nil {
		return PairResult{}, n.explainRefusal(p, err, known && !mutual)
	}
	if p.Kind == pairing.KindJoin {
		n.hearRemoval(p.ID, resp.Statements)
		// It may also have come back with them, with another trust level.
		known = known && n.member(p.ID)
		if trust, err = n.checkUse(p, g); err != nil {
			return PairResult{}, err
		}
	}
	peer := config.Peer{ID: p.ID.String(), Name: cut(firstNonEmpty(resp.DeviceName, link.peer.Name), maxDeviceName),
		Addresses: validAddresses(mergeAddresses(p.Addresses, resp.Addresses)), Hub: resp.Hub}
	// Each side knew the other: the code may have shared folders, but the
	// devices were paired before it.
	res := PairResult{Device: p.ID.String(), Trust: trust.String(), Already: known && mutual}
	done := model.Event{Type: "device-paired", Device: p.ID.String(), Name: peer.Name, Data: map[string]string{"trust": trust.String()}}
	if p.Kind == pairing.KindPair {
		if announcesNode(p.ID, resp.Statements) {
			return PairResult{}, errNodeCode(peer.Name)
		}
		self := trustFromPB(resp.Trust)
		if resp.Trust == pb.TrustLevel_TRUST_UNSPECIFIED && n.selfUntrusted() {
			self = model.Untrusted // an older version did not say
		}
		if err := n.joinMember(link.peer, peer, self, resp.Statements); err != nil {
			return PairResult{}, err
		}
		res.SelfTrust = self.String()
		done.Message = fmt.Sprintf("joined the group of %s (this device: %s)", peer.Name, self)
		done.Data["selfTrust"], done.Data["role"] = self.String(), "new"
	} else {
		made, err := n.addPairedDevice(link.peer, peer, trust)
		if err != nil {
			return PairResult{}, err
		}
		for _, st := range made {
			n.relay(st, p.ID)
		}
		done.Message = fmt.Sprintf("%s adopted (%s)", peer.Name, trust)
		done.Data["role"] = "member"
	}
	res.Name = n.deviceName(p.ID)
	if !res.Already {
		n.publish(done)
	}
	if p.Kind == pairing.KindJoin {
		if err := n.shareAll(g.Folders, p.ID); err != nil {
			return PairResult{}, fmt.Errorf("%s is paired, but %w", res.Name, err)
		}
	}
	return res, nil
}

// pairRequest is what this device asks of the creator of a payload.
func (n *Node) pairRequest(p pairing.Payload, creator transport.Peer, trust model.Trust) (*pb.PairRequest, error) {
	req := &pb.PairRequest{Token: p.Token, DeviceName: n.model.Name(), Addresses: n.AdvertisedAddresses(), Hub: n.Config().Device.Hub}
	if p.Kind != pairing.KindJoin {
		req.Statements = n.removal()
		return req, nil
	}
	announce, err := n.group.Announce(n.id, pairing.AnnounceInfo{Keys: pairing.Keys{Ed25519: creator.EdPublic, MLDSA: creator.MLPublic},
		Name: creator.Name, Trust: trustToPB(trust), Addresses: p.Addresses}, n.now())
	if err != nil {
		return nil, err
	}
	n.announceKnown(true)
	req.Trust = trustToPB(trust)
	// Cut to fit a request: the rest follows in the first cluster
	// configuration.
	req.Statements = append(n.group.StatementsMax(pairing.MaxStatements-1, maxPairStatements), announce.Signed)
	return req, nil
}

// checkUse checks what the user of a payload asks for, before anything is
// sent, and returns the trust level the creator has or will have here.
func (n *Node) checkUse(p pairing.Payload, g pairing.Grant) (model.Trust, error) {
	d, _ := n.model.Device(p.ID)
	known := n.member(p.ID)
	if p.Kind == pairing.KindPair {
		if (g.Trust != "" && g.Trust != model.Trusted.String()) || len(g.Folders) > 0 {
			return 0, fmt.Errorf("the device that shows a %q code chooses what it grants: no trust level and no folder can be given with it. "+
				"To bring the other device in, untrusted for instance, make a %q code on it and adopt it here", pairing.KindPair, pairing.KindJoin)
		}
		if known && d.Trust == model.Untrusted {
			return 0, errNodeCode(n.deviceName(p.ID))
		}
		return model.Trusted, nil
	}
	if n.isNode() {
		return 0, errors.New("this device is an untrusted node: it cannot bring another one into the group. Adopt it on a trusted device of the group")
	}
	trust, err := model.ParseTrust(g.Trust)
	if err != nil {
		return 0, err
	}
	if st := n.group.Announcement(p.ID); !known && st != nil && !n.group.Revoked(p.ID) {
		// Missing from this configuration only.
		held := trustFromPB(st.Body.Trust)
		if g.Trust != "" && trust != held {
			return 0, missingTrust(n.deviceName(p.ID), held.String())
		}
		trust = held
	} else if known && g.Trust == "" {
		trust = d.Trust
	}
	switch out := n.group.Revoked(n.id.ID); {
	case out && trust == model.Untrusted:
		// A node that this device had obeys its group, whoever is left in it.
		// Never the other way round: the node would become a trusted device.
		return 0, fmt.Errorf("this device was removed from its group, and cannot bring an untrusted node into it, not even one that it had: "+
			"make a %q code here, use it on a trusted device to be adopted by it, then adopt the node", pairing.KindJoin)
	case out && !n.heardOf(p.ID):
		return 0, fmt.Errorf("this device was removed from its group, and cannot bring another one into it: to pair the two, "+
			"make a %q code here and use it on the other one", pairing.KindJoin)
	}
	if known && d.Trust != trust {
		return 0, otherTrust(n.deviceName(p.ID), d.Trust)
	}
	return trust, n.checkGrant(trust, g.Folders)
}

func otherTrust(name string, held model.Trust) error {
	return fmt.Errorf("%s is already in the group as a device of trust level %s, which a pairing does not change: remove it first, then adopt it again", name, held)
}

// missingTrust is the same for a device that the group has and that is missing
// here: it cannot be removed before it is back.
func missingTrust(name, held string) error {
	return fmt.Errorf("%s is already in the group as a device of trust level %s, which a pairing does not change: "+
		"add it here without a trust level first, to be able to remove it, then adopt it again", name, held)
}

// errNodeCode refuses the "pair" code of an untrusted node, which vouches for
// nobody: this device would hold it as trusted, and send it folder keys.
func errNodeCode(name string) error {
	return fmt.Errorf("%s is an untrusted node: it cannot bring this device into the group. "+
		"Make a %q code on it and adopt it here, as an untrusted device", name, pairing.KindJoin)
}

// announcesNode reports whether a device describes itself as an untrusted
// node: one of an older version shows "pair" codes nevertheless.
func announcesNode(id identity.DeviceID, sts []*pb.SignedStatement) bool {
	return slices.ContainsFunc(sts, func(ss *pb.SignedStatement) bool {
		st, err := pairing.Decode(ss)
		return err == nil && st.IsAnnounce() && st.Subject == id && st.Body.Trust == pb.TrustLevel_UNTRUSTED
	})
}

// refusedTrust tells why a creator refused a valid token: held is the trust
// level it has for this device, unspecified when the token is not valid.
func refusedTrust(name string, held pb.TrustLevel) error {
	switch held {
	case pb.TrustLevel_TRUSTED:
		return fmt.Errorf("%s holds this device as trusted, and its code is for an untrusted one: remove this device there first, then pair it again", name)
	case pb.TrustLevel_UNTRUSTED:
		return fmt.Errorf("%s holds this device as an untrusted node, which cannot adopt it", name)
	}
	return ErrPairingRefused
}

// explainRefusal replaces "wrong or expired" by what a device that was
// removed from the group needs to know: it is not always told. forgotten: the
// creator, a member here, does not know this device any more.
func (n *Node) explainRefusal(p pairing.Payload, err error, forgotten bool) error {
	if !errors.Is(err, ErrPairingRefused) || !(forgotten || n.group.Revoked(n.id.ID)) {
		return err
	}
	return fmt.Errorf("this device was removed from the group, and %s did not take it back: its code is wrong, expired or already used, "+
		"or its version only takes a removed device back by adopting it (make a %q code here)", n.deviceName(p.ID), pairing.KindJoin)
}

// creatorLink is a way for the user of a payload to talk to its creator.
type creatorLink struct {
	peer transport.Peer
	// ask sends the request and returns the answer. mutual: the creator
	// already knew this device.
	ask func(*pb.PairRequest) (resp *pb.PairResponse, mutual bool, err error)
}

var (
	// errLinkLost: the link with a creator ended before its answer.
	errLinkLost = errors.New("connection lost")
	// errNoAnswer: a creator said nothing in time.
	errNoAnswer = errors.New("no answer: see whether the other device took this one in before trying again")
)

// sessionLink uses the session open with the creator of a payload, which each
// side then knows; nil without one.
func (n *Node) sessionLink(ctx context.Context, creator identity.DeviceID) *creatorLink {
	keys, ok := n.group.Keys(creator)
	e := n.sessionEntry(creator)
	if e == nil || e.ended() || !ok {
		return nil
	}
	return &creatorLink{
		peer: transport.Peer{ID: creator, EdPublic: keys.Ed25519, MLPublic: keys.MLDSA, Name: n.deviceName(creator)},
		ask: func(req *pb.PairRequest) (*pb.PairResponse, bool, error) {
			resp, err := n.askInSession(ctx, e.s, req)
			return resp, true, err
		},
	}
}

// unanswered stands for the answer of an older version to a member that uses
// its code: it ignores the request, and its code does nothing. Each side
// knows the other, which is what the code was for.
func unanswered() *pb.PairResponse { return &pb.PairResponse{Accepted: true} }

// askOnConn sends a pairing request to a creator just reached and waits for
// its answer, for wait at most.
func askOnConn(ctx context.Context, c *transport.Conn, req *pb.PairRequest, wait time.Duration) (resp *pb.PairResponse, mutual bool, err error) {
	defer context.AfterFunc(ctx, func() { c.Close() })()
	deadline := time.Now().Add(wait)
	c.SetReadDeadline(deadline)
	c.SetWriteDeadline(deadline)
	if c.WriteMessage(&pb.Message{Body: &pb.Message_PairRequest{PairRequest: req}}) != nil {
		return nil, false, cmp.Or(ctx.Err(), errLinkLost)
	}
	for {
		msg, err := c.ReadMessage()
		switch silent := errors.Is(err, os.ErrDeadlineExceeded); {
		case ctx.Err() != nil:
			return nil, mutual, ctx.Err()
		case silent && mutual:
			return unanswered(), true, nil
		case silent:
			return nil, false, errNoAnswer
		case err != nil || msg.GetClose() != nil:
			return nil, mutual, errLinkLost
		case msg.GetPairResponse() != nil:
			return msg.GetPairResponse(), mutual, nil
		}
		// The creator knows this device: for it this is an ordinary
		// session, in which it answers among the rest.
		if !mutual {
			mutual = true
			c.SetReadDeadline(time.Now().Add(pairAnswerWait))
		}
	}
}

// pairAnswer is where the answer of a member to a request sent in its session
// is expected.
type pairAnswer struct {
	from identity.DeviceID
	resp chan *pb.PairResponse
}

// askInSession sends a pairing request to a member in its session and waits
// for its answer.
func (n *Node) askInSession(ctx context.Context, s *protocol.Session, req *pb.PairRequest) (*pb.PairResponse, error) {
	a := &pairAnswer{from: s.DeviceID(), resp: make(chan *pb.PairResponse, 1)}
	n.mu.Lock()
	n.pairAnswer = a
	n.mu.Unlock()
	defer func() {
		n.mu.Lock()
		n.pairAnswer = nil
		n.mu.Unlock()
	}()
	if s.Send(&pb.Message{Body: &pb.Message_PairRequest{PairRequest: req}}) != nil {
		return nil, errLinkLost
	}
	select {
	case resp := <-a.resp:
		return resp, nil
	case <-time.After(pairAnswerWait):
		return unanswered(), nil
	case <-s.Done():
		return nil, errLinkLost
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// pairingAnswered hands an answer received in a session to askInSession; one
// that comes too late is ignored.
func (n *Node) pairingAnswered(from identity.DeviceID, resp *pb.PairResponse) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if a := n.pairAnswer; a != nil && a.from == from {
		select {
		case a.resp <- resp:
		default:
		}
	}
}

// Meeting a payload's creator: dial rounds of pairRound, for pairDialTime at
// most, then for pairRedialTime when it was reached already.
const (
	pairDialTime   = 30 * time.Second
	pairRedialTime = 10 * time.Second
	pairRound      = 4 * time.Second
)

// redeem is a payload this device is using, and where its creator is met.
type redeem struct {
	creator identity.DeviceID
	// conns are the connections with the creator that were not used yet,
	// whoever dialed.
	conns chan *transport.Conn
	// found: where local discovery saw the creator.
	found []string
}

// add keeps a connection with the creator. Called with n.mu held, or by the
// only meeting there is.
func (r *redeem) add(c *transport.Conn) {
	select {
	case r.conns <- c:
	default:
		c.Close()
	}
}

// meeting gives the user of a payload the ways to talk to its creator, one
// after the other: the session they have, or else connections, whoever dials.
//
// Both may dial at the same time, and a creator that knows this device keeps
// one connection of the two by a rule of its own (startSession). This device
// cannot tell which: before the end it closes none, and gives up none that is
// being set up (docs/CRYPTO.md §5).
type meeting struct {
	n   *Node
	ctx context.Context
	p   pairing.Payload

	r       *redeem      // nil as long as the session is enough
	disc    lanDiscovery // nil without local discovery
	cancel  context.CancelFunc
	dialing bool
	dialed  chan error // the end of dial
	used    []*transport.Conn
}

// link returns the next way to talk to the creator.
func (m *meeting) link() (*creatorLink, error) {
	if l := m.n.sessionLink(m.ctx, m.p.ID); l != nil {
		return l, nil
	}
	c, err := m.next()
	if err != nil {
		return nil, err
	}
	m.used = append(m.used, c)
	m.n.learnKeys(c.Peer)
	return &creatorLink{
		peer: c.Peer,
		ask: func(req *pb.PairRequest) (*pb.PairResponse, bool, error) {
			return askOnConn(m.ctx, c, req, pairTimeout)
		},
	}, nil
}

// start has the connections of the creator come here.
func (m *meeting) start() {
	n := m.n
	// The dialer of a known creator would replace the connection in use.
	n.stopDialer(m.p.ID)
	m.r = &redeem{creator: m.p.ID, conns: make(chan *transport.Conn, 4)}
	m.dialed = make(chan error, 1)
	n.mu.Lock()
	n.redeem, m.disc = m.r, n.disc
	n.mu.Unlock()
	if m.disc != nil {
		m.disc.SetPairing(m.p.ID)
	}
}

// next returns a connection with the creator that was not used yet, dialing it
// unless there is one already.
func (m *meeting) next() (*transport.Conn, error) {
	if m.r == nil {
		m.start()
	}
	for {
		if !m.dialing && len(m.r.conns) == 0 {
			wait := pairDialTime
			if len(m.used) > 0 {
				wait = pairRedialTime
			}
			var ctx context.Context
			ctx, m.cancel = context.WithTimeout(m.ctx, wait)
			m.dialing = true
			go func() {
				c, err := m.dial(ctx)
				if err == nil {
					m.r.add(c)
				}
				m.dialed <- err
			}()
		}
		select {
		case c := <-m.r.conns:
			return c, nil
		case err := <-m.dialed:
			m.cancel()
			if m.dialing = false; err != nil && len(m.r.conns) == 0 {
				return nil, err
			}
		}
	}
}

// end closes the connections and has the dialer of a creator that is a member
// go on.
func (m *meeting) end() {
	if m.r == nil {
		return
	}
	n := m.n
	n.mu.Lock()
	n.redeem = nil
	n.mu.Unlock()
	if m.disc != nil {
		m.disc.SetPairing(identity.DeviceID{})
	}
	for _, c := range m.used {
		c.Close()
	}
	if m.dialing {
		m.cancel()
		go func() { // its connection may be there before it knows
			<-m.dialed
			m.closeUnused()
		}()
	} else {
		m.closeUnused()
	}
	if n.member(m.p.ID) {
		n.startDialer(m.p.ID)
		n.kickDialer(m.p.ID)
	}
}

func (m *meeting) closeUnused() {
	for len(m.r.conns) > 0 {
		(<-m.r.conns).Close()
	}
}

// redeeming tells whether this device is using a payload made by id.
func (n *Node) redeeming(id identity.DeviceID) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.redeem != nil && n.redeem.creator == id
}

// redeemerConn hands an authenticated connection from the creator of the
// payload in use to the meeting; false if no payload of that device is.
func (n *Node) redeemerConn(c *transport.Conn) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	r := n.redeem
	if r == nil || r.creator != c.Peer.ID {
		return false
	}
	r.add(c)
	return true
}

// redeemFound records an address where local discovery saw the creator of
// the payload in use. Dialing it meets the creator's dial-back on the same
// pair of addresses (an IPv6 link-local one, say), which the payload's own
// addresses may not.
func (n *Node) redeemFound(id identity.DeviceID, addr string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if r := n.redeem; r != nil && r.creator == id && !slices.Contains(r.found, addr) && len(r.found) < 16 {
		r.found = append(r.found, addr)
	}
}

// redeemAddresses lists the creator's addresses: the payload's, those found
// on the LAN, those of a creator this device knows, then the hubs'.
func (n *Node) redeemAddresses(p pairing.Payload) []string {
	n.mu.Lock()
	var found []string
	if n.redeem != nil {
		found = slices.Clone(n.redeem.found)
	}
	n.mu.Unlock()
	known := mergeAddresses(found, n.peerAddresses(p.ID))
	return mergeAddresses(mergeAddresses(p.Addresses, known), p.Hubs)
}

// dial connects to the payload's creator and checks its identity before
// anything is sent. It dials all the creator's addresses at once, from the
// listening port, and says on the LAN which payload it uses, so that a creator
// behind a firewall dials back (docs/PROTOCOL.md).
func (m *meeting) dial(ctx context.Context) (*transport.Conn, error) {
	n, p := m.n, m.p
	var lastErr error = errors.New("no address in the payload")
	var failed []string // answered, but not as the creator
	for ctx.Err() == nil {
		if m.disc != nil {
			m.disc.Query()
		}
		addrs := slices.DeleteFunc(n.redeemAddresses(p), func(a string) bool { return slices.Contains(failed, a) })
		if len(addrs) == 0 {
			failed = nil
			addrs = n.redeemAddresses(p)
		}
		raw, addr, err := raceDial(ctx, addrs, dialStagger, pairRound, n.dialTCP)
		if err == nil {
			var c *transport.Conn
			c, err = transport.Connect(ctx, meteredConn{raw, n}, n.transportOptions(), p.ID)
			if err == nil {
				return c, nil
			}
			if errors.Is(err, transport.ErrRejected) {
				return nil, ErrPairingRefused
			}
			err = fmt.Errorf("%s: %w", addr, err)
			failed = append(failed, addr)
		}
		if ctx.Err() == nil {
			lastErr = err
		}
		select {
		case <-ctx.Done():
		case <-time.After(500 * time.Millisecond):
		}
	}
	return nil, fmt.Errorf("cannot reach %s: %w", p.ID.Short(), lastErr)
}

// Dial-back of pairing candidates: one call at a time to an address, at
// most one every callbackInterval, and maxCallbacks at a time in all.
const (
	callbackInterval = 5 * time.Second
	maxCallbacks     = 4
)

// pairingFound is called by local discovery when a device says it is using
// a payload made by this one: while a token is valid, dial it back, so that
// pairing gets through a firewall on this side (docs/PROTOCOL.md).
func (n *Node) pairingFound(id identity.DeviceID, addr string) {
	// A member is dialed anyway (dialLoop).
	if n.ctx.Err() != nil || !n.tokens.Active() || n.member(id) {
		return
	}
	key := id.String() + " " + addr
	now := n.now()
	n.mu.Lock()
	if last, ok := n.callbacks[key]; (ok && now.Sub(last) < callbackInterval) || n.callbacksBusy[key] || len(n.callbacksBusy) >= maxCallbacks {
		n.mu.Unlock()
		return
	}
	if len(n.callbacks) > 64 {
		clear(n.callbacks)
	}
	n.callbacks[key] = now
	n.callbacksBusy[key] = true
	n.mu.Unlock()
	if !n.addWork(1) {
		n.mu.Lock()
		delete(n.callbacksBusy, key)
		n.mu.Unlock()
		return
	}
	go func() {
		defer n.wg.Done()
		defer func() {
			n.mu.Lock()
			delete(n.callbacksBusy, key)
			n.mu.Unlock()
		}()
		dctx, cancel := context.WithTimeout(n.ctx, dialTimeout)
		raw, err := n.dialTCP(dctx, addr)
		cancel()
		if err != nil {
			n.log.Debug("pairing dial-back", "device", id.Short(), "addr", addr, "err", err)
			return
		}
		hctx, cancel := context.WithTimeout(n.ctx, transport.DefaultTimeout)
		c, err := transport.Connect(hctx, meteredConn{raw, n}, n.transportOptions(), id)
		cancel()
		if err != nil {
			n.log.Debug("pairing dial-back", "device", id.Short(), "addr", addr, "err", err)
			return
		}
		if n.member(id) {
			n.startSession(c, c.IsClient())
			return
		}
		n.servePairing(c)
	}()
}

// checkGrant validates the folders granted to a new device. An untrusted
// device gets them sealed (SPEC.md §14); a vault is never granted. The
// configuration tells: a folder is not open while it restarts, when it was
// just shared for instance.
func (n *Node) checkGrant(trust model.Trust, folders []string) error {
	if trust != model.Trusted && trust != model.Untrusted {
		return fmt.Errorf("unknown trust level %d", trust)
	}
	cfg := n.Config()
	for _, f := range folders {
		fc, ok := cfg.Folder(f)
		if !ok {
			return fmt.Errorf("%w: %s", ErrNotFound, f)
		}
		if fc.Type == engine.Vault.String() {
			return errVault
		}
	}
	return nil
}

// ---------------------------------------------------------------- helpers

func firstNonEmpty(s ...string) string {
	for _, v := range s {
		if v != "" {
			return v
		}
	}
	return ""
}

func validAddresses(in []string) []string {
	var out []string
	for _, a := range in {
		if pairing.ValidAddress(a) == nil && len(out) < maxDeviceAddresses {
			out = append(out, a)
		}
	}
	return out
}

func mergeAddresses(a, b []string) []string {
	out := slices.Clone(a)
	for _, x := range b {
		if !slices.Contains(out, x) {
			out = append(out, x)
		}
	}
	return out
}

// addPeerConfig adds a device to the configuration. It neither dials nor
// publishes an event: callers decide. A member that is already there keeps
// its name, its trust level and who introduced it: a pairing only adds where
// it can be reached.
func (n *Node) addPeerConfig(p config.Peer) error {
	id, err := identity.ParseDeviceID(p.ID)
	if err != nil {
		return err
	}
	if id == n.id.ID {
		return errors.New("this is this device's own ID")
	}
	p.ID = id.String()
	keep := n.member(id)
	n.cfgMu.Lock()
	cfg, err := n.updateConfig(func(c *config.Config) error {
		old, ok := c.Peer(id)
		switch {
		case !ok:
			c.Peers = append(c.Peers, p)
		case keep:
			old.Name = firstNonEmpty(old.Name, p.Name)
			old.Addresses = validAddresses(mergeAddresses(p.Addresses, old.Addresses))
			old.Hub = old.Hub || p.Hub
		default:
			*old = p
		}
		return nil
	})
	n.cfgMu.Unlock()
	if err != nil {
		return err
	}
	if q, ok := cfg.Peer(id); ok {
		n.applyPeer(*q)
	}
	return nil
}

// dialSoon starts dialing a device that was just paired, after a short
// delay: the other side registers this device when it reads the pairing
// response, and dialing before that would be rejected.
func (n *Node) dialSoon(id identity.DeviceID) {
	n.connMu.Lock()
	if n.ctx == nil || n.ctx.Err() != nil {
		n.connMu.Unlock()
		return
	}
	generation := n.lifecycleGeneration.Load()
	n.connMu.Unlock()
	time.AfterFunc(2*time.Second, func() {
		if n.startDialerIfCurrent(id, generation) {
			n.kickDialerIfCurrent(id, generation)
		}
	})
}
