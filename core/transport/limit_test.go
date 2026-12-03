package transport

import (
	"fmt"
	"net"
	"testing"
	"time"
)

func tcp(s string) net.Addr {
	a, err := net.ResolveTCPAddr("tcp", s)
	if err != nil {
		panic(err)
	}
	return a
}

func TestSourceOf(t *testing.T) {
	for _, c := range []struct{ a, want string }{
		{"192.0.2.7:1234", "192.0.2.7/32"},
		{"[::ffff:192.0.2.7]:1", "192.0.2.7/32"},
		{"[2001:db8:1:2:aaaa::1]:22100", "2001:db8:1:2::/64"},
		{"[2001:db8:1:2:bbbb::9]:5", "2001:db8:1:2::/64"},
	} {
		if got := SourceOf(tcp(c.a)).String(); got != c.want {
			t.Errorf("%s: %s, want %s", c.a, got, c.want)
		}
	}
}

func TestLimiterCreditAndConcurrency(t *testing.T) {
	now := time.Unix(1000, 0)
	l := &Limiter{Burst: 3, Every: 2 * time.Second, PerSource: 2, Total: 3, Now: func() time.Time { return now }}
	a := tcp("192.0.2.1:1")
	r1, ok1 := l.Allow(a)
	r2, ok2 := l.Allow(a)
	if !ok1 || !ok2 {
		t.Fatal("first two refused")
	}
	if _, ok := l.Allow(a); ok {
		t.Fatal("third simultaneous handshake from one source allowed")
	}
	r1()
	r1() // release is idempotent
	r3, ok := l.Allow(a)
	if !ok {
		t.Fatal("refused after a release")
	}
	r2()
	r3()
	// Credit spent: three connections in a row, none renewed yet.
	if _, ok := l.Allow(a); ok {
		t.Fatal("credit not enforced")
	}
	now = now.Add(2 * time.Second)
	r, ok := l.Allow(a)
	if !ok {
		t.Fatal("credit not renewed")
	}
	r()
	// Another address of the same /64 shares the credit; another /64 not.
	b1, b2, c := tcp("[2001:db8::1]:1"), tcp("[2001:db8::2]:1"), tcp("[2001:db8:0:1::1]:1")
	for range 3 {
		r, ok := l.Allow(b1)
		if !ok {
			t.Fatal("b1 refused")
		}
		r()
	}
	if _, ok := l.Allow(b2); ok {
		t.Fatal("same /64 has its own credit")
	}
	rc, ok := l.Allow(c)
	if !ok {
		t.Fatal("another /64 refused")
	}
	// Total cap.
	x, _ := l.Allow(tcp("198.51.100.1:1"))
	y, _ := l.Allow(tcp("198.51.100.2:1"))
	if _, ok := l.Allow(tcp("198.51.100.3:1")); ok {
		t.Fatal("total cap not enforced")
	}
	rc()
	x()
	y()
}

func TestLimiterMemoryBounded(t *testing.T) {
	now := time.Unix(1000, 0)
	l := &Limiter{Burst: 10, Every: time.Second, PerSource: 4, Total: 1 << 30, Now: func() time.Time { return now }}
	for i := range 3 * maxSources {
		r, ok := l.Allow(tcp(fmt.Sprintf("[2001:db8:%x:%x::1]:1", i>>16, i&0xffff)))
		if !ok {
			t.Fatalf("source %d refused", i)
		}
		r()
	}
	if n := l.Sources(); n > maxSources {
		t.Fatalf("%d sources remembered", n)
	}
}
