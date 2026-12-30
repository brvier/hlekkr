package main

import (
	"slices"
	"strings"
	"testing"

	"hlekkr/core/brand"
	"hlekkr/core/engine"
	"hlekkr/core/node"
)

// TestOlderDaemon: an update leaves the daemon running, and version 0.14.4
// answers "ok" to what it does not know in a request: it applies every
// deletion that waits, whatever their number, and replaces all it knows of a
// device, its trust first, by what is given. Nothing is asked of it that it
// would take for something else.
func TestOlderDaemon(t *testing.T) {
	defer func(v string) { brand.Version = v }(brand.Version)
	brand.Version = "0.15.0"
	d := newFakeDaemon(t, map[string]any{
		"GET /status":       node.Status{Version: "0.14.4", Name: "xps"},
		"GET /folders/docs": node.FolderStatus{Status: engine.Status{ID: "docs", PendingDeletions: 640}},
		"GET /devices":      []node.DeviceStatus{{ID: idPi, Name: "pi", Trust: "untrusted"}},
	})
	for _, args := range [][]string{
		{"confirm-deletions", "docs"},
		{"confirm-deletions", "docs", "--count", "12"},
		{"device", "add", idPi, "--addr", "192.0.2.7:22100"},
		{"device", "add", strings.ToLower(strings.ReplaceAll(idPi, "-", "")), "--name", "vps"},
	} {
		_, calls, err := d.run(args...)
		if err == nil || !strings.Contains(err.Error(), "redémarrez-le") {
			t.Errorf("%q: error %v", args, err)
		}
		if i := slices.IndexFunc(calls, func(c string) bool { return !strings.HasPrefix(c, "GET ") }); i >= 0 {
			t.Errorf("%q: %q was sent", args, calls[i])
		}
	}
	// A device that it does not know has nothing to lose.
	_, calls, err := d.run("device", "add", idPixel, "--addr", "192.0.2.8:22100")
	if err != nil || !strings.HasPrefix(calls[len(calls)-1], "POST /devices ") {
		t.Errorf("a new device: %v, requests %q", err, calls)
	}

	out, _, err := d.run("status")
	for _, want := range []string{"0.14.4", "0.15.0", "redémarrer le démon"} {
		if err != nil || !strings.Contains(out, want) {
			t.Errorf("status does not say %q: %q (%v)", want, out, err)
		}
	}
	d.answers["GET /status"] = node.Status{Version: "0.15.0", Name: "xps"}
	if out, _, err := d.run("status"); err != nil || strings.Contains(out, "redémarrer") {
		t.Errorf("the same version: %q (%v)", out, err)
	}
}
