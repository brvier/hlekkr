package mobile

import (
	"encoding/json"
	"net"
	"slices"
	"strings"

	"hlekkr/core/node"
)

// phoneNetworks is what the phone is connected to, as Android describes it.
// The app only reports it: what it means is decided here.
type phoneNetworks struct {
	Networks []phoneNetwork `json:"networks"`
	// Interfaces are those of none of these networks. The ones over which
	// the phone shares its connection are among them.
	Interfaces []struct {
		Multicast bool     `json:"multicast"`
		Addresses []string `json:"addresses"`
	} `json:"interfaces"`
}

type phoneNetwork struct {
	Default  bool `json:"default"` // the one the app goes through
	Internet bool `json:"internet"`
	Metered  bool `json:"metered"`
	// Its transports; those of a VPN are also the ones it goes through.
	VPN       bool     `json:"vpn"`
	WiFi      bool     `json:"wifi"`
	Ethernet  bool     `json:"ethernet"`
	Cellular  bool     `json:"cellular"`
	Addresses []string `json:"addresses"`
}

func (n phoneNetwork) local() bool { return n.WiFi || n.Ethernet }

func parseNetworks(networksJSON string) (phoneNetworks, error) {
	var p phoneNetworks
	err := json.Unmarshal([]byte(networksJSON), &p)
	return p, err
}

// kind tells what the network in use costs (core/node). Android takes a VPN
// for metered unless its app says otherwise, even over a Wi-Fi that is not:
// it counts as what it goes through, when that leaves no doubt.
func (p phoneNetworks) kind() string {
	i := slices.IndexFunc(p.Networks, func(n phoneNetwork) bool { return n.Default })
	switch {
	case i < 0 || !p.Networks[i].Internet:
		return node.NetworkNone
	case !p.Networks[i].Metered || p.Networks[i].VPN && p.overFree(p.Networks[i]):
		return node.NetworkUnmetered
	}
	return node.NetworkMetered
}

// overFree reports whether a VPN goes through a Wi-Fi or a cable, and through
// nothing else, with none of the phone's being metered.
func (p phoneNetworks) overFree(vpn phoneNetwork) bool {
	below := 0
	for _, n := range p.Networks {
		if n.VPN || !n.local() {
			continue
		}
		if n.Metered {
			return false
		}
		below++
	}
	return below > 0 && vpn.local() && !vpn.Cellular
}

// addresses lists where other devices may reach the phone: on the network in
// use, on the Wi-Fi or the cable that a VPN hides, and on the network it
// makes itself when it shares its connection.
func (p phoneNetworks) addresses() []string {
	out := []string{}
	for _, n := range p.Networks {
		if !n.Default && (n.VPN || !n.local()) {
			continue
		}
		for _, a := range n.Addresses {
			a, _, _ = strings.Cut(a, "%") // the interface of a link-local address
			out = append(out, a)
		}
	}
	for _, i := range p.Interfaces {
		for _, a := range i.Addresses {
			// Mobile networks have private addresses too, on interfaces
			// that know no multicast.
			if ip := net.ParseIP(a); i.Multicast && ip.To4() != nil && ip.IsPrivate() {
				out = append(out, a)
			}
		}
	}
	return out
}

// SetNetworks reports what the phone is connected to, as JSON: {"networks":
// [{"default", "internet", "metered", "vpn", "wifi", "ethernet", "cellular",
// "addresses"}], "interfaces": [{"multicast", "addresses"}]}, the interfaces
// being those that belong to no network.
func (c *Core) SetNetworks(networksJSON string) error {
	p, err := parseNetworks(networksJSON)
	if err != nil {
		return err
	}
	return c.n.SetNetwork(p.kind(), p.addresses())
}

// Metered reports whether the network in use is metered, from what
// SetNetworks takes; the core does not have to run.
func Metered(networksJSON string) bool {
	p, err := parseNetworks(networksJSON)
	return err == nil && p.kind() == node.NetworkMetered
}
