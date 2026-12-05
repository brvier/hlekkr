package discovery

import (
	"context"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"hlekkr/core/identity"
)

// TestAnnouncer checks a phone's announcements: one per IPv4 address, none
// while inactive except during a pairing, which names the creator.
func TestAnnouncer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		self, creator := newID(t), newID(t)
		type packet struct {
			src string
			a   announcement
		}
		var mu sync.Mutex
		var sent []packet
		take := func() []packet {
			synctest.Wait()
			mu.Lock()
			defer mu.Unlock()
			out := sent
			sent = nil
			return out
		}
		var active atomic.Bool
		a := NewAnnouncer(AnnouncerConfig{Self: self, Port: 22100, Interval: time.Hour, Active: active.Load,
			Addresses: func() []net.IP {
				return []net.IP{net.ParseIP("192.168.1.23"), net.ParseIP("fe80::1"), net.ParseIP("127.0.0.1")}
			},
			send: func(src net.IP, b []byte) error {
				p, err := parsePacket(b)
				if err != nil || len(p.Found) != 1 {
					t.Errorf("unreadable announcement: %v %+v", err, p)
					return nil
				}
				mu.Lock()
				sent = append(sent, packet{src.String(), p.Found[0]})
				mu.Unlock()
				return nil
			}})
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() {
			a.Run(ctx)
			close(done)
		}()
		defer func() {
			cancel()
			<-done
		}()

		time.Sleep(5 * time.Second)
		if got := take(); len(got) != 0 {
			t.Fatalf("inactive, yet announced: %+v", got)
		}

		a.SetPairing(creator)
		time.Sleep(2 * time.Second)
		got := take()
		if len(got) != 1 || got[0].src != "192.168.1.23" || got[0].a.ID != self || got[0].a.Port != 22100 || got[0].a.PairWith != creator {
			t.Fatalf("pairing announcement: %+v", got)
		}

		a.SetPairing(identity.DeviceID{})
		active.Store(true)
		a.Query()
		time.Sleep(2 * time.Second)
		if got := take(); len(got) != 1 || got[0].a.PairWith != (identity.DeviceID{}) {
			t.Fatalf("announcement: %+v", got)
		}

		time.Sleep(time.Hour)
		if got := take(); len(got) != 1 {
			t.Fatalf("periodic announcement: %+v", got)
		}
	})
}
