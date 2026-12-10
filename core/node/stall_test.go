package node

import (
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"hlekkr/core/engine"
)

// TestLargeFileAfterIdleNotStalled: a large file announced after a long time
// with nothing to receive is not reported stalled while its blocks arrive.
// Seen on 2026-12-10: 1.5 GiB announced 15 minutes after the last pull, and
// the receiver said "stalled" to the whole group until the file was
// complete, less than a minute later.
func TestLargeFileAfterIdleNotStalled(t *testing.T) {
	var ahead atomic.Int64 // what the receiver's clock is ahead by
	now := func() time.Time { return time.Now().Add(time.Duration(ahead.Load())) }
	a := newTestNode(t, "alpha")
	b := newTestNodeWith(t, "beta", func(o *Options) { o.Now = now })
	link(t, a, b)
	waitFor(t, "connection", 10*time.Second, func() bool { return a.Model().Connected(b.ID()) && b.Model().Connected(a.ID()) })
	must(t, os.WriteFile(filepath.Join(a.folder, "small.txt"), []byte("small"), 0o644))
	waitFor(t, "the small file on beta", 20*time.Second, func() bool {
		return readFile(filepath.Join(b.folder, "small.txt")) == "small"
	})

	// The file that arrived makes beta scan and pull once more, half a
	// second later: a pull that finds nothing to do just before the large
	// file would hide what is tested here. Then hours pass with nothing to
	// receive; a pull that ends after the clock moved counts at the new
	// time, so the clock moves again until the last progress is an hour old.
	waitFor(t, "beta at rest", 20*time.Second, func() bool {
		st, err := b.Folder("f")
		return err == nil && st.State == engine.StateIdle && now().Sub(st.LastPull) > time.Second
	})
	waitFor(t, "an hour with nothing to receive", 20*time.Second, func() bool {
		st, err := b.Folder("f")
		if err == nil && now().Sub(st.LastProgress) >= time.Hour {
			return true
		}
		ahead.Add(int64(time.Hour))
		return false
	})

	var seen atomic.Pointer[string]
	stop, stopped := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(stopped)
		for {
			for _, p := range b.Status().Problems {
				if p.Kind == "stalled" {
					seen.Store(&p.Message)
					return
				}
			}
			select {
			case <-stop:
				return
			case <-time.After(2 * time.Millisecond):
			}
		}
	}()
	t.Cleanup(func() {
		close(stop)
		<-stopped
	})
	large := randomBytes(64 << 20)
	must(t, os.WriteFile(filepath.Join(a.folder, "large.bin"), large, 0o644))
	waitFor(t, "the large file on beta", 60*time.Second, func() bool {
		st, err := os.Stat(filepath.Join(b.folder, "large.bin"))
		return err == nil && st.Size() == int64(len(large))
	})
	if msg := seen.Load(); msg != nil {
		t.Fatalf("stalled while the file arrived: %s", *msg)
	}
}
