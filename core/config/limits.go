package config

import (
	"fmt"
	"math"
	"time"
)

// maxDays, a century, stands for "never" and is far from what time.Duration
// can hold.
const maxDays = 36500

// limits calls out for each number and duration that the program cannot work
// with, and replaces it: with the maximum above the limits, below them with
// the value that does the least harm.
func (c *Config) limits(out func(setting string, was, used any)) {
	const maxInterval = maxDays * 24 * time.Hour
	o := &c.Options
	limit(out, "options: rescan_interval", &o.RescanInterval.Duration, time.Second, maxInterval, time.Hour)
	limit(out, "options: stale_device_days", &o.StaleDeviceDays, 1, maxDays, 7)
	limit(out, "options: waiting_peer_hours", &o.WaitingPeerHours, 1, 24*maxDays, 24)
	// Below zero, nothing is taken out of the trash: that is what the number
	// asks for, if anything, and what is deleted does not come back.
	limit(out, "options: trash_retention_days", &o.TrashRetentionDays, 1, maxDays, maxDays)
	limit(out, "device: ddns_interval", &c.Device.DDNSInterval.Duration, 0, maxInterval, 0)
	limit(out, "device: mobile_data_cap", &c.Device.MobileDataCap, 0, math.MaxInt64, 0)
	for i := range c.Folders {
		f := &c.Folders[i]
		limit(out, "folder "+f.ID+": rescan_interval", &f.RescanInterval.Duration, time.Second, maxInterval, 0)
		limit(out, "folder "+f.ID+": mass_delete_max", &f.MassDeleteMax, 0, math.MaxInt, 0)
		limit(out, "folder "+f.ID+": mobile_max_file_size", &f.MobileMaxFileSize, 0, math.MaxInt64, 0)
	}
}

// limit keeps *v between lo and hi, or equal to low, the value that replaces
// what is below.
func limit[T ~int | ~int64](out func(setting string, was, used any), setting string, v *T, lo, hi, low T) {
	was := *v
	switch {
	case was == low || was >= lo && was <= hi:
		return
	case was < lo:
		*v = low
	default:
		*v = hi
	}
	out(setting, was, *v)
}

// adjust replaces what is out of its limits in a file just read. An address
// that cannot be used stays, for its author to correct.
func (c *Config) adjust() {
	c.limits(func(setting string, was, used any) {
		c.Warnings = append(c.Warnings, fmt.Sprintf("%s: %v is out of range, %v is used", setting, was, used))
	})
	if a := c.Device.PublicAddress; a != "" {
		if _, err := Address(a); err != nil {
			c.Warnings = append(c.Warnings, fmt.Sprintf("device: public_address: %v", err))
		}
	}
	for _, p := range c.Peers {
		for _, a := range p.Addresses {
			if _, err := Address(a); err != nil {
				c.Warnings = append(c.Warnings, fmt.Sprintf("peer %q: %v", p.Name, err))
			}
		}
	}
}
