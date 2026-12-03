package discovery

import (
	"net"
	"slices"
)

// usableInterfaces lists interfaces that are up and not loopback.
func usableInterfaces() []net.Interface {
	ifs, err := net.Interfaces()
	if err != nil {
		return nil
	}
	var out []net.Interface
	for _, ifi := range ifs {
		if ifi.Flags&net.FlagUp == 0 || ifi.Flags&net.FlagLoopback != 0 {
			continue
		}
		out = append(out, ifi)
	}
	return out
}

// interfaceIPs returns the addresses of an interface worth advertising: IPv4,
// and IPv6 outside link-local (a link-local address needs a zone the other
// device cannot know).
func interfaceIPs(ifi net.Interface) []net.IP {
	addrs, err := ifi.Addrs()
	if err != nil {
		return nil
	}
	var out []net.IP
	for _, a := range addrs {
		ipn, ok := a.(*net.IPNet)
		if !ok {
			continue
		}
		ip := ipn.IP
		if ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsMulticast() {
			continue
		}
		out = append(out, ip)
	}
	return out
}

// LocalAddresses turns listening addresses into addresses other devices can
// dial: an unspecified host (0.0.0.0, ::) becomes every address of every
// usable interface; anything else is kept as is.
func LocalAddresses(listen []string) []string {
	var out []string
	for _, l := range listen {
		host, port, err := net.SplitHostPort(l)
		if err != nil {
			continue
		}
		ip := net.ParseIP(host)
		if host != "" && (ip == nil || !ip.IsUnspecified()) {
			out = append(out, l)
			continue
		}
		v4only := ip != nil && ip.To4() != nil
		for _, ifi := range usableInterfaces() {
			for _, a := range interfaceIPs(ifi) {
				if v4only && a.To4() == nil {
					continue
				}
				out = append(out, net.JoinHostPort(a.String(), port))
			}
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}
