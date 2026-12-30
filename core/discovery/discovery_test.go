package discovery

import (
	"context"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/net/dns/dnsmessage"

	"hlekkr/core/identity"
)

func newID(t testing.TB) identity.DeviceID {
	t.Helper()
	id, err := identity.Generate()
	if err != nil {
		t.Fatal(err)
	}
	return id.ID
}

func TestPacketRoundTrip(t *testing.T) {
	id := newID(t)
	q, err := buildQuery()
	if err != nil {
		t.Fatal(err)
	}
	p, err := parsePacket(q)
	if err != nil || !p.Query || len(p.Found) != 0 {
		t.Fatalf("query: %+v %v", p, err)
	}
	r, err := buildResponse(id, 22100, [][]byte{{192, 168, 1, 10}}, identity.DeviceID{})
	if err != nil {
		t.Fatal(err)
	}
	p, err = parsePacket(r)
	if err != nil || p.Query || len(p.Found) != 1 || p.Found[0].ID != id || p.Found[0].Port != 22100 ||
		p.Found[0].PairWith != (identity.DeviceID{}) {
		t.Fatalf("response: %+v %v", p, err)
	}
	// A device using a pairing payload says whose.
	creator := newID(t)
	r, err = buildResponse(id, 22100, nil, creator)
	if err != nil {
		t.Fatal(err)
	}
	if p, err = parsePacket(r); err != nil || len(p.Found) != 1 || p.Found[0].PairWith != creator {
		t.Fatalf("pairing response: %+v %v", p, err)
	}
}

func TestSpoofedInstanceIgnored(t *testing.T) {
	victim, other := newID(t), newID(t)
	// A TXT record claiming the victim's ID under another instance name.
	inst := dnsmessage.MustNewName(idLabel(other) + "." + serviceName.String())
	b := dnsmessage.NewBuilder(nil, dnsmessage.Header{Response: true})
	b.StartAnswers()
	b.SRVResource(dnsmessage.ResourceHeader{Name: inst, Class: dnsmessage.ClassINET}, dnsmessage.SRVResource{Port: 1, Target: dnsmessage.MustNewName("x.local.")})
	b.TXTResource(dnsmessage.ResourceHeader{Name: inst, Class: dnsmessage.ClassINET}, dnsmessage.TXTResource{TXT: []string{"id=" + idLabel(victim)}})
	pkt, _ := b.Finish()
	if p, err := parsePacket(pkt); err == nil && len(p.Found) > 0 {
		t.Fatalf("spoofed record accepted: %+v", p)
	}
}

func TestUnrelatedPacketIgnored(t *testing.T) {
	b := dnsmessage.NewBuilder(nil, dnsmessage.Header{Response: true})
	b.StartAnswers()
	b.AResource(dnsmessage.ResourceHeader{Name: dnsmessage.MustNewName("printer.local."), Class: dnsmessage.ClassINET}, dnsmessage.AResource{A: [4]byte{10, 0, 0, 1}})
	pkt, _ := b.Finish()
	if _, err := parsePacket(pkt); err == nil {
		t.Fatal("unrelated packet not ignored")
	}
}

func TestLocalAddresses(t *testing.T) {
	got := LocalAddresses([]string{"127.0.0.1:1", "0.0.0.0:22100"})
	if len(got) == 0 || got[0] == "" {
		t.Fatal("no address")
	}
	for _, a := range got {
		if strings.HasPrefix(a, "0.0.0.0") || strings.Contains(a, "[") {
			t.Fatalf("unexpected address %s in %v", a, got)
		}
	}
}

// TestTwoServices runs two services on the real network stack: they must
// find each other through multicast loopback.
func TestTwoServices(t *testing.T) {
	if len(multicastInterfaces()) == 0 {
		t.Skip("no multicast interface")
	}
	if err := Reachable(); err != nil {
		t.Skipf("the system lets no multicast out: %v", err)
	}
	a, b := newID(t), newID(t)
	var mu sync.Mutex
	found := map[identity.DeviceID]string{}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	errs := make(chan error, 2)
	for _, c := range []Config{
		{Self: a, Port: 1111, Found: func(id identity.DeviceID, addr string) {}},
		{Self: b, Port: 0, Found: func(id identity.DeviceID, addr string) {
			mu.Lock()
			found[id] = addr
			mu.Unlock()
		}},
	} {
		s := New(c)
		go func() { errs <- s.Run(ctx) }()
	}
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case err := <-errs:
			if err == ErrUnavailable {
				t.Skip("multicast sockets unavailable")
			}
		default:
		}
		mu.Lock()
		addr, ok := found[a]
		mu.Unlock()
		if ok {
			if !strings.HasSuffix(addr, ":1111") {
				t.Fatalf("address %s", addr)
			}
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatal("device not found within 10s")
}

// TestQueryOnAnotherNetwork: a device that is on another network since the last
// round asks for the others there, without waiting for the next round.
func TestQueryOnAnotherNetwork(t *testing.T) {
	s := New(Config{Self: newID(t), Interval: time.Hour})
	listed := make(chan struct{}, 10)
	s.interfaces = func() []net.Interface {
		listed <- struct{}{}
		return nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	ended := make(chan error, 1)
	go func() { ended <- s.Run(ctx) }()
	for range 3 { // the rounds of the start
		select {
		case <-listed:
		case err := <-ended:
			t.Skip("multicast sockets unavailable: ", err)
		case <-time.After(30 * time.Second):
			t.Fatal("the interfaces are not listed for each round")
		}
	}
	s.Query()
	select {
	case <-listed:
	case <-time.After(30 * time.Second):
		t.Error("the query goes to the interfaces of the start")
	}
	cancel()
	<-ended
}

func FuzzParsePacket(f *testing.F) {
	id, _ := identity.Generate()
	q, _ := buildQuery()
	r, _ := buildResponse(id.ID, 22100, [][]byte{{10, 0, 0, 1}, make([]byte, 16)}, identity.DeviceID{})
	f.Add(q)
	f.Add(r)
	f.Fuzz(func(t *testing.T, b []byte) {
		parsePacket(b)
	})
}
