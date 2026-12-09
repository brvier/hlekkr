package discovery

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/net/ipv4"
	"golang.org/x/net/ipv6"

	"hlekkr/core/identity"
)

var (
	group4 = &net.UDPAddr{IP: net.IPv4(224, 0, 0, 251), Port: 5353}
	group6 = &net.UDPAddr{IP: net.ParseIP("ff02::fb"), Port: 5353}
)

// Config configures the discovery service.
type Config struct {
	Self identity.DeviceID
	// Port is the listening port to announce; 0 only browses.
	Port int
	// Found is called for every announcement by another device, with an
	// address to dial. It must not block.
	Found func(id identity.DeviceID, addr string)
	// PairingFound is also called when that device says it is using a
	// pairing payload made by this one (docs/PROTOCOL.md). Must not block.
	PairingFound func(id identity.DeviceID, addr string)
	Log          *slog.Logger
	// Interval between periodic queries and announcements (default 1 min).
	Interval time.Duration
}

// Service announces this device and finds the others.
type Service struct {
	cfg     Config
	trigger chan struct{}
	// pairWith: the device whose pairing payload this one is using.
	pairWith atomic.Pointer[identity.DeviceID]
}

// New returns a service; nothing runs before Run.
func New(cfg Config) *Service {
	if cfg.Log == nil {
		cfg.Log = slog.New(slog.DiscardHandler)
	}
	if cfg.Interval == 0 {
		cfg.Interval = time.Minute
	}
	if cfg.Found == nil {
		cfg.Found = func(identity.DeviceID, string) {}
	}
	if cfg.PairingFound == nil {
		cfg.PairingFound = func(identity.DeviceID, string) {}
	}
	return &Service{cfg: cfg, trigger: make(chan struct{}, 1)}
}

// Query asks the network for devices as soon as possible.
func (s *Service) Query() {
	select {
	case s.trigger <- struct{}{}:
	default:
	}
}

// SetPairing makes the announcements say that this device is using a
// pairing payload made by id, so that its creator dials back, and starts a
// round now. The zero ID ends it.
func (s *Service) SetPairing(id identity.DeviceID) {
	if id == (identity.DeviceID{}) {
		s.pairWith.Store(nil)
		return
	}
	s.pairWith.Store(&id)
	s.Query()
}

// link is one multicast socket (IPv4 or IPv6).
type link interface {
	join(ifi *net.Interface)
	read(buf []byte) (n int, src *net.UDPAddr, ifIndex int, err error)
	send(b []byte, ifi *net.Interface) error
	close() error
}

type link4 struct {
	pc *ipv4.PacketConn
	mu sync.Mutex
}

func (l *link4) join(ifi *net.Interface) { l.pc.JoinGroup(ifi, group4) }
func (l *link4) read(buf []byte) (int, *net.UDPAddr, int, error) {
	n, cm, src, err := l.pc.ReadFrom(buf)
	ua, _ := src.(*net.UDPAddr)
	idx := 0
	if cm != nil {
		idx = cm.IfIndex
	}
	return n, ua, idx, err
}
func (l *link4) send(b []byte, ifi *net.Interface) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if err := l.pc.SetMulticastInterface(ifi); err != nil {
		return err
	}
	_, err := l.pc.WriteTo(b, nil, group4)
	return err
}
func (l *link4) close() error { return l.pc.Close() }

type link6 struct {
	pc *ipv6.PacketConn
	mu sync.Mutex
}

func (l *link6) join(ifi *net.Interface) { l.pc.JoinGroup(ifi, group6) }
func (l *link6) read(buf []byte) (int, *net.UDPAddr, int, error) {
	n, cm, src, err := l.pc.ReadFrom(buf)
	ua, _ := src.(*net.UDPAddr)
	idx := 0
	if cm != nil {
		idx = cm.IfIndex
	}
	return n, ua, idx, err
}
func (l *link6) send(b []byte, ifi *net.Interface) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if err := l.pc.SetMulticastInterface(ifi); err != nil {
		return err
	}
	_, err := l.pc.WriteTo(b, nil, group6)
	return err
}
func (l *link6) close() error { return l.pc.Close() }

// openLinks opens one socket per address family on the mDNS port. Groups
// are joined per interface (Run): net.ListenMulticastUDP would also join on
// the default interface, which fails on a host without a default route.
func openLinks() []link {
	var links []link
	if c, err := net.ListenPacket("udp4", group4.String()); err == nil {
		pc := ipv4.NewPacketConn(c)
		pc.SetControlMessage(ipv4.FlagInterface, true)
		pc.SetMulticastLoopback(true)
		pc.SetMulticastTTL(255)
		links = append(links, &link4{pc: pc})
	}
	if c, err := net.ListenPacket("udp6", group6.String()); err == nil {
		pc := ipv6.NewPacketConn(c)
		pc.SetControlMessage(ipv6.FlagInterface, true)
		pc.SetMulticastLoopback(true)
		pc.SetMulticastHopLimit(255)
		links = append(links, &link6{pc: pc})
	}
	return links
}

func multicastInterfaces() []net.Interface {
	var out []net.Interface
	for _, ifi := range usableInterfaces() {
		if ifi.Flags&net.FlagMulticast != 0 {
			out = append(out, ifi)
		}
	}
	return out
}

// ErrUnavailable means no multicast socket could be opened.
var ErrUnavailable = errors.New("discovery: no multicast socket")

// Reachable tells whether the system lets a packet out to the mDNS group:
// nil once an interface took a query, the last error otherwise. macOS
// refuses, with "no route to host", a program that the person at the screen
// has not allowed on the local network; root is not asked.
func Reachable() error {
	links := openLinks()
	if len(links) == 0 {
		return ErrUnavailable
	}
	defer func() {
		for _, l := range links {
			l.close()
		}
	}()
	query, _ := buildQuery()
	last := errors.New("discovery: no multicast interface")
	for _, l := range links {
		for _, ifi := range multicastInterfaces() {
			err := l.send(query, &ifi)
			if err == nil {
				return nil
			}
			last = err
		}
	}
	return last
}

// Run serves until ctx ends.
func (s *Service) Run(ctx context.Context) error {
	links := openLinks()
	if len(links) == 0 {
		return ErrUnavailable
	}
	defer func() {
		for _, l := range links {
			l.close()
		}
	}()
	ifaces := func() []net.Interface {
		ifs := multicastInterfaces()
		for _, l := range links {
			for i := range ifs {
				l.join(&ifs[i])
			}
		}
		return ifs
	}
	ifs := ifaces()

	var wg sync.WaitGroup
	var lastAnswer sync.Map // interface index -> time.Time
	for _, l := range links {
		wg.Add(1)
		go func() {
			defer wg.Done()
			buf := make([]byte, maxPacket)
			for {
				n, src, idx, err := l.read(buf)
				if err != nil {
					if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
						return
					}
					continue
				}
				p, err := parsePacket(buf[:n])
				if err != nil {
					continue
				}
				if p.Query && s.cfg.Port > 0 {
					if t, ok := lastAnswer.Load(idx); !ok || time.Since(t.(time.Time)) > time.Second {
						lastAnswer.Store(idx, time.Now())
						if ifi, err := net.InterfaceByIndex(idx); err == nil {
							s.announce(l, ifi)
						}
					}
				}
				if src == nil {
					continue
				}
				for _, a := range p.Found {
					if a.ID == s.cfg.Self {
						continue
					}
					host := src.IP.String()
					if src.Zone != "" {
						host += "%" + src.Zone
					}
					addr := net.JoinHostPort(host, strconv.Itoa(a.Port))
					s.cfg.Found(a.ID, addr)
					if a.PairWith == s.cfg.Self {
						s.cfg.PairingFound(a.ID, addr)
					}
				}
			}
		}()
	}

	query, _ := buildQuery()
	refused := false
	round := func() {
		sent := false
		var failure error
		for _, l := range links {
			for i := range ifs {
				if err := l.send(query, &ifs[i]); err != nil {
					failure = err
				} else {
					sent = true
				}
				if s.cfg.Port > 0 {
					s.announce(l, &ifs[i])
				}
			}
		}
		// Said once, when it starts: on macOS it lasts until the daemon is
		// allowed on the local network (Reachable).
		switch {
		case sent:
			refused = false
		case failure != nil && !refused:
			refused = true
			s.cfg.Log.Warn("discovery: the system lets nothing out to the local network", "err", failure)
		}
	}
	// RFC 6762 §8.3: announce at start, then again a little later.
	startup := []time.Duration{0, time.Second, 3 * time.Second}
	tick := time.NewTicker(s.cfg.Interval)
	defer tick.Stop()
	for {
		var wait <-chan time.Time
		if len(startup) > 0 {
			wait = time.After(startup[0])
			startup = startup[1:]
		}
		select {
		case <-ctx.Done():
			for _, l := range links {
				l.close()
			}
			wg.Wait()
			return nil
		case <-wait:
			round()
		case <-tick.C:
			ifs = ifaces()
			round()
		case <-s.trigger:
			round()
		}
	}
}

func (s *Service) announce(l link, ifi *net.Interface) {
	var ips [][]byte
	for _, ip := range interfaceIPs(*ifi) {
		if v4 := ip.To4(); v4 != nil {
			ips = append(ips, v4)
		} else {
			ips = append(ips, ip.To16())
		}
	}
	var pairWith identity.DeviceID
	if p := s.pairWith.Load(); p != nil {
		pairWith = *p
	}
	b, err := buildResponse(s.cfg.Self, s.cfg.Port, ips, pairWith)
	if err != nil {
		s.cfg.Log.Debug("mDNS response", "err", err)
		return
	}
	l.send(b, ifi)
}
