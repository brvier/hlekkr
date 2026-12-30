package mobile

import (
	"context"
	"encoding/json"
	"fmt"
	"sync/atomic"
	"time"

	"hlekkr/core/engine"
	"hlekkr/core/identity"
	"hlekkr/core/node"
)

// Sync is one background synchronization (WorkManager). Several may run at
// once, each with its own end.
type Sync struct {
	c        *Core
	ctx      context.Context // done once stopped
	cancel   context.CancelFunc
	transfer atomic.Bool
}

// NewSync prepares a background synchronization; Run does it.
func (c *Core) NewSync() *Sync {
	s := &Sync{c: c}
	s.ctx, s.cancel = context.WithCancel(context.Background())
	return s
}

// Stop ends Run within an instant: Android takes back the time it gave. What
// remains goes on as long as Android lets the core run.
func (s *Sync) Stop() { s.cancel() }

// Transferring reports whether files are to be received from connected
// devices or sent to them, and may move (the app then shows its
// notification).
func (s *Sync) Transferring() bool { return s.transfer.Load() }

type syncResult struct {
	Done      bool   `json:"done"`
	Reason    string `json:"reason,omitempty"`
	Connected int    `json:"connected"`
	Seconds   int    `json:"seconds"`
}

// connectGrace is how long a synchronization waits for devices not reached
// yet; idleExit, how long it waits once nothing moves, and stillExit when the
// one before already gave up on the same state (variables for tests).
var (
	connectGrace = 15 * time.Second
	idleExit     = 60 * time.Second
	stillExit    = 10 * time.Second
)

// Run dials every device, rescans every folder, and waits until what can be
// exchanged with the devices reached is settled, until nothing moves for
// idleExit, until it is stopped or until the timeout. It returns {"done",
// "reason", "connected", "seconds"}.
func (s *Sync) Run(timeoutSeconds int) string {
	defer s.cancel()
	defer s.transfer.Store(false)
	c, start := s.c, time.Now()
	deadline := start.Add(time.Duration(timeoutSeconds) * time.Second)
	for _, f := range c.n.Folders() {
		if f.Type != engine.Vault.String() {
			c.n.Rescan(f.ID)
		}
	}
	// Devices are dialed, and those thought connected checked, in parallel.
	checked := make(chan struct{})
	go func() {
		defer close(checked)
		c.n.Reconnect()
	}()
	var connectBy time.Time // zero as long as the check goes on
	res := syncResult{}
	settledOnce, transferOnce := false, false
	activity, moved := c.n.Model().Activity(), start
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
loop:
	for {
		now := time.Now()
		if connectBy.IsZero() {
			select {
			case <-checked:
				// Give those not reached yet a moment.
				connectBy = now.Add(connectGrace)
			default:
			}
		}
		res.Connected = c.connected()
		ex := node.Exchange{Reason: "scanning"}
		if c.scannedSince(start) {
			ex = c.n.Exchanged()
		}
		// Nothing changed since the last one gave up: what is left is not
		// known to move, until it does.
		still := c.still()
		// Twice in a row: a change may just have been scanned, and what has
		// just been tried may be refused at once.
		s.transfer.Store(ex.Transfer && transferOnce && !still)
		transferOnce = ex.Transfer
		if ex.Done && (connectBy.IsZero() || c.unreached() > 0 && now.Before(connectBy)) {
			ex = node.Exchange{Reason: "connecting"}
		}
		res.Done = ex.Done && settledOnce
		settledOnce = ex.Done
		res.Reason = ex.Reason
		if a := c.n.Model().Activity(); a != activity || ex.Reason == "scanning" {
			activity, moved = a, now
		}
		if res.Done || now.After(deadline) {
			break
		}
		// Connected, scanned, and nothing exchanged for a while: what is
		// left will not move now (a device that refuses a file, a file
		// being written). The next run tries again.
		idle := idleExit
		if still {
			idle = stillExit
		}
		if !connectBy.IsZero() && now.After(connectBy) && now.Sub(moved) > idle {
			res.Reason = "no progress: " + res.Reason
			c.gaveUp.Store(c.state())
			break
		}
		select {
		case <-tick.C:
		case <-s.ctx.Done():
			res.Reason = "stopped: " + res.Reason
			break loop
		}
	}
	if res.Done {
		c.gaveUp.Store(nil)
	}
	res.Seconds = int(time.Since(start).Seconds())
	b, _ := json.Marshal(res)
	return string(b)
}

// SyncDue reports whether files wait that can move, so that a background
// synchronization is worth starting ("stay connected", D46): not those the
// last one gave up on, as long as nothing has changed since.
func (c *Core) SyncDue() bool {
	if !c.n.Exchanged().Transfer {
		return false
	}
	last := c.gaveUp.Load()
	return last == nil || *c.state() != *last
}

// exchangeState is what a synchronization depends on: with the same one,
// another synchronization goes no further.
type exchangeState struct {
	activity uint64
	network  string
	folders  string // this device's own changes and settings
	devices  string // those connected
	since    string // when they connected
}

func (c *Core) state() *exchangeState {
	st := &exchangeState{activity: c.n.Model().Activity(), network: c.n.Network()}
	for _, f := range c.n.Folders() {
		st.folders += fmt.Sprintln(f.ID, f.Sequence, f.Paused, f.WaitingNetwork, f.SizeLimit)
	}
	for _, d := range c.n.Devices() {
		if d.Connected {
			st.devices += fmt.Sprintln(d.ID)
			st.since += fmt.Sprintln(d.Since.UnixNano())
		}
	}
	return st
}

// still reports whether the state is the one the last synchronization gave up
// on, with nothing under way. A device that only connected again changes
// nothing by itself: what it can now give or take shows as soon as it moves.
func (c *Core) still() bool {
	last := c.gaveUp.Load()
	if last == nil || c.n.Model().Announcing() {
		return false
	}
	now := c.state()
	now.since = last.since
	return *now == *last
}

// unreached counts the devices sharing an active folder that are not
// connected.
func (c *Core) unreached() int {
	missing := map[string]bool{}
	for _, f := range c.n.Folders() {
		if f.Paused || f.WaitingNetwork {
			continue
		}
		for _, d := range f.Devices {
			if id, err := identity.ParseDeviceID(d); err == nil && !c.n.Model().Connected(id) {
				missing[d] = true
			}
		}
	}
	return len(missing)
}

func (c *Core) connected() int {
	n := 0
	for _, d := range c.n.Model().Devices() {
		if c.n.Model().Connected(d.ID) {
			n++
		}
	}
	return n
}

// recheck is how long a folder in error has to look again at its storage once
// a scan is asked; until then, it only shows how it was before.
const recheck = 2 * time.Second

// scannedSince reports whether every folder that scans has finished a scan
// started after t.
func (c *Core) scannedSince(t time.Time) bool {
	for _, f := range c.n.Folders() {
		if f.Type == engine.Vault.String() || f.Paused {
			continue
		}
		if f.State == engine.StateError {
			if time.Since(t) < recheck {
				return false
			}
			continue
		}
		if f.LastScan.Before(t) || f.State == engine.StateScanning {
			return false
		}
	}
	return true
}
