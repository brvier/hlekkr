package node

import (
	"errors"
	"fmt"
	"net"
	"sync"
	"time"

	"hlekkr/core/config"
	"hlekkr/core/model"
)

// Mobile data (SPEC.md §10): on a metered network, a phone counts the bytes
// it exchanges (TLS records and TCP payload as the connection sees them,
// both ways) per calendar month, local time. Past the monthly cap, every
// folder is held as on a Wi-Fi only policy until the next month or an
// unmetered network. The count is saved with the node's state.

// MobileData is what the status reports about mobile data.
type MobileData struct {
	Month      string `json:"month"` // "2006-01"
	Used       int64  `json:"used"`
	Cap        int64  `json:"cap,omitempty"`
	CapReached bool   `json:"capReached,omitempty"`
}

// monthlyUse is what a month used, as the state of the node keeps it.
type monthlyUse struct {
	Month string `json:"month"` // "2006-01"
	Used  int64  `json:"used"`
	// Before is what was used in the month before it. A version up to 0.14.4
	// does not have it.
	Before int64 `json:"before,omitempty"`
}

func monthOf(t time.Time) string { return localTime(t).Format("2006-01") }

// at returns the use of the month it is now. A month that goes back was not
// over, whether the time zone changed or the clock was ahead: it has what was
// counted before it was left, and since.
func (u monthlyUse) at(now time.Time) monthlyUse {
	switch m := monthOf(now); {
	case m > u.Month:
		return monthlyUse{Month: m, Before: u.Used}
	case m < u.Month:
		return monthlyUse{Month: m, Used: u.Before + u.Used}
	}
	return u
}

type mobileData struct {
	mu    sync.Mutex
	use   monthlyUse // when bytes were last counted
	dirty bool
}

// add counts k bytes; it returns the month's total.
func (d *mobileData) add(k int64, now time.Time) int64 {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.use = d.use.at(now)
	d.use.Used += k
	d.dirty = true
	return d.use.Used
}

// get returns the month's total (0 after a change of month).
func (d *mobileData) get(now time.Time) (string, int64) {
	d.mu.Lock()
	defer d.mu.Unlock()
	u := d.use.at(now)
	return u.Month, u.Used
}

// meteredConn counts what goes through a connection while the network is
// metered.
type meteredConn struct {
	net.Conn
	n *Node
}

func (c meteredConn) Read(b []byte) (int, error) {
	k, err := c.Conn.Read(b)
	c.n.countMobile(k)
	return k, err
}

func (c meteredConn) Write(b []byte) (int, error) {
	k, err := c.Conn.Write(b)
	c.n.countMobile(k)
	return k, err
}

func (n *Node) countMobile(k int) {
	if k <= 0 || !n.metered.Load() {
		return
	}
	used := n.mobile.add(int64(k), n.now())
	if limit := n.mobileCap.Load(); limit > 0 && used >= limit && used-int64(k) < limit {
		n.log.Warn("monthly mobile data cap reached", "used", used, "cap", limit)
		go n.applyNetwork()
	}
}

// MobileData reports the month's use of mobile data.
func (n *Node) MobileData() MobileData {
	month, used := n.mobile.get(n.now())
	limit := n.mobileCap.Load()
	return MobileData{Month: month, Used: used, Cap: limit, CapReached: limit > 0 && used >= limit}
}

// SetMobileDataCap sets the monthly cap of mobile data, in bytes (0: none).
func (n *Node) SetMobileDataCap(limit int64) error {
	if limit < 0 {
		return errors.New("the cap must not be negative")
	}
	n.cfgMu.Lock()
	_, err := n.updateConfig(func(c *config.Config) error {
		if c.Device.MobileDataCap == limit {
			return errNoChange
		}
		c.Device.MobileDataCap = limit
		return nil
	})
	n.cfgMu.Unlock()
	if errors.Is(err, errNoChange) {
		return nil
	}
	if err != nil {
		return err
	}
	n.mobileCap.Store(limit)
	n.applyNetwork()
	n.publish(model.Event{Type: "mobile-data-cap", Message: fmt.Sprint(limit)})
	return nil
}

// mobileLoop saves the count and notices a new month (the cap lifts).
func (n *Node) mobileLoop() {
	defer n.wg.Done()
	t := time.NewTicker(30 * time.Second)
	defer t.Stop()
	capped := n.MobileData().CapReached
	for {
		select {
		case <-n.ctx.Done():
			return
		case <-t.C:
			n.mobile.mu.Lock()
			dirty := n.mobile.dirty
			n.mobile.dirty = false
			n.mobile.mu.Unlock()
			if dirty {
				n.saveState()
			}
			if now := n.MobileData().CapReached; now != capped {
				capped = now
				n.applyNetwork()
			}
		}
	}
}

// applyNetwork holds or limits every folder for the current network
// (SPEC.md §10): on a metered one, a Wi-Fi only folder is held, so is
// every folder once the monthly cap is reached, and the others exchange
// files only up to their size limit.
func (n *Node) applyNetwork() {
	n.netMu.Lock()
	defer n.netMu.Unlock()
	n.applyNetworkLocked()
}

func (n *Node) applyNetworkLocked() {
	for _, f := range n.Config().Folders {
		n.applyPolicyLocked(f)
	}
}

// applyPolicy does the same for one folder, whose configuration changed or
// which was just opened.
func (n *Node) applyPolicy(f config.Folder) {
	n.netMu.Lock()
	defer n.netMu.Unlock()
	n.applyPolicyLocked(f)
}

func (n *Node) applyPolicyLocked(f config.Folder) {
	held, limit := n.networkPolicy(f)
	n.model.SetSizeLimit(f.ID, limit)
	n.model.SetHeld(f.ID, held)
}
