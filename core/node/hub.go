package node

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/netip"
	"os/exec"
	"slices"
	"strings"
	"syscall"
	"time"

	"hlekkr/core/config"
	"hlekkr/core/identity"
	"hlekkr/core/model"
	"hlekkr/core/pairing"
	"hlekkr/core/protocol"
	"hlekkr/core/transport"
)

// Hub mode (SPEC.md §6): the public address is advertised to every peer,
// checked periodically, and kept up to date by an external command.

const (
	// maxAdvertised bounds the public addresses kept for one peer.
	maxAdvertised = 8
	// selfTestFailures consecutive failures raise hub-unreachable.
	selfTestFailures = 2
	// externalProof: a device connected from outside the LAN, now or this
	// recently, shows that the hub is reachable, whatever the self-test says
	// (a router may not loop a connection back to its own public address).
	externalProof = time.Hour
	// ddnsFailures consecutive failures raise ddns-failed.
	ddnsFailures = 2
	// ddnsGrace is how long the output of the dynamic DNS command is waited
	// for once its shell is over: a program it left running may keep it open.
	ddnsGrace = 2 * time.Second
	// DefaultDDNSInterval is how often the dynamic DNS command runs.
	DefaultDDNSInterval = 10 * time.Minute
	// DefaultHubCheckInterval is how often the hub checks its public address.
	DefaultHubCheckInterval = 10 * time.Minute
	// advertisedEvery is the shortest time between two writes of what peers
	// say of themselves.
	advertisedEvery = time.Minute
)

// ddnsTimeout bounds one run of the dynamic DNS command (a variable for
// tests).
var ddnsTimeout = time.Minute

type hubState struct {
	selfTestAt    time.Time
	selfTestOK    time.Time
	selfTestErr   string
	selfTestFails int
	failingSince  time.Time
	lastExternal  time.Time // end of the last session from outside (external)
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
	// LastExternal is when a known device was last connected from an address
	// outside the local network: now, as long as one is.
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
// Public advertisements keep their historical limits: 255 bytes, and a port
// given by its number.
func validAddress(a string) bool {
	_, port, err := net.SplitHostPort(a)
	return err == nil && strings.Trim(port, "0123456789") == "" && len(a) <= 255 && pairing.ValidAddress(a) == nil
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
// It speaks as often as it likes: advertisedLoop writes this down, so that a
// session neither waits for the disk nor wears it out.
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
	if said, ok := n.hubFlags[from]; !ok || said != hub {
		n.hubFlags[from] = hub
		changed = true
	}
	n.mu.Unlock()
	if changed {
		n.log.Debug("a device describes itself", "device", from.Short(), "addresses", clean, "hub", hub)
		signal(n.advertKick)
	}
}

// advertisedLoop saves what peers say of themselves: at once, then after a
// pause during which only the last word of each one counts.
func (n *Node) advertisedLoop() {
	defer n.wg.Done()
	for {
		select {
		case <-n.ctx.Done():
			return
		case <-n.advertKick:
		}
		n.saveState()
		n.saveHubFlags()
		select {
		case <-n.ctx.Done():
			return
		case <-time.After(advertisedEvery):
		}
	}
}

// saveHubFlags records in the configuration the peers that no longer say of
// themselves what it holds.
func (n *Node) saveHubFlags() {
	n.cfgMu.Lock()
	defer n.cfgMu.Unlock()
	n.mu.Lock()
	flags := maps.Clone(n.hubFlags)
	n.mu.Unlock()
	var changed []identity.DeviceID
	c, err := n.updateConfig(func(c *config.Config) error {
		for id, hub := range flags {
			if p, ok := c.Peer(id); ok && p.Hub != hub {
				p.Hub = hub
				changed = append(changed, id)
			}
		}
		if len(changed) == 0 {
			return errNoChange
		}
		return nil
	})
	if errors.Is(err, errNoChange) {
		return
	}
	if err != nil {
		n.log.Warn("the devices that are hubs are not recorded", "err", err)
		return
	}
	for _, id := range changed {
		p, _ := c.Peer(id)
		n.applyPeer(*p)
	}
}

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

// noteIncoming records the session of a known device that dialed this one
// from outside the local network: it proves that the public address works,
// for as long as it lasts.
func (n *Node) noteIncoming(s *protocol.Session, remote net.Addr) {
	if remote == nil || !n.fromOutside(remote.String()) {
		return
	}
	id := s.DeviceID()
	n.mu.Lock()
	defer n.mu.Unlock()
	n.hub.lastExternal = n.now()
	// Another session may have been kept instead of that one (startSession),
	// which this device dialed.
	if e := n.sessions[id]; e != nil && e.s == s && e.client == id {
		e.external = true
	}
}

// fromOutside reports whether addr is out of the local network. An IPv6
// address says nothing by itself, they are all public: one that shares the
// /64 prefix of this device is on its network.
func (n *Node) fromOutside(addr string) bool {
	if isLocalAddress(addr) {
		return false
	}
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	own := lanKeys(n.ownAddresses())
	return !slices.ContainsFunc(lanKeys([]net.IP{net.ParseIP(host)}), func(k string) bool { return slices.Contains(own, k) })
}

// ownAddresses returns this device's addresses, as the host gave them or as
// the system lists them.
func (n *Node) ownAddresses() []net.IP {
	if ips := n.hostAddresses(); ips != nil {
		return ips
	}
	var ips []net.IP
	addrs, _ := net.InterfaceAddrs()
	for _, a := range addrs {
		if ipn, ok := a.(*net.IPNet); ok {
			ips = append(ips, ipn.IP)
		}
	}
	return ips
}

// lastExternalLocked is when a device was last connected from outside. Called
// with mu held.
func (n *Node) lastExternalLocked() time.Time {
	for _, e := range n.sessions {
		if e.external && !e.ended() {
			return n.now()
		}
	}
	return n.hub.lastExternal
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
	// The shell runs in a process group of its own, which ends whole: the
	// program that hangs is most often a child of the shell.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = ddnsGrace
	err := cmd.Run()
	if n.ctx.Err() != nil {
		return
	}
	if errors.Is(err, exec.ErrWaitDelay) {
		err = nil // the shell succeeded, and left a program running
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
	h, external := n.hub, n.lastExternalLocked()
	n.mu.Unlock()
	return &HubStatus{
		Hub: cfg.Device.Hub, PublicAddress: cfg.Device.PublicAddress,
		SelfTest: h.selfTestAt, SelfTestOK: h.selfTestOK, SelfTestError: h.selfTestErr,
		LastExternal: external,
		DDNS:         h.ddnsAt, DDNSOK: h.ddnsOK, DDNSError: h.ddnsErr,
	}
}

func (n *Node) hubProblems(cfg *config.Config, now time.Time, add func(Problem)) {
	n.mu.Lock()
	h, external := n.hub, n.lastExternalLocked()
	n.mu.Unlock()
	pub := cfg.Device.PublicAddress
	if cfg.Device.Hub && pub != "" && h.selfTestFails >= selfTestFailures && now.Sub(external) > externalProof {
		add(Problem{Level: StateWarning, Kind: "hub-unreachable", Since: h.failingSince,
			Message: pub + ": " + h.selfTestErr})
	}
	if cfg.Device.DDNSCommand != "" && h.ddnsFails >= ddnsFailures {
		add(Problem{Level: StateWarning, Kind: "ddns-failed", Message: h.ddnsErr})
	}
}
