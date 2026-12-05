package discovery

import (
	"context"
	"log/slog"
	"net"
	"sync/atomic"
	"time"

	"golang.org/x/net/ipv4"

	"hlekkr/core/identity"
)

// AnnouncerConfig configures an Announcer.
type AnnouncerConfig struct {
	Self identity.DeviceID
	// Port is the listening port to announce.
	Port int
	// Addresses returns this device's addresses, as the host reports them;
	// an announcement leaves from each IPv4 one.
	Addresses func() []net.IP
	// Active tells whether announcing is wanted now, apart from a pairing,
	// which is always announced.
	Active func() bool
	Log    *slog.Logger
	// Interval between periodic announcements (default 1 min).
	Interval time.Duration
	// send replaces the network (tests): src is the source address, nil
	// for any.
	send func(src net.IP, b []byte) error
}

// Announcer announces this device without browsing or answering queries:
// phones (docs/PROTOCOL.md). On Android the mDNS port belongs to the
// system's own service and Go cannot list the network interfaces, so an
// announcement leaves from any port, through the interface of each address
// the host reports. The devices that browse take it like any other: one
// behind a firewall then dials this device, or dials it back during a
// pairing.
type Announcer struct {
	cfg      AnnouncerConfig
	trigger  chan struct{}
	pairWith atomic.Pointer[identity.DeviceID]
}

// minGap bounds the rate of announcements asked for with Query.
const minGap = time.Second

// NewAnnouncer returns an announcer; nothing is sent before Run.
func NewAnnouncer(cfg AnnouncerConfig) *Announcer {
	if cfg.Log == nil {
		cfg.Log = slog.New(slog.DiscardHandler)
	}
	if cfg.Interval == 0 {
		cfg.Interval = time.Minute
	}
	if cfg.Addresses == nil {
		cfg.Addresses = func() []net.IP { return nil }
	}
	if cfg.Active == nil {
		cfg.Active = func() bool { return true }
	}
	if cfg.send == nil {
		cfg.send = sendFrom
	}
	return &Announcer{cfg: cfg, trigger: make(chan struct{}, 1)}
}

// Query announces this device as soon as possible (the name matches
// Service.Query, which also asks for the others).
func (a *Announcer) Query() {
	select {
	case a.trigger <- struct{}{}:
	default:
	}
}

// SetPairing makes the announcements say that this device is using a
// pairing payload made by id, and announces it now, whether Active or not:
// the creator dials back. The zero ID ends it.
func (a *Announcer) SetPairing(id identity.DeviceID) {
	if id == (identity.DeviceID{}) {
		a.pairWith.Store(nil)
		return
	}
	a.pairWith.Store(&id)
	a.Query()
}

// Run announces until ctx ends: at once, a little later (RFC 6762 §8.3),
// then at each interval and when asked.
func (a *Announcer) Run(ctx context.Context) error {
	startup := []time.Duration{0, time.Second, 3 * time.Second}
	tick := time.NewTicker(a.cfg.Interval)
	defer tick.Stop()
	var last time.Time
	for {
		var wait <-chan time.Time
		if len(startup) > 0 {
			wait = time.After(startup[0])
			startup = startup[1:]
		}
		select {
		case <-ctx.Done():
			return nil
		case <-wait:
		case <-tick.C:
		case <-a.trigger:
			if d := minGap - time.Since(last); d > 0 {
				select {
				case <-ctx.Done():
					return nil
				case <-time.After(d):
				}
			}
		}
		last = time.Now()
		a.announce()
	}
}

// announce sends one announcement from each IPv4 address, or from any
// address if the host reported none.
func (a *Announcer) announce() {
	var pairWith identity.DeviceID
	if p := a.pairWith.Load(); p != nil {
		pairWith = *p
	} else if !a.cfg.Active() {
		return
	}
	var srcs []net.IP
	for _, ip := range a.cfg.Addresses() {
		if v4 := ip.To4(); v4 != nil && !v4.IsLoopback() && !v4.IsUnspecified() {
			srcs = append(srcs, v4)
		}
	}
	if len(srcs) == 0 {
		srcs = []net.IP{nil}
	}
	for _, src := range srcs {
		var ips [][]byte
		if src != nil {
			ips = [][]byte{src}
		}
		b, err := buildResponse(a.cfg.Self, a.cfg.Port, ips, pairWith)
		if err == nil {
			err = a.cfg.send(src, b)
		}
		if err != nil {
			a.cfg.Log.Debug("mDNS announcement", "from", src, "err", err)
		}
	}
}

// sendFrom sends b to the IPv4 mDNS group from src. With a source address
// and no interface set, Linux sends a multicast packet through the
// interface that has this address.
func sendFrom(src net.IP, b []byte) error {
	c, err := net.ListenUDP("udp4", &net.UDPAddr{IP: src})
	if err != nil {
		return err
	}
	defer c.Close()
	p := ipv4.NewPacketConn(c)
	p.SetMulticastTTL(255) // RFC 6762 §11
	p.SetMulticastLoopback(true)
	_, err = c.WriteTo(b, group4)
	return err
}
