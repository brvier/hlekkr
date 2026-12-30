package node

import (
	"net"
	"slices"
	"testing"
	"time"

	"hlekkr/core/config"
)

// TestFreePort: a phone whose port is taken, by its own copy in a work
// profile, starts all the same and is reached on another port; the
// configured one is used when it is free.
func TestFreePort(t *testing.T) {
	other, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	taken := other.Addr().String()
	phone := func(addr string) *tnode {
		return newCustomNode(t, "phone", func(c *config.Config) { c.Device.Listen = []string{addr} },
			func(o *Options) { o.FreePort = true })
	}
	first := phone(taken)
	if got := first.ListenAddrs(); len(got) != 1 || got[0] == taken {
		t.Fatalf("listening on %v while %s is taken", got, taken)
	}
	other.Close()
	second := phone(taken)
	if got := second.ListenAddrs(); !slices.Equal(got, []string{taken}) {
		t.Fatalf("listening on %v, not on %s", got, taken)
	}
	link(t, first, second)
	waitFor(t, "the two connected", 20*time.Second, func() bool {
		return first.Model().Connected(second.ID()) && second.Model().Connected(first.ID())
	})
}
