package tui

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"
)

// deadlines notes how long each request may take.
type deadlines struct {
	*fakeAPI
	left map[string]time.Duration
	late string // the request that takes too long
}

func (d deadlines) Do(ctx context.Context, method, path string, body, out any) error {
	if end, ok := ctx.Deadline(); ok {
		d.left[method+" "+path] = time.Until(end)
	}
	if d.late == method+" "+path {
		return fmt.Errorf("the client: %w", context.DeadlineExceeded)
	}
	return d.fakeAPI.Do(ctx, method, path, body, out)
}

// TestAdoptionTakesItsTime: the daemon gives itself a minute to reach the
// device. The interface does not give up before it has the answer, which says
// what is wrong.
func TestAdoptionTakesItsTime(t *testing.T) {
	d := deadlines{fakeAPI: fixture(), left: map[string]time.Duration{}}
	a := New(d, func() time.Time { return t0 })
	a.Refresh()
	goTo(t, a, entAddDevice, "")
	press(a, KeyEnter, KeyDown, KeyEnter, KeyEnter, KeyEnter, joinPrefix+"id=x&token=y", KeyEnter)
	if left := d.left["POST /pairing/adopt"]; left < 70*time.Second {
		t.Errorf("gives up after %v", left)
	}
	if left := d.left["GET /status"]; left <= 0 || left > 20*time.Second {
		t.Errorf("waits %v for the state", left)
	}
}

// TestLateDaemonIsNotAbsent: a daemon that takes too long is there. Whoever
// reads that it is not looks for the fault in the wrong place.
func TestLateDaemonIsNotAbsent(t *testing.T) {
	d := deadlines{fakeAPI: fixture(), left: map[string]time.Duration{}, late: "POST /folders/docs-a1b2c/rescan"}
	a := New(d, func() time.Time { return t0 })
	a.Refresh()
	goTo(t, a, entFolder, "docs-a1b2c")
	press(a, "r")
	if !strings.Contains(a.err, "pas répondu à temps") {
		t.Errorf("request: %q", a.err)
	}
	screen := func(d deadlines) string {
		a := New(d, func() time.Time { return t0 })
		a.Refresh()
		return csi.ReplaceAllString(a.Frame(100, 24), "")
	}
	const absent, start = "injoignable", "démarrer"
	d.late = "GET /status"
	if s := screen(d); !strings.Contains(s, "pas répondu à temps") || strings.Contains(s, absent) || strings.Contains(s, start) {
		t.Errorf("a late daemon:\n%s", s)
	}
	d.late, d.down = "", true
	if s := screen(d); strings.Contains(s, "à temps") || !strings.Contains(s, absent) || !strings.Contains(s, start) {
		t.Errorf("no daemon:\n%s", s)
	}
}
