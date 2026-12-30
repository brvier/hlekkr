package mobile

import (
	"encoding/json"
	"path/filepath"
	"testing"
	"time"
)

// testDevice is a core of a test with what the others need to reach it.
type testDevice struct {
	*Core
	dir  string
	id   string
	addr []string
}

func newTestDevice(t *testing.T, c *Core, dir string) testDevice {
	t.Helper()
	var st struct {
		DeviceID string
		Listen   []string
	}
	call(t, c, "GET", "/status", nil, &st)
	return testDevice{Core: c, dir: dir, id: st.DeviceID, addr: st.Listen}
}

// newPair starts a phone and a desktop that know each other.
func newPair(t *testing.T, access StorageAccess, ev EventListener) (phone, desktop testDevice) {
	t.Helper()
	dir := t.TempDir()
	phone = newTestDevice(t, startIn(t, dir, "phone", "127.0.0.1:0", access, ev), dir)
	c, dir := start(t, "desktop", "127.0.0.1:0", nil)
	desktop = newTestDevice(t, c, dir)
	call(t, phone.Core, "POST", "/devices", map[string]any{"id": desktop.id, "name": "desktop", "addresses": desktop.addr}, nil)
	call(t, desktop.Core, "POST", "/devices", map[string]any{"id": phone.id, "name": "phone", "addresses": phone.addr}, nil)
	return phone, desktop
}

// share makes a folder of both, and returns its path on each.
func share(t *testing.T, phone, desktop testDevice, id string) (onPhone, onDesktop string) {
	t.Helper()
	onPhone, onDesktop = filepath.Join(phone.dir, id), filepath.Join(desktop.dir, id)
	call(t, phone.Core, "POST", "/folders", map[string]any{"id": id, "path": onPhone, "devices": []string{desktop.id}}, nil)
	call(t, desktop.Core, "POST", "/folders", map[string]any{"id": id, "path": onDesktop, "devices": []string{phone.id}}, nil)
	return onPhone, onDesktop
}

// onNetwork puts the phone on a network of this kind, as the app reports it.
func onNetwork(t *testing.T, c *Core, kind string, addresses ...string) {
	t.Helper()
	b, _ := json.Marshal(phoneNetworks{Networks: []phoneNetwork{{
		Default: true, Internet: kind != "none", Metered: kind == "metered", Addresses: addresses}}})
	if err := c.SetNetworks(string(b)); err != nil {
		t.Fatal(err)
	}
}

func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for end := time.Now().Add(time.Minute); time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
		if cond() {
			return
		}
	}
	t.Fatalf("timeout waiting for %s", what)
}

// syncNow does a background synchronization.
func syncNow(t *testing.T, c *Core) syncResult {
	t.Helper()
	return runSync(t, c.NewSync())
}

func runSync(t *testing.T, s *Sync) syncResult {
	t.Helper()
	var res syncResult
	if err := json.Unmarshal([]byte(s.Run(60)), &res); err != nil {
		t.Fatal(err)
	}
	return res
}

// problems lists the kinds of the problems a device shows.
func problems(t *testing.T, c *Core) []string {
	t.Helper()
	var st struct {
		Problems []struct{ Kind string }
	}
	call(t, c, "GET", "/status", nil, &st)
	var kinds []string
	for _, p := range st.Problems {
		kinds = append(kinds, p.Kind)
	}
	return kinds
}
