package node

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"time"

	"hlekkr/core/config"
	"hlekkr/core/identity"
	"hlekkr/core/model"
	"hlekkr/core/transport"
)

// Hub mode (SPEC.md §6): the public address is advertised to every peer,
// checked periodically, and kept up to date by an external command.

const (
	// maxAdvertised bounds the public addresses kept for one peer.
	maxAdvertised = 8
	// selfTestFailures consecutive failures raise hub-unreachable.
	selfTestFailures = 2
	// externalProof: an incoming connection from outside the LAN this
	// recent shows that the hub is reachable, whatever the self-test says
	// (a router may not loop a connection back to its own public address).
	externalProof = time.Hour
	// ddnsFailures consecutive failures raise ddns-failed.
	ddnsFailures = 2
	// ddnsTimeout bounds one run of the dynamic DNS command.
	ddnsTimeout = time.Minute
	// DefaultDDNSInterval is how often the dynamic DNS command runs.
	DefaultDDNSInterval = 10 * time.Minute
	// DefaultHubCheckInterval is how often the hub checks its public address.
	DefaultHubCheckInterval = 10 * time.Minute
)

type hubState struct {
	selfTestAt    time.Time
	selfTestOK    time.Time
	selfTestErr   string
	selfTestFails int
	failingSince  time.Time
	lastExternal  time.Time
	ddnsAt        time.Time
	ddnsOK        time.Time
	ddnsErr       string
	ddnsFails     int
}

// HubStatus describes the public reachability of this device.
type HubStatus struct {
	Hub           bool   `json:"hub"`
	PublicAddress string `json:"publicAddress,omitempty"`
	// SelfTest is the last check of the public address, SelfTestOK the
	// last successful one.
	SelfTest      time.Time `json:"selfTest,omitzero"`
	SelfTestOK    time.Time `json:"selfTestOk,omitzero"`
	SelfTestError string    `json:"selfTestError,omitempty"`
	// LastExternal is the last connection of a known device from an
	// address outside the local network.
	LastExternal time.Time `json:"lastExternal,omitzero"`
	DDNS         time.Time `json:"ddns,omitzero"`
	DDNSOK       time.Time `json:"ddnsOk,omitzero"`
	DDNSError    string    `json:"ddnsError,omitempty"`
}

// isLocalAddress reports whether addr ("host:port") is an IP address of the
// local network (private, loopback, link-local). Names and public IP
// addresses are not: they are tried after local discovery (SPEC.md §6).
func isLocalAddress(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	ip, err := netip.ParseAddr(host)
	if err != nil {
		return false
	}
	ip = ip.Unmap()
	return ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast()
}

// validAddress accepts "host:port" with a usable port and a short host.
func validAddress(a string) bool {
	host, port, err := net.SplitHostPort(a)
	if err != nil || host == "" || len(a) > 255 {
		return false
	}
	p, err := strconv.Atoi(port)
	return err == nil && p > 0 && p < 65536
}

// advertise is what this device says of itself in every cluster
// configuration: its public address, and whether it is a hub.
func (n *Node) advertise() ([]string, bool) {
	cfg := n.Config()
	var out []string
	if pub := cfg.Device.PublicAddress; pub != "" {
		out = append(out, pub)
	}
	return out, cfg.Device.Hub
}

// advertised records what a peer says of itself: its public addresses
// (kept in the state, tried last) and its hub flag (kept in the
// configuration). A session is authenticated: a peer speaks for itself only.
func (n *Node) advertised(from identity.DeviceID, addrs []string, hub bool) {
	var clean []string
	for _, a := range addrs {
		if validAddress(a) && !isLocalAddress(a) && !slices.Contains(clean, a) && len(clean) < maxAdvertised {
			clean = append(clean, a)
		}
	}
	n.mu.Lock()
	changed := !slices.Equal(n.learned[from], clean)
	if changed {
		if len(clean) == 0 {
			delete(n.learned, from)
		} else {
			n.learned[from] = clean
		}
	}
	n.mu.Unlock()
	if changed {
		n.log.Info("public addresses of a device", "device", from.Short(), "addresses", clean)
		n.saveState()
	}
	if d, ok := n.model.Device(from); ok && d.Hub != hub {
		n.cfgMu.Lock()
		cfg, err := n.updateConfig(func(c *config.Config) error {
			p, ok := c.Peer(from)
			if !ok {
				return errUnknownDevice
			}
			p.Hub = hub
			return nil
		})
		n.cfgMu.Unlock()
		if err != nil {
			n.log.Debug("record hub flag", "device", from.Short(), "err", err)
			return
		}
		if p, ok := cfg.Peer(from); ok {
			n.applyPeer(*p)
		}
	}
}

var errUnknownDevice = errors.New("unknown device")

// orderAddresses puts addresses in the order of SPEC.md §6: local addresses
// known, addresses found by local discovery, then public addresses (names,
// public IP addresses, addresses the device advertised).
func orderAddresses(known, found, learned []string) []string {
	var out, public []string
	add := func(list *[]string, a string) {
		if !slices.Contains(out, a) && !slices.Contains(public, a) {
			*list = append(*list, a)
		}
	}
	for _, a := range known {
		if isLocalAddress(a) {
			add(&out, a)
		}
	}
	for _, a := range found {
		add(&out, a)
	}
	for _, a := range known {
		if !isLocalAddress(a) {
			add(&public, a)
		}
	}
	for _, a := range learned {
		add(&public, a)
	}
	return append(out, public...)
}

// dialFunc opens a TCP connection.
type dialFunc func(ctx context.Context, addr string) (net.Conn, error)

func plainDial(ctx context.Context, addr string) (net.Conn, error) {
	var d net.Dialer
	return d.DialContext(ctx, "tcp", addr)
}

// raceDial connects to the first address that answers, with dial (nil: from
// any port). Dials start in order, each one stagger after the previous or
// as soon as it fails, so that an unreachable LAN address (a phone away
// from home) does not delay the public one by a whole timeout.
func raceDial(ctx context.Context, addrs []string, stagger, timeout time.Duration, dial dialFunc) (net.Conn, string, error) {
	if dial == nil {
		dial = plainDial
	}
	if len(addrs) == 0 {
		return nil, "", errors.New("no address")
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	type result struct {
		c    net.Conn
		addr string
		err  error
	}
	results := make(chan result, len(addrs))
	next, pending := 0, 0
	launch := func() {
		a := addrs[next]
		next++
		pending++
		go func() {
			dctx, dcancel := context.WithTimeout(ctx, timeout)
			defer dcancel()
			c, err := dial(dctx, a)
			results <- result{c, a, err}
		}()
	}
	launch()
	timer := time.NewTimer(stagger)
	defer timer.Stop()
	var lastErr error
	for pending > 0 {
		select {
		case r := <-results:
			pending--
			if r.err == nil {
				// The losers are cancelled by the deferred cancel; close
				// any that connected anyway.
				go func(left int) {
					for range left {
						if x := <-results; x.c != nil {
							x.c.Close()
						}
					}
				}(pending)
				return r.c, r.addr, nil
			}
			lastErr = fmt.Errorf("%s: %w", r.addr, r.err)
			if next < len(addrs) {
				launch()
				timer.Reset(stagger)
			}
		case <-timer.C:
			if next < len(addrs) {
				launch()
				timer.Reset(stagger)
			}
		}
	}
	return nil, "", lastErr
}

// ---------------------------------------------------------------- self-test

// hubLoop checks the public address of a hub: soon after start, after a
// dynamic DNS update, then every HubCheckInterval.
func (n *Node) hubLoop() {
	defer n.wg.Done()
	t := time.NewTimer(min(10*time.Second, n.opts.HubCheckInterval))
	defer t.Stop()
	for {
		select {
		case <-n.ctx.Done():
			return
		case <-n.hubKick:
		case <-t.C:
		}
		n.selfTest()
		t.Reset(n.opts.HubCheckInterval)
	}
}

func (n *Node) kickHub() {
	select {
	case n.hubKick <- struct{}{}:
	default:
	}
}

// selfTest connects to this device's own public address and expects to
// find itself there: the name resolves, the port answers, and it is this
// device that answers. Only this device holds its keys, so nothing else can
// pass (docs/CRYPTO.md §3).
func (n *Node) selfTest() {
	cfg := n.Config()
	pub := cfg.Device.PublicAddress
	if !cfg.Device.Hub || pub == "" {
		return
	}
	ctx, cancel := context.WithTimeout(n.ctx, transport.DefaultTimeout)
	defer cancel()
	err := func() error {
		// From any port: the check is about the listener, not about
		// meeting a device that dials back.
		raw, err := plainDial(ctx, pub)
		if err != nil {
			return err
		}
		c, err := transport.Connect(ctx, raw, n.transportOptions(), n.id.ID)
		if err != nil {
			if errors.Is(err, transport.ErrUnexpectedPeer) {
				return errors.New("another device answers at this address")
			}
			return err
		}
		c.Close()
		return nil
	}()
	if n.ctx.Err() != nil {
		return
	}
	now := n.now()
	n.mu.Lock()
	h := &n.hub
	h.selfTestAt = now
	raise := false
	if err == nil {
		h.selfTestOK, h.selfTestErr, h.selfTestFails, h.failingSince = now, "", 0, time.Time{}
	} else {
		h.selfTestErr = err.Error()
		h.selfTestFails++
		if h.selfTestFails == 1 {
			h.failingSince = now
		}
		raise = h.selfTestFails == selfTestFailures
	}
	n.mu.Unlock()
	if err != nil {
		n.log.Warn("public address check failed", "addr", pub, "err", err)
	} else {
		n.log.Debug("public address check passed", "addr", pub)
	}
	if raise {
		n.publish(model.Event{Type: "hub-unreachable", Message: pub + ": " + err.Error()})
	}
}

// noteIncoming records a session opened by a known device from outside the
// local network: proof that the public address works.
func (n *Node) noteIncoming(remote net.Addr) {
	if remote == nil || isLocalAddress(remote.String()) {
		return
	}
	n.mu.Lock()
	n.hub.lastExternal = n.now()
	n.mu.Unlock()
}

// ---------------------------------------------------------------- dynamic DNS

// ddnsLoop runs the dynamic DNS command at start and every ddns_interval.
// The command is the user's: no provider is built in (SPEC.md §6).
func (n *Node) ddnsLoop() {
	defer n.wg.Done()
	for {
		cfg := n.Config()
		if cmd := cfg.Device.DDNSCommand; cmd != "" {
			n.runDDNS(cmd)
		}
		every := cfg.Device.DDNSInterval.Duration
		if every <= 0 {
			every = DefaultDDNSInterval
		}
		select {
		case <-n.ctx.Done():
			return
		case <-time.After(every):
		}
	}
}

// tailBuffer keeps the last bytes written to it.
type tailBuffer struct{ b []byte }

const tailSize = 2048

func (t *tailBuffer) Write(p []byte) (int, error) {
	t.b = append(t.b, p...)
	if len(t.b) > tailSize {
		t.b = t.b[len(t.b)-tailSize:]
	}
	return len(p), nil
}

func (t *tailBuffer) lastLine() string {
	s := strings.TrimSpace(string(bytes.ToValidUTF8(t.b, nil)))
	if i := strings.LastIndexByte(s, '\n'); i >= 0 {
		s = s[i+1:]
	}
	if len(s) > 200 {
		s = s[:200] + "…"
	}
	return s
}

func (n *Node) runDDNS(command string) {
	ctx, cancel := context.WithTimeout(n.ctx, ddnsTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/bin/sh", "-c", command)
	var out tailBuffer
	cmd.Stdout, cmd.Stderr = &out, &out
	err := cmd.Run()
	if n.ctx.Err() != nil {
		return
	}
	if err != nil {
		if ctx.Err() != nil {
			err = fmt.Errorf("no answer after %s", ddnsTimeout)
		}
		if line := out.lastLine(); line != "" {
			err = fmt.Errorf("%w: %s", err, line)
		}
	}
	now := n.now()
	n.mu.Lock()
	h := &n.hub
	h.ddnsAt = now
	recovered := false
	if err == nil {
		recovered = h.ddnsFails > 0 || h.ddnsOK.IsZero()
		h.ddnsOK, h.ddnsErr, h.ddnsFails = now, "", 0
	} else {
		h.ddnsErr = err.Error()
		h.ddnsFails++
	}
	first := h.ddnsFails == 1
	n.mu.Unlock()
	switch {
	case err != nil:
		n.log.Warn("dynamic DNS command failed", "err", err)
		if first {
			n.publish(model.Event{Type: "ddns-failed", Message: err.Error()})
		}
	case recovered:
		n.log.Info("dynamic DNS command succeeded")
		n.kickHub()
	default:
		n.log.Debug("dynamic DNS command succeeded")
	}
}

// ---------------------------------------------------------------- status

func (n *Node) hubStatus(cfg *config.Config) *HubStatus {
	if !cfg.Device.Hub && cfg.Device.DDNSCommand == "" {
		return nil
	}
	n.mu.Lock()
	h := n.hub
	n.mu.Unlock()
	return &HubStatus{
		Hub: cfg.Device.Hub, PublicAddress: cfg.Device.PublicAddress,
		SelfTest: h.selfTestAt, SelfTestOK: h.selfTestOK, SelfTestError: h.selfTestErr,
		LastExternal: h.lastExternal,
		DDNS:         h.ddnsAt, DDNSOK: h.ddnsOK, DDNSError: h.ddnsErr,
	}
}

func (n *Node) hubProblems(cfg *config.Config, now time.Time, add func(Problem)) {
	n.mu.Lock()
	h := n.hub
	n.mu.Unlock()
	pub := cfg.Device.PublicAddress
	if cfg.Device.Hub && pub != "" && h.selfTestFails >= selfTestFailures &&
		(h.lastExternal.IsZero() || now.Sub(h.lastExternal) > externalProof) {
		add(Problem{Level: StateWarning, Kind: "hub-unreachable", Since: h.failingSince,
			Message: pub + ": " + h.selfTestErr})
	}
	if cfg.Device.DDNSCommand != "" && h.ddnsFails >= ddnsFailures {
		add(Problem{Level: StateWarning, Kind: "ddns-failed", Message: h.ddnsErr})
	}
}
