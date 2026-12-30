package node

import (
	"testing"
	"time"
)

// TestDatesAreToldWhereTheDeviceIs: the dates in the messages and the month of
// the mobile data follow the zone that was given last, the system's without one.
func TestDatesAreToldWhereTheDeviceIs(t *testing.T) {
	t.Cleanup(func() { SetZone(nil) })
	at := time.Date(2026, 12, 31, 18, 30, 0, 0, time.UTC)
	check := func(zone *time.Location, want string) {
		t.Helper()
		SetZone(zone)
		if got := monthOf(at) + ", " + formatSince(at); got != want {
			t.Errorf("%v: %s, want %s", zone, got, want)
		}
	}
	for name, want := range map[string]string{
		"Asia/Kolkata":     "2027-01, 2027-01-01 00:00",
		"America/New_York": "2026-12, 2026-12-31 13:30",
	} {
		zone, err := time.LoadLocation(name)
		must(t, err)
		check(zone, want)
	}
	check(nil, at.Local().Format("2006-01, 2006-01-02 15:04"))
}
