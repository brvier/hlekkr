package node

import (
	"errors"
	"fmt"
	"net"
	"slices"
	"strconv"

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
// are held: they exchange nothing until an allowed network returns. On a
// change, sessions opened on the previous network are closed (their
// addresses are gone on a phone) and every device is dialed again.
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
	n.mu.Lock()
	previous := n.network
	n.network = kind
	if kind != previous || (addrs != nil && !sameLAN(ips, n.hostIPs)) {
		n.lanPeer = false // another network: no known device seen there yet
	}
	if addrs != nil {
		n.hostIPs = ips
	}
	n.mu.Unlock()
	if previous == kind {
		return nil
	}
	n.log.Info("network changed", "from", previous, "to", kind)
	n.metered.Store(kind == NetworkMetered)
	n.applyNetwork()
	n.saveState() // the process may be killed at any time
	if previous != "" {
		n.closeSessions("network changed")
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
// applyNetwork.
func (n *Node) networkPolicy(f config.Folder) (held bool, limit int64) {
	if n.Network() != NetworkMetered {
		return false, 0
	}
	if f.WiFiOnly() || n.MobileData().CapReached {
		return true, 0
	}
	return false, f.MobileMaxFileSize
}

// SetFolderNetwork changes a folder's network policy.
func (n *Node) SetFolderNetwork(folder, policy string) error {
	if policy == "" {
		policy = config.NetworkAny
	}
	n.cfgMu.Lock()
	defer n.cfgMu.Unlock()
	var fc config.Folder
	_, err := n.updateConfig(func(c *config.Config) error {
		f, ok := c.Folder(folder)
		if !ok {
			return fmt.Errorf("%w: folder %s", ErrNotFound, folder)
		}
		if f.Network == policy || (f.Network == "" && policy == config.NetworkAny) {
			return errNoChange
		}
		f.Network = policy
		fc = *f
		return nil
	})
	if errors.Is(err, errNoChange) {
		return nil
	}
	if err != nil {
		return err
	}
	held, limit := n.networkPolicy(fc)
	n.model.SetSizeLimit(folder, limit)
	n.model.SetHeld(folder, held)
	n.publish(model.Event{Type: "folder-network", Folder: folder, Message: policy})
	return nil
}

// SetFolderMobileLimit sets the size above which a folder's files wait for
// an unmetered network (0: no limit).
func (n *Node) SetFolderMobileLimit(folder string, size int64) error {
	if size < 0 {
		return errors.New("the size must not be negative")
	}
	n.cfgMu.Lock()
	defer n.cfgMu.Unlock()
	var fc config.Folder
	_, err := n.updateConfig(func(c *config.Config) error {
		f, ok := c.Folder(folder)
		if !ok {
			return fmt.Errorf("%w: folder %s", ErrNotFound, folder)
		}
		if f.MobileMaxFileSize == size {
			return errNoChange
		}
		f.MobileMaxFileSize = size
		fc = *f
		return nil
	})
	if errors.Is(err, errNoChange) {
		return nil
	}
	if err != nil {
		return err
	}
	held, limit := n.networkPolicy(fc)
	n.model.SetSizeLimit(folder, limit)
	n.model.SetHeld(folder, held)
	n.publish(model.Event{Type: "folder-network", Folder: folder, Message: fmt.Sprint(size)})
	return nil
}

// closeSessions ends every open session.
func (n *Node) closeSessions(reason string) {
	n.mu.Lock()
	var list []*sessionEntry
	for _, e := range n.sessions {
		list = append(list, e)
	}
	n.mu.Unlock()
	for _, e := range list {
		e.s.Close(reason)
	}
}

// Reconnect asks every dialer to try now (a phone's background
// synchronization starts with it).
func (n *Node) Reconnect() {
	n.kickAll()
	n.mu.Lock()
	disc := n.disc
	n.mu.Unlock()
	if disc != nil {
		disc.Query()
	}
}

// kickAll asks every dialer to try now.
func (n *Node) kickAll() {
	n.mu.Lock()
	var ids []identity.DeviceID
	for id := range n.dialers {
		ids = append(ids, id)
	}
	n.mu.Unlock()
	for _, id := range ids {
		n.kickDialer(id)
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
