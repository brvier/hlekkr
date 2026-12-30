package mobile

import (
	"context"
	"log/slog"
	"path/filepath"
	"testing"
	"time"

	"hlekkr/core/api"
	"hlekkr/core/config"
	"hlekkr/core/node"
)

// TestTimeZone: the core is where the phone is, also after a trip made while
// it runs: New Year is not there yet, or already is.
func TestTimeZone(t *testing.T) {
	t.Cleanup(func() { node.SetZone(nil) })
	dir, off := t.TempDir(), false
	n, err := node.New(node.Options{
		Paths:     config.Paths{ConfigFile: filepath.Join(dir, "config.toml"), StateDir: filepath.Join(dir, "state")},
		Log:       slog.New(slog.DiscardHandler),
		NewDevice: &config.Device{Name: "phone", Listen: []string{"127.0.0.1:0"}, LocalDiscovery: &off},
		Now:       func() time.Time { return time.Date(2026, 12, 31, 18, 30, 0, 0, time.UTC) },
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := n.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(n.Stop)
	phone := &Core{n: n, h: api.Handler(n)}
	onNetwork(t, phone, "metered")
	for _, trip := range []struct{ zone, month string }{
		{"Europe/Paris", "2026-12"}, {"Asia/Kolkata", "2027-01"}, {"America/New_York", "2026-12"},
	} {
		if err := SetTimeZone(trip.zone); err != nil {
			t.Fatal(err)
		}
		var st struct{ MobileData struct{ Month string } }
		call(t, phone, "GET", "/status", nil, &st)
		if st.MobileData.Month != trip.month {
			t.Errorf("%s: mobile data of %q, want %s", trip.zone, st.MobileData.Month, trip.month)
		}
	}
	if err := SetTimeZone("nowhere"); err == nil {
		t.Error("an unknown time zone was accepted")
	}
}
