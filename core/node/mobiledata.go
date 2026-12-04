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

type mobileData struct {
	mu    sync.Mutex
	month string
	used  int64
	dirty bool
}

func monthOf(t time.Time) string { return t.Local().Format("2006-01") }

// add counts k bytes; it returns the month's total.
func (d *mobileData) add(k int64, now time.Time) int64 {
	d.mu.Lock()
	defer d.mu.Unlock()
	if m := monthOf(now); m != d.month {
		d.month, d.used = m, 0
	}
	d.used += k
	d.dirty = true
	return d.used
}

// get returns the month's total (0 after a change of month).
func (d *mobileData) get(now time.Time) (string, int64) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if m := monthOf(now); m != d.month {
		return m, 0
	}
	return d.month, d.used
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
	for _, f := range n.Config().Folders {
		held, limit := n.networkPolicy(f)
		n.model.SetSizeLimit(f.ID, limit)
		n.model.SetHeld(f.ID, held)
	}
}
