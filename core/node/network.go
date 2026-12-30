package node

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"net"
	"slices"
	"strconv"
	"sync"
	"time"

	"hlekkr/core/config"
	"hlekkr/core/identity"
	"hlekkr/core/model"
)

// Networks a phone reports (SPEC.md §10). A Linux daemon never reports one:
// every folder then syncs on any network.
const (
	NetworkUnmetered = "unmetered"
	NetworkMetered   = "metered"
	NetworkNone      = "none"
)

// SetNetwork records the current network and, when given, this device's
// addresses on it (Android: Go cannot list the interfaces there; they are
// what a pairing code advertises). Folders whose policy forbids the network
// are held: they exchange nothing until an allowed network returns. When this
// device leaves a network, for one of another kind or for another Wi-Fi, the
// sessions opened on it are closed (their addresses are gone on a phone); on
// any change, every device is dialed again.
func (n *Node) SetNetwork(kind string, addrs []string) error {
	switch kind {
	case NetworkUnmetered, NetworkMetered, NetworkNone:
	default:
		return fmt.Errorf("unknown network %q (expected %s, %s or %s)", kind, NetworkUnmetered, NetworkMetered, NetworkNone)
	}
	ips := make([]net.IP, 0, len(addrs)) // an empty list: no address
	for _, a := range addrs {
		ip := net.ParseIP(a)
		if ip == nil {
			return fmt.Errorf("invalid address %q", a)
		}
		ips = append(ips, ip)
	}
	n.netMu.Lock()
	defer n.netMu.Unlock()
	n.mu.Lock()
	previous := n.network
	changed := kind != previous
	left := changed && previous != ""
	if addrs != nil {
		changed = changed || !sameLAN(ips, n.hostIPs)
		n.hostIPs = ips
		// A network being set up has no address for a moment: that does not
		// tell which one it is.
		if lan := lanKeys(ips); len(lan) > 0 {
			left = left || missing(n.lan, lan)
			n.lan = lan
		}
	}
	if changed {
		n.lanPeer = false // another network: no known device seen there yet
	}
	n.network = kind
	n.mu.Unlock()
	if !changed {
		return nil
	}
	n.log.Info("network changed", "from", previous, "to", kind)
	n.metered.Store(kind == NetworkMetered)
	if left {
		// Before anything is said to the peers: a write to a connection
		// whose network is gone lasts minutes.
		n.closeSessions("network changed")
	}
	if kind != previous {
		n.applyNetworkLocked()
		n.saveState() // the process may be killed at any time
	}
	if kind != NetworkNone {
		n.kickAll()
	}
	n.publish(model.Event{Type: "network-changed", Message: kind})
	return nil
}

// sameLAN tells whether two lists of this device's addresses are on the
// same network: the same IPv4 addresses and IPv6 /64 prefixes, in any order.
// On one network a phone's temporary IPv6 addresses change, its prefix does
// not, and the host may list the addresses in another order.
func sameLAN(a, b []net.IP) bool {
	return slices.Equal(lanKeys(a), lanKeys(b))
}

// missing tells whether a network of before is no longer there (lanKeys).
func missing(before, now []string) bool {
	return slices.ContainsFunc(before, func(k string) bool { return !slices.Contains(now, k) })
}

func lanKeys(ips []net.IP) []string {
	var out []string
	for _, ip := range ips {
		if v4 := ip.To4(); v4 != nil {
			out = append(out, v4.String())
		} else if ip.IsGlobalUnicast() {
			out = append(out, ip.Mask(net.CIDRMask(64, 128)).String()+"/64")
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// Network returns the network last reported (empty if never).
func (n *Node) Network() string {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.network
}

// hostAddresses returns the addresses the host gave, nil if it never did.
func (n *Node) hostAddresses() []net.IP {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.hostIPs
}

// networkPolicy tells whether the current network forbids a folder, and
// otherwise up to what size it exchanges files (0: no limit), see
// applyPolicyLocked.
func (n *Node) networkPolicy(f config.Folder) (held bool, limit int64) {
	if n.Network() != NetworkMetered {
		return false, 0
	}
	if f.WiFiOnly() || n.MobileData().CapReached {
		return true, 0
	}
	return false, f.MobileMaxFileSize
}

// SetFolderNetwork changes a folder's network policy ("": unchanged) and the
// size above which its files wait for an unmetered network (nil: unchanged,
// 0: no limit). Both are applied, or neither.
func (n *Node) SetFolderNetwork(folder, policy string, size *int64) error {
	if size != nil && *size < 0 {
		return errors.New("the size must not be negative")
	}
	n.cfgMu.Lock()
	defer n.cfgMu.Unlock()
	var fc config.Folder
	var changed []string
	_, err := n.updateConfig(func(c *config.Config) error {
		f, ok := c.Folder(folder)
		if !ok {
			return fmt.Errorf("%w: folder %s", ErrNotFound, folder)
		}
		if policy != "" && policy != cmp.Or(f.Network, config.NetworkAny) {
			f.Network = policy
			changed = append(changed, policy)
		}
		if size != nil && *size != f.MobileMaxFileSize {
			f.MobileMaxFileSize = *size
			changed = append(changed, fmt.Sprint(*size))
		}
		if len(changed) == 0 {
			return errNoChange
		}
		fc = *f
		return nil
	})
	if errors.Is(err, errNoChange) {
		return nil
	}
	if err != nil {
		return err
	}
	n.applyPolicy(fc)
	for _, m := range changed {
		n.publish(model.Event{Type: "folder-network", Folder: folder, Message: m})
	}
	return nil
}

const (
	defaultNetworkCheck = 10 * time.Second
	// longSleep is a sleep after which the connections are in doubt: the others
	// may have closed them, and a router forgotten them, without a word.
	longSleep = 30 * time.Second
)

// networkLoop follows what a phone reports (SetNetwork) and a computer does
// not. Its own addresses tell that it is on another network. Its clock tells
// that it slept: it goes on meanwhile, and the timers do not.
func (n *Node) networkLoop() {
	defer n.wg.Done()
	t := time.NewTicker(n.opts.NetworkCheck)
	defer t.Stop()
	ips, clock, timer := n.localIPs(), n.now().Round(0), time.Now()
	for {
		select {
		case <-n.ctx.Done():
			return
		case <-t.C:
		}
		if n.Network() != "" {
			return
		}
		before := ips
		if now := n.localIPs(); now != nil {
			ips = now
		}
		slept := n.now().Round(0).Sub(clock) - time.Since(timer)
		clock, timer = n.now().Round(0), time.Now()
		if slept > longSleep {
			n.hearAgain() // or it did not sleep: its clock was set right
		}
		if slept > longSleep || !slices.EqualFunc(before, ips, net.IP.Equal) {
			n.networkMoved(before, ips, slept > longSleep)
		}
	}
}

// localIPs lists this device's addresses, nil if the system does not.
func (n *Node) localIPs() []net.IP {
	addrs, err := n.opts.LocalAddrs()
	if err != nil {
		return nil
	}
	ips := []net.IP{}
	for _, a := range addrs {
		if in, ok := a.(*net.IPNet); ok {
			ips = append(ips, in.IP)
		}
	}
	return ips
}

// networkMoved ends the sessions that the device left behind with an address,
// makes sure of those it cannot tell about, and has every device called again.
// The others go on: the network of a container that comes and goes takes
// nothing from them, and a phone that is asleep would not answer.
func (n *Node) networkMoved(before, now []net.IP, slept bool) {
	var dead []*sessionEntry
	inDoubt := slept
	for _, e := range n.openSessions() {
		through, _ := e.conn.LocalAddr().(*net.TCPAddr)
		if through == nil {
			continue
		}
		gone, unsure := fate(through.IP, before, now)
		if gone {
			dead = append(dead, e)
		}
		inDoubt = inDoubt || unsure
	}
	if !slept && len(dead) == 0 && sameLAN(before, now) {
		return // another order, or a temporary address that nothing used
	}
	n.log.Info("network changed", "slept", slept, "sessions lost", len(dead))
	n.endSessions("network changed", dead)
	if inDoubt {
		n.wg.Go(n.closeSilent)
	}
	n.callAll()
}

// fate tells what a change of this device's addresses does to a session that
// goes through one of them. It is gone with that address. One that is only for
// its link is the same on every network: when the device has left one, the other
// side is to be asked (unsure). One that was not listed says nothing: some work
// all the same, by a route.
func fate(through net.IP, before, now []net.IP) (gone, unsure bool) {
	if through.IsLinkLocalUnicast() && slices.ContainsFunc(now, through.Equal) {
		return false, missing(lanKeys(before), lanKeys(now))
	}
	return slices.ContainsFunc(before, through.Equal) && !slices.ContainsFunc(now, through.Equal), false
}

func (n *Node) openSessions() []*sessionEntry {
	n.mu.Lock()
	defer n.mu.Unlock()
	return slices.Collect(maps.Values(n.sessions))
}

func (n *Node) closeSessions(reason string) { n.endSessions(reason, n.openSessions()) }

// endSessions ends sessions. The model forgets them first: nothing more is
// written to connections that may be dead.
func (n *Node) endSessions(reason string, list []*sessionEntry) {
	var closing sync.WaitGroup
	for _, e := range list {
		n.model.OnDisconnected(e.s, errors.New(reason))
		closing.Go(func() { e.s.Close(reason) })
	}
	closing.Wait()
}

// Reconnect asks every dialer to try now, and ends the sessions that no
// longer answer (a phone's background synchronization starts with it). It
// returns once every session left has answered.
func (n *Node) Reconnect() {
	n.callAll()
	n.closeSilent()
}

// callAll has every device called now, and looked for on the local network.
func (n *Node) callAll() {
	n.kickAll()
	n.mu.Lock()
	disc := n.disc
	n.mu.Unlock()
	if disc != nil {
		disc.Query()
	}
}

// kickAll asks every dialer to try now, whatever it was waiting for: what
// failed on another network may work on this one.
func (n *Node) kickAll() {
	n.mu.Lock()
	list := slices.Collect(maps.Values(n.dialers))
	n.mu.Unlock()
	for _, d := range list {
		d.afresh.Store(true)
		signal(d.kick)
	}
}

// DeviceFound records an address where a known device answers, found by the
// host's own local discovery (Android's NsdManager: Go's multicast
// discovery cannot list interfaces there).
func (n *Node) DeviceFound(id, host string, port int) error {
	dev, err := identity.ParseDeviceID(id)
	if err != nil {
		return err
	}
	if host == "" || port <= 0 || port > 65535 {
		return fmt.Errorf("invalid address %q port %d", host, port)
	}
	n.deviceFound(dev, net.JoinHostPort(host, strconv.Itoa(port)))
	return nil
}
