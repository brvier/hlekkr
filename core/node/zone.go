package node

import (
	"sync/atomic"
	"time"
)

// zone is where this device is, nil where the system tells it to Go.
var zone atomic.Pointer[time.Location]

// SetZone gives the time zone in which dates are told and months counted from
// now on: Go only knows UTC on Android. time.Local could not follow a phone
// that travels, as every time.Now reads it.
func SetZone(z *time.Location) { zone.Store(z) }

func localTime(t time.Time) time.Time {
	if z := zone.Load(); z != nil {
		return t.In(z)
	}
	return t.Local()
}
