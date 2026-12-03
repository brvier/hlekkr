package transport

import (
	"net"
	"net/netip"
	"sync"
	"time"
)

// Limiter bounds the handshakes a listener performs (docs/CRYPTO.md §2):
// a credit of connections per source, renewed over time, a cap on
// simultaneous handshakes per source and a cap overall. A source is an IPv4
// address or an IPv6 /64, the smallest block a home connection gets.
type Limiter struct {
	// Burst is the credit of a new source; Every renews one connection.
	Burst int
	Every time.Duration
	// PerSource and Total cap simultaneous handshakes.
	PerSource, Total int
	// Now is the clock (tests).
	Now func() time.Time

	mu      sync.Mutex
	active  int
	sources map[netip.Prefix]*bucket
}

type bucket struct {
	tokens float64
	last   time.Time
	active int
}

// maxSources bounds the memory a flood of addresses can take.
const maxSources = 4096

// NewLimiter returns a limiter with the defaults of docs/CRYPTO.md §2.
func NewLimiter() *Limiter {
	return &Limiter{Burst: 10, Every: 2 * time.Second, PerSource: 4, Total: 128}
}

// SourceOf maps an address to its source block.
func SourceOf(addr net.Addr) netip.Prefix {
	ap, err := netip.ParseAddrPort(addr.String())
	if err != nil {
		return netip.Prefix{}
	}
	ip := ap.Addr().Unmap()
	if ip.Is4() {
		return netip.PrefixFrom(ip, 32)
	}
	p, _ := ip.Prefix(64)
	return p
}

// Allow reserves a handshake for a connection from addr. When it returns
// true, release must be called once the handshake is over.
func (l *Limiter) Allow(addr net.Addr) (release func(), ok bool) {
	src := SourceOf(addr)
	now := time.Now()
	if l.Now != nil {
		now = l.Now()
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.sources == nil {
		l.sources = map[netip.Prefix]*bucket{}
	}
	b := l.sources[src]
	if b == nil {
		if len(l.sources) >= maxSources {
			l.forgetIdle(now)
		}
		b = &bucket{tokens: float64(l.Burst), last: now}
		l.sources[src] = b
	}
	l.refill(b, now)
	if l.active >= l.Total || b.active >= l.PerSource || b.tokens < 1 {
		return nil, false
	}
	b.tokens--
	b.active++
	l.active++
	var once sync.Once
	return func() {
		once.Do(func() {
			l.mu.Lock()
			b.active--
			l.active--
			l.mu.Unlock()
		})
	}, true
}

func (l *Limiter) refill(b *bucket, now time.Time) {
	if l.Every <= 0 {
		b.tokens = float64(l.Burst)
		return
	}
	if d := now.Sub(b.last); d > 0 {
		b.tokens = min(float64(l.Burst), b.tokens+float64(d)/float64(l.Every))
	}
	b.last = now
}

// forgetIdle makes room: first sources whose credit is full (forgetting
// them changes nothing), then any source without a handshake in progress. A
// flood from many addresses then gets fresh credit, but the cap on
// simultaneous handshakes still bounds the work.
func (l *Limiter) forgetIdle(now time.Time) {
	for p, b := range l.sources {
		l.refill(b, now)
		if b.active == 0 && b.tokens >= float64(l.Burst) {
			delete(l.sources, p)
		}
	}
	for p, b := range l.sources {
		if len(l.sources) < maxSources/2 {
			return
		}
		if b.active == 0 {
			delete(l.sources, p)
		}
	}
}

// Sources is the number of sources remembered (tests).
func (l *Limiter) Sources() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.sources)
}
