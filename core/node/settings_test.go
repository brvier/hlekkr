package node

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"hlekkr/core/config"
	"hlekkr/core/engine"
	"hlekkr/core/pairing"
)

// TestTrashSurvivesRetentionOutOfRange: a number of days too large for what
// holds it becomes anything, 25 minutes for 213,504 days. The trash is
// cleaned as soon as the folder starts.
func TestTrashSurvivesRetentionOutOfRange(t *testing.T) {
	for _, days := range []string{"-1", "200000", "213504"} {
		t.Run(days, func(t *testing.T) {
			a := newTestNode(t, "alpha")
			must(t, a.AddFolder(config.Folder{ID: "f", Path: a.folder}))
			waitFor(t, "the folder to be ready", 10*time.Second, func() bool {
				st, err := a.Folder("f")
				return err == nil && !st.LastScan.IsZero()
			})
			trashed := filepath.Join(a.folder, ".hlekkr", "trash", time.Now().UTC().Add(-time.Hour).Format("20060102-150405"), "thesis.odt")
			must(t, os.MkdirAll(filepath.Dir(trashed), 0o755))
			must(t, os.WriteFile(trashed, []byte("deleted an hour ago"), 0o644))
			b := reopen(t, a, func(toml string) string {
				return strings.Replace(toml, "trash_retention_days = 365", "trash_retention_days = "+days, 1)
			})
			waitFor(t, "a scan, after the cleaning", 20*time.Second, func() bool {
				st, err := b.Folder("f")
				return err == nil && !st.LastScan.IsZero() && st.State == engine.StateIdle
			})
			if got := readFile(trashed); got != "deleted an hour ago" {
				t.Fatalf("the trash was emptied: %s", got)
			}
			if !strings.Contains(problemOf(b, "config-invalid", ""), "trash_retention_days") {
				t.Errorf("nothing tells that the value is not used: %+v", b.Status().Problems)
			}
		})
	}
}

// TestNegativeRescanInterval: the daemon starts, and scans.
func TestNegativeRescanInterval(t *testing.T) {
	a := newTestNode(t, "alpha")
	must(t, a.AddFolder(config.Folder{ID: "f", Path: a.folder}))
	b := reopen(t, a, func(toml string) string {
		return strings.Replace(toml, `rescan_interval = "1h0m0s"`, `rescan_interval = "-1h"`, 1)
	})
	must(t, os.WriteFile(filepath.Join(b.folder, "one.txt"), []byte("1"), 0o600))
	waitFor(t, "a scan", 20*time.Second, func() bool {
		st, err := b.Folder("f")
		return err == nil && st.LocalFiles == 1
	})
	if !hasProblem(b, "config-invalid") {
		t.Errorf("nothing tells that the value is not used: %+v", b.Status().Problems)
	}
}

// TestManualEditIsKept: config.toml is edited while the daemon runs, as its
// documentation says to, before the restart. Neither a request nor what
// happens on its own replaces the edited file.
func TestManualEditIsKept(t *testing.T) {
	a, b := newTestNode(t, "alpha"), newTestNode(t, "beta")
	link(t, a, b)
	if hasProblem(a, "config-changed") {
		t.Fatal("changed, by the daemon itself")
	}
	edited := strings.Replace(readFile(a.paths.ConfigFile), `label = "f"`, "label = \"f\"\n  ignore = [\"private\"]", 1)
	must(t, os.WriteFile(a.paths.ConfigFile, []byte(edited), 0o600))

	before := a.Config()
	if err := a.SetPaused("f", true); err == nil || !strings.Contains(err.Error(), "restart") {
		t.Errorf("a change is accepted: %v", err)
	}
	a.advertised(b.ID(), nil, true)
	a.saveHubFlags()
	if got := readFile(a.paths.ConfigFile); got != edited {
		t.Errorf("the edit is lost:\n%s", got)
	}
	if f, _ := a.Config().Folder("f"); f.Paused {
		t.Error("the refused change applies all the same")
	}
	if got := a.Config(); len(got.Folders) != len(before.Folders) || len(got.Peers) != len(before.Peers) {
		t.Errorf("the configuration in use changed: %+v", got)
	}
	if !hasProblem(a, "config-changed") {
		t.Errorf("the edit is not reported: %+v", a.Status().Problems)
	}

	a = reopen(t, a, func(toml string) string { return toml + "\n# edited again\n" })
	if f, _ := a.Config().Folder("f"); !slices.Equal(f.Ignore, []string{"private"}) || hasProblem(a, "config-changed") {
		t.Errorf("after the restart: %+v, problems %+v", f, a.Status().Problems)
	}
	must(t, a.SetPaused("f", true))
}

// TestLinkedConfigurationStaysLinked: the file kept with other settings is
// the one that changes.
func TestLinkedConfigurationStaysLinked(t *testing.T) {
	a := newTestNode(t, "alpha")
	a.Stop()
	real := filepath.Join(t.TempDir(), "app.toml")
	must(t, os.Rename(a.paths.ConfigFile, real))
	must(t, os.Symlink(real, a.paths.ConfigFile))
	n, err := New(a.opts)
	must(t, err)
	must(t, n.Start(context.Background()))
	t.Cleanup(n.Stop)
	must(t, n.AddFolder(config.Folder{ID: "docs", Path: a.folder}))
	if target, err := os.Readlink(a.paths.ConfigFile); err != nil || target != real {
		t.Errorf("the link is gone: %q, %v", target, err)
	}
	if !strings.Contains(readFile(real), `id = "docs"`) {
		t.Error("the linked file did not change")
	}
}

// TestDeviceIDInAnyForm: a device named in lower case, without dashes, is the
// same one when its share is removed and when it is revoked.
func TestDeviceIDInAnyForm(t *testing.T) {
	a, b := newTestNode(t, "alpha"), newTestNode(t, "beta")
	pairAll(t, a, b)
	typed := strings.ToLower(strings.ReplaceAll(b.ID().String(), "-", ""))
	must(t, a.AddFolder(config.Folder{ID: "f", Path: a.folder, Devices: []string{typed}}))
	must(t, a.AddFolder(config.Folder{ID: "g", Path: filepath.Join(a.dir, "g"), Devices: []string{typed}}))
	must(t, a.ShareFolder("f", b.ID()))
	if f, _ := a.Config().Folder("f"); len(f.Devices) != 1 {
		t.Errorf("listed twice: %q", f.Devices)
	}
	must(t, a.UnshareFolder("f", b.ID()))
	if f, _ := a.Config().Folder("f"); len(f.Devices) != 0 {
		t.Errorf("still shared: %q", f.Devices)
	}
	must(t, a.RevokePeer(b.ID()))
	if f, _ := a.Config().Folder("g"); len(f.Devices) != 0 {
		t.Errorf("still shared with a revoked device: %q", f.Devices)
	}
	if a.Model().IsKnown(b.ID()) || len(a.Config().Peers) != 0 {
		t.Errorf("still known: %+v", a.Config().Peers)
	}
}

// TestRecoverySheetWhateverTheIDs: the sheet of a folder kept by a node named
// in lower case in config.toml names that node.
func TestRecoverySheetWhateverTheIDs(t *testing.T) {
	a, node := newTestNode(t, "alpha"), newTestNode(t, "vps")
	adoptUntrusted(t, a, node)
	id := node.ID().String()
	a = reopen(t, a, func(toml string) string {
		peers, folders, _ := strings.Cut(toml, "[[folders]]")
		return peers + "[[folders]]" + strings.ReplaceAll(folders, id, strings.ToLower(id))
	})
	if !hasProblem(a, "no-recovery-sheet") {
		t.Errorf("the missing sheet is not reported: %+v", a.Status().Problems)
	}
	if _, err := a.CreateRecoverySheet(); err != nil {
		t.Fatal(err)
	}
	if hasProblem(a, "no-recovery-sheet") {
		t.Errorf("reported, although the sheet exists")
	}
}

// TestAddressesWithoutPort: the port left out is the usual one, for a device
// declared by hand and for the public address of a hub; an address that means
// nothing is refused, or reported when the file has it.
func TestAddressesWithoutPort(t *testing.T) {
	a := newTestNode(t, "alpha")
	id := newTestNode(t, "beta").ID()
	must(t, a.AddPeer(config.Peer{ID: id.String(), Name: "beta", Addresses: []string{"192.0.2.5"}}))
	if d, _ := a.Model().Device(id); !slices.Equal(d.Addresses, []string{"192.0.2.5:22100"}) {
		t.Errorf("addresses %q", d.Addresses)
	}
	for _, addr := range []string{"", "http://beta", "beta:port"} {
		if err := a.AddPeer(config.Peer{ID: id.String(), Addresses: []string{addr}}); err == nil {
			t.Errorf("%q: accepted", addr)
		}
	}
	if d, _ := a.Model().Device(id); !slices.Equal(d.Addresses, []string{"192.0.2.5:22100"}) {
		t.Errorf("refused, yet the addresses are %q", d.Addresses)
	}

	hub := newCustomNode(t, "hub", func(c *config.Config) {
		c.Device.Hub, c.Device.PublicAddress = true, "localhost"
	}, func(o *Options) { o.HubCheckInterval = time.Hour })
	if !slices.Contains(hub.AdvertisedAddresses(), "localhost:22100") {
		t.Errorf("announced: %q", hub.AdvertisedAddresses())
	}
	if _, err := hub.CreatePairing(pairing.KindPair, pairing.Grant{}); err != nil {
		t.Errorf("no pairing code: %v", err)
	}

	a = reopen(t, a, func(toml string) string { return strings.Replace(toml, "192.0.2.5:22100", "http://beta", 1) })
	if !strings.Contains(problemOf(a, "config-invalid", ""), "http://beta") {
		t.Errorf("the unusable address is not reported: %+v", a.Status().Problems)
	}
}
