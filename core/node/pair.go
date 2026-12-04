package node

import (
	"context"
	"errors"
	"fmt"
	"net"
	"slices"
	"time"

	"hlekkr/core/config"
	"hlekkr/core/discovery"
	"hlekkr/core/identity"
	"hlekkr/core/model"
	"hlekkr/core/pairing"
	"hlekkr/core/protocol/pb"
	"hlekkr/core/transport"
)

// Pairing (SPEC.md §5, docs/CRYPTO.md §5).

// pairTimeout bounds the exchange after the handshake.
const pairTimeout = 20 * time.Second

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

// AdvertisedAddresses are the addresses other devices can dial.
func (n *Node) AdvertisedAddresses() []string {
	var addrs []string
	if ips := n.hostAddresses(); ips != nil {
		addrs = discovery.ListenAddresses(n.ListenAddrs(), ips)
	} else {
		addrs = discovery.LocalAddresses(n.ListenAddrs())
	}
	if pub := n.Config().Device.PublicAddress; pub != "" {
		addrs = append(addrs, pub)
	}
	return addrs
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

// CreatePairing makes a token. KindPair: this device is a member and grants
// the given trust and folders to the device that redeems it. KindJoin: this
// device is new and waits to be adopted by a member.
func (n *Node) CreatePairing(kind pairing.Kind, g pairing.Grant) (PairingOffer, error) {
	if kind != pairing.KindPair && kind != pairing.KindJoin {
		return PairingOffer{}, fmt.Errorf("unknown pairing kind %q", kind)
	}
	if kind == pairing.KindPair {
		if _, err := model.ParseTrust(g.Trust); err != nil {
			return PairingOffer{}, err
		}
		if g.Trust == "" {
			g.Trust = model.Trusted.String()
		}
		trust, _ := model.ParseTrust(g.Trust)
		if err := n.checkGrant(trust, g.Folders); err != nil {
			return PairingOffer{}, err
		}
	} else {
		g = pairing.Grant{}
	}
	addrs := n.AdvertisedAddresses()
	if len(addrs) == 0 {
		return PairingOffer{}, errors.New("this device does not listen on the network: the other device cannot reach it (set device.listen)")
	}
	token, expires, err := n.tokens.Create(kind, g)
	if err != nil {
		return PairingOffer{}, err
	}
	p := pairing.Payload{Kind: kind, ID: n.id.ID, Token: token, Addresses: addrs}
	if kind == pairing.KindPair {
		p.Hubs = n.hubAddresses()
	}
	s := p.String()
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

// servePairing handles a connection from an unknown device while a token is
// valid: one PairRequest, then the connection is closed.
func (n *Node) servePairing(c *transport.Conn) {
	defer c.Close()
	c.SetReadDeadline(n.now().Add(pairTimeout))
	c.SetWriteDeadline(n.now().Add(pairTimeout))
	msg, err := c.ReadMessage()
	if err != nil {
		return
	}
	req := msg.GetPairRequest()
	if req == nil {
		return
	}
	kind, grant, ok := n.tokens.Redeem(req.Token)
	if !ok {
		n.publish(model.Event{Type: "pairing-refused", Device: c.Peer.ID.String(), Name: c.Peer.Name,
			Message: "wrong, expired or used pairing token from " + c.Peer.Name})
		return
	}
	n.learnKeys(c.Peer)
	name := firstNonEmpty(req.DeviceName, c.Peer.Name)
	addrs := validAddresses(req.Addresses)
	switch kind {
	case pairing.KindPair:
		// This device is the member: register the new device, announce it
		// and describe the group.
		trust, _ := model.ParseTrust(grant.Trust)
		if err := n.addPairedDevice(c.Peer, name, addrs, req.Hub, trust, grant.Folders); err != nil {
			n.log.Error("pairing", "err", err)
			return
		}
		resp := &pb.PairResponse{Accepted: true, Trust: trustToPB(trust), Statements: n.group.Statements(),
			DeviceName: n.model.Name(), Addresses: n.AdvertisedAddresses(), Hub: n.Config().Device.Hub}
		c.WriteMessage(&pb.Message{Body: &pb.Message_PairResponse{PairResponse: resp}})
		n.publish(model.Event{Type: "device-paired", Device: c.Peer.ID.String(), Name: name,
			Message: fmt.Sprintf("%s paired (%s)", name, trust), Data: map[string]string{"trust": trust.String(), "role": "member"}})
	case pairing.KindJoin:
		// This device is new: the redeemer is the member adopting it.
		if err := n.addPeerConfig(config.Peer{ID: c.Peer.ID.String(), Name: name, Addresses: addrs,
			Trust: model.Trusted.String(), Hub: req.Hub}); err != nil {
			n.log.Error("pairing", "err", err)
			return
		}
		n.handleStatements(c.Peer.ID, req.Statements)
		resp := &pb.PairResponse{Accepted: true, DeviceName: n.model.Name(), Addresses: n.AdvertisedAddresses(), Hub: n.Config().Device.Hub}
		c.WriteMessage(&pb.Message{Body: &pb.Message_PairResponse{PairResponse: resp}})
		n.publish(model.Event{Type: "device-paired", Device: c.Peer.ID.String(), Name: name,
			Message: fmt.Sprintf("adopted by %s (this device: %s)", name, trustFromPB(req.Trust)),
			Data:    map[string]string{"trust": model.Trusted.String(), "selfTrust": trustFromPB(req.Trust).String(), "role": "new"}})
	}
	n.dialSoon(c.Peer.ID)
}

// addPairedDevice registers a device paired by this member, announces it to
// the group and shares the granted folders with it.
func (n *Node) addPairedDevice(p transport.Peer, name string, addrs []string, hub bool, trust model.Trust, folders []string) error {
	if err := n.addPeerConfig(config.Peer{ID: p.ID.String(), Name: name, Addresses: addrs, Trust: trust.String(), Hub: hub}); err != nil {
		return err
	}
	st, err := pairing.Announce(n.id, pairing.AnnounceInfo{Keys: pairing.Keys{Ed25519: p.EdPublic, MLDSA: p.MLPublic},
		Name: name, Trust: trustToPB(trust), Hub: hub, Addresses: addrs}, n.now())
	if err != nil {
		return err
	}
	n.groupMu.Lock()
	n.group.Record(st)
	n.groupMu.Unlock()
	n.saveGroup()
	// Every other known device gets an announcement too, so that the new
	// device learns the whole group from the response.
	n.announceKnown()
	n.relay(st, p.ID)
	for _, f := range folders {
		if err := n.ShareFolder(f, p.ID); err != nil {
			n.log.Warn("share folder with paired device", "folder", f, "err", err)
		}
	}
	return nil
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
	trust := model.Trusted
	if p.Kind == pairing.KindJoin {
		if trust, err = model.ParseTrust(g.Trust); err != nil {
			return PairResult{}, err
		}
		if err := n.checkGrant(trust, g.Folders); err != nil {
			return PairResult{}, err
		}
	}
	if d, ok := n.model.Device(p.ID); ok {
		return PairResult{Device: p.ID.String(), Name: d.Name, Trust: d.Trust.String(), Already: true}, nil
	}
	c, err := n.dialPairing(ctx, p)
	if err != nil {
		return PairResult{}, err
	}
	defer c.Close()
	n.learnKeys(c.Peer)
	deadline := n.now().Add(pairTimeout)
	c.SetReadDeadline(deadline)
	c.SetWriteDeadline(deadline)

	req := &pb.PairRequest{Token: p.Token, DeviceName: n.model.Name(), Addresses: n.AdvertisedAddresses(), Hub: n.Config().Device.Hub}
	var announce *pairing.Statement
	if p.Kind == pairing.KindJoin {
		announce, err = pairing.Announce(n.id, pairing.AnnounceInfo{Keys: pairing.Keys{Ed25519: c.Peer.EdPublic, MLDSA: c.Peer.MLPublic},
			Name: c.Peer.Name, Trust: trustToPB(trust), Addresses: p.Addresses}, n.now())
		if err != nil {
			return PairResult{}, err
		}
		n.announceKnown()
		req.Trust = trustToPB(trust)
		req.Statements = append(n.group.Statements(), announce.Signed)
	}
	if err := c.WriteMessage(&pb.Message{Body: &pb.Message_PairRequest{PairRequest: req}}); err != nil {
		return PairResult{}, err
	}
	msg, err := c.ReadMessage()
	if err != nil {
		return PairResult{}, ErrPairingRefused
	}
	res := PairResult{Device: p.ID.String(), Name: c.Peer.Name, Trust: trust.String()}
	var resp *pb.PairResponse
	switch {
	case msg.GetClusterConfig() != nil:
		// The other device already knows this one: an ordinary session
		// started. Register it on this side as well.
		res.Already = true
	case msg.GetPairResponse() != nil && msg.GetPairResponse().Accepted:
		resp = msg.GetPairResponse()
		res.Name = firstNonEmpty(resp.DeviceName, c.Peer.Name)
	default:
		return PairResult{}, ErrPairingRefused
	}
	var addrs []string
	if resp != nil {
		addrs = validAddresses(resp.Addresses)
	}
	addrs = mergeAddresses(p.Addresses, addrs)
	hub := resp != nil && resp.Hub

	if p.Kind == pairing.KindPair {
		if err := n.addPeerConfig(config.Peer{ID: p.ID.String(), Name: res.Name, Addresses: addrs, Trust: model.Trusted.String(), Hub: hub}); err != nil {
			return PairResult{}, err
		}
		if resp != nil {
			res.SelfTrust = trustFromPB(resp.Trust).String()
			n.handleStatements(p.ID, resp.Statements)
		}
		n.publish(model.Event{Type: "device-paired", Device: p.ID.String(), Name: res.Name,
			Message: fmt.Sprintf("joined the group of %s (this device: %s)", res.Name, res.SelfTrust),
			Data:    map[string]string{"trust": model.Trusted.String(), "selfTrust": res.SelfTrust, "role": "new"}})
	} else {
		if err := n.addPairedDevice(c.Peer, res.Name, addrs, hub, trust, g.Folders); err != nil {
			return PairResult{}, err
		}
		n.publish(model.Event{Type: "device-paired", Device: p.ID.String(), Name: res.Name,
			Message: fmt.Sprintf("%s adopted (%s)", res.Name, trust), Data: map[string]string{"trust": trust.String(), "role": "member"}})
	}
	c.Close()
	n.startDialer(p.ID)
	n.kickDialer(p.ID)
	return res, nil
}

// dialPairing connects to the payload's creator, trying its addresses then
// the hubs', and checks its identity before anything is sent.
func (n *Node) dialPairing(ctx context.Context, p pairing.Payload) (*transport.Conn, error) {
	var lastErr error = errors.New("no address in the payload")
	for _, a := range append(slices.Clone(p.Addresses), p.Hubs...) {
		dctx, cancel := context.WithTimeout(ctx, transport.DefaultTimeout)
		var d net.Dialer
		raw, err := d.DialContext(dctx, "tcp", a)
		if err != nil {
			cancel()
			lastErr = err
			continue
		}
		c, err := transport.Client(dctx, raw, n.transportOptions(), p.ID)
		cancel()
		if err != nil {
			if errors.Is(err, transport.ErrRejected) {
				err = ErrPairingRefused
			}
			lastErr = fmt.Errorf("%s: %w", a, err)
			continue
		}
		return c, nil
	}
	return nil, fmt.Errorf("cannot reach %s: %w", p.ID.Short(), lastErr)
}

// checkGrant validates the folders granted to a new device. An untrusted
// device gets them sealed (SPEC.md §14); a vault is never granted.
func (n *Node) checkGrant(_ model.Trust, folders []string) error {
	for _, f := range folders {
		r, err := n.runner(f)
		if err != nil {
			return err
		}
		if r.vf != nil {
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
		if pairing.ValidAddress(a) == nil && len(out) < 16 {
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
// publishes an event: callers decide.
func (n *Node) addPeerConfig(p config.Peer) error {
	id, err := identity.ParseDeviceID(p.ID)
	if err != nil {
		return err
	}
	if id == n.id.ID {
		return errors.New("this is this device's own ID")
	}
	p.ID = id.String()
	n.cfgMu.Lock()
	_, err = n.updateConfig(func(c *config.Config) error {
		if old, ok := c.Peer(id); ok {
			*old = p
		} else {
			c.Peers = append(c.Peers, p)
		}
		return nil
	})
	n.cfgMu.Unlock()
	if err != nil {
		return err
	}
	n.applyPeer(p)
	return nil
}

// dialSoon starts dialing a device that was just paired, after a short
// delay: the other side registers this device when it reads the pairing
// response, and dialing before that would be rejected.
func (n *Node) dialSoon(id identity.DeviceID) {
	time.AfterFunc(2*time.Second, func() {
		if n.ctx.Err() == nil {
			n.startDialer(id)
			n.kickDialer(id)
		}
	})
}
