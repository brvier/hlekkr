package mobile

import (
	"path/filepath"
	"testing"

	"hlekkr/core/config"
)

func TestBackgroundPolicy(t *testing.T) {
	pc := []string{"a device"}
	for _, tc := range []struct {
		name    string
		folders []config.Folder
		want    string
	}{
		{"no folder", nil, "none"},
		{"never shared", []config.Folder{{Network: config.NetworkAny}}, "none"},
		{"no longer shared", []config.Folder{{Devices: []string{}}}, "none"},
		{"paused", []config.Folder{{Devices: pc, Paused: true}}, "none"},
		{"kept as an untrusted node", []config.Folder{{Devices: pc, Type: "vault"}}, "none"},
		{"any network by default", []config.Folder{{Devices: pc}}, "any"},
		{"Wi-Fi only", []config.Folder{{Devices: pc, Network: config.NetworkWiFiOnly}}, "unmetered"},
		{"both", []config.Folder{{Devices: pc, Network: config.NetworkWiFiOnly}, {Devices: pc, Network: config.NetworkAny}}, "any"},
		{"the one on any network is paused",
			[]config.Folder{{Devices: pc, Network: config.NetworkWiFiOnly}, {Devices: pc, Paused: true}}, "unmetered"},
	} {
		if got := backgroundPolicy(tc.folders); got != tc.want {
			t.Errorf("%s: %s, expected %s", tc.name, got, tc.want)
		}
	}
}

// TestPolicyFollowsTheFolders: each action that changes the policy has an
// event the app arms its wakes on (App.kt), and the policy is the new one by
// then.
func TestPolicyFollowsTheFolders(t *testing.T) {
	ev := &events{}
	phone, dir := start(t, "phone", "127.0.0.1:0", ev)
	desktop, ddir := start(t, "desktop", "127.0.0.1:0", nil)
	pc := newTestDevice(t, desktop, ddir)
	call(t, phone, "POST", "/devices", map[string]any{"id": pc.id, "name": "desktop"}, nil)
	step := func(what, method, path string, body any, event, want string) {
		t.Helper()
		before := ev.count(event)
		call(t, phone, method, path, body, nil)
		eventually(t, event+" after "+what, func() bool { return ev.count(event) > before })
		if got := phone.BackgroundPolicy(); got != want {
			t.Errorf("%s: policy %q, expected %q", what, got, want)
		}
	}
	docs := map[string]any{"id": "docs", "path": filepath.Join(dir, "docs")}
	step("a folder without a device", "POST", "/folders", docs, "folder-added", "none")
	step("sharing it", "POST", "/folders/docs/devices", map[string]any{"device": pc.id}, "folder-devices-changed", "any")
	step("Wi-Fi only", "POST", "/folders/docs/network", map[string]any{"network": "wifi-only"}, "folder-network", "unmetered")
	step("pausing it", "POST", "/folders/docs/pause", nil, "folder-paused", "none")
	step("resuming it", "POST", "/folders/docs/resume", nil, "folder-resumed", "unmetered")
	step("removing the device", "DELETE", "/devices/"+pc.id, nil, "device-revoked", "none")
	step("removing the folder", "DELETE", "/folders/docs", nil, "folder-removed", "none")
}
