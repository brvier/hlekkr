package e2e

// Phase 2 acceptance (SPEC.md §12): pairing between real daemons without
// editing any file, membership statements, and the states of §11 provoked
// and seen in hlekkrctl and in desktop notifications.

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"hlekkr/core/discovery"
)

type problemJSON struct {
	Level, Kind, Folder, Device, Name, Message, Action string
	Source, SourceName                                 string
}

type statusJSON struct {
	Problems []problemJSON
	Offered  []struct{ ID, Label, Device string }
}

type deviceJSON struct {
	ID, Name, Trust, IntroducedBy, Problem string
	Connected                              bool
	Addresses                              []string
}

func (d *daemon) status() statusJSON {
	d.t.Helper()
	var st statusJSON
	d.ctlJSON(&st, "status")
	return st
}

func (d *daemon) problem(kind, folder string) (problemJSON, bool) {
	d.t.Helper()
	for _, p := range d.status().Problems {
		if p.Kind == kind && (folder == "" || p.Folder == folder) {
			return p, true
		}
	}
	return problemJSON{}, false
}

func (d *daemon) device(id string) (deviceJSON, bool) {
	d.t.Helper()
	var ds []deviceJSON
	d.ctlJSON(&ds, "devices")
	for _, x := range ds {
		if x.ID == id {
			return x, true
		}
	}
	return deviceJSON{}, false
}

// waitProblem waits for a problem, then checks that the text output and a
// desktop notification show its French label.
func waitProblem(t *testing.T, d *daemon, kind, folder, label string) problemJSON {
	t.Helper()
	var p problemJSON
	waitFor(t, d.name+" reporting "+kind, 60*time.Second, func() bool {
		var ok bool
		p, ok = d.problem(kind, folder)
		return ok
	})
	if out := d.mustCtl("status"); !strings.Contains(out, label) {
		t.Fatalf("%s: status does not show %q:\n%s", d.name, label, out)
	}
	waitFor(t, d.name+" notifying "+kind, 30*time.Second, func() bool {
		return strings.Contains(d.notifications(), label)
	})
	return p
}

func waitNoProblem(t *testing.T, d *daemon, kind, folder string) {
	t.Helper()
	waitFor(t, d.name+" clearing "+kind, 60*time.Second, func() bool {
		_, ok := d.problem(kind, folder)
		return !ok
	})
}

type offerJSON struct {
	Kind, Payload string
	QR            struct {
		Size int
		Rows []string
	}
}

func TestPairingBetweenDaemons(t *testing.T) {
	base := baseDir(t)
	a, b, c := newDaemon(t, base, "alpha"), newDaemon(t, base, "beta"), newDaemon(t, base, "gamma")
	os.MkdirAll(a.folder, 0o755)
	os.WriteFile(filepath.Join(a.folder, "hello.txt"), []byte("hello"), 0o644)
	a.mustCtl("folder", "add", "f", a.folder, "--label", "Documents")

	// The text output shows a QR code and the payload.
	out := a.mustCtl("pair")
	if !strings.ContainsAny(out, "█▀▄") || !strings.Contains(out, "://pair?") || !strings.Contains(out, "usage unique") {
		t.Fatalf("pair output:\n%s", out)
	}
	// A cancelled token is refused.
	var cancelled offerJSON
	a.ctlJSON(&cancelled, "pair")
	a.mustCtl("pair", "cancel")
	if out, err := b.ctl("pair", cancelled.Payload); err == nil || !strings.Contains(out, "refus") {
		t.Fatalf("cancelled token accepted: %v\n%s", err, out)
	}

	// Pair direction: alpha grants trust and folder f to the device that
	// scans its code.
	var offer offerJSON
	a.ctlJSON(&offer, "pair", "--folder", "f")
	if offer.Kind != "pair" || offer.QR.Size < 21 || len(offer.QR.Rows) != offer.QR.Size {
		t.Fatalf("offer %+v", offer)
	}
	out = b.mustCtl("pair", offer.Payload)
	if !strings.Contains(out, "Appairé avec alpha") || !strings.Contains(out, "de confiance") {
		t.Fatalf("pair: %s", out)
	}
	// Single use.
	if out, err := c.ctl("pair", offer.Payload); err == nil {
		t.Fatalf("token used twice:\n%s", out)
	}
	waitFor(t, "beta offered folder f", 30*time.Second, func() bool {
		for _, o := range b.status().Offered {
			if o.ID == "f" && o.Device == a.id && o.Label == "Documents" {
				return true
			}
		}
		return false
	})
	if out := b.mustCtl("status"); !strings.Contains(out, "Dossier proposé par") {
		t.Fatalf("offer not shown:\n%s", out)
	}
	b.mustCtl("folder", "add", "f", b.folder)
	waitSame(t, a, b, 60*time.Second)
	waitFor(t, "beta receiving the folder key", 30*time.Second, func() bool {
		return strings.Contains(b.mustCtl("folder", "f"), "génération 1")
	})
	waitFor(t, "alpha notifying the pairing", 30*time.Second, func() bool {
		return strings.Contains(a.notifications(), "appareil appairé")
	})

	// Join direction: gamma has no camera; alpha adopts it as untrusted.
	var join offerJSON
	c.ctlJSON(&join, "join")
	if join.Kind != "join" {
		t.Fatalf("join %+v", join)
	}
	out = a.mustCtl("adopt", join.Payload, "--trust", "untrusted")
	if !strings.Contains(out, "gamma") || !strings.Contains(out, "non fiable") {
		t.Fatalf("adopt: %s", out)
	}

	// The announcements reach the whole group.
	waitFor(t, "beta learning gamma", 30*time.Second, func() bool {
		d, ok := b.device(c.id)
		return ok && d.IntroducedBy == a.id && d.Trust == "untrusted"
	})
	waitFor(t, "gamma learning beta", 30*time.Second, func() bool {
		d, ok := c.device(b.id)
		return ok && d.IntroducedBy == a.id && d.Trust == "trusted"
	})
	if out := b.mustCtl("devices"); !strings.Contains(out, "INTRODUIT PAR") || !strings.Contains(out, "non fiable") {
		t.Fatalf("devices:\n%s", out)
	}

	// An untrusted device cannot remove anyone, and says so.
	if out, err := c.ctl("device", "remove", "beta"); err == nil || !strings.Contains(out, "untrusted node") {
		t.Fatalf("device remove on an untrusted device: %v\n%s", err, out)
	}
	if _, ok := c.device(b.id); !ok {
		t.Fatal("gamma removed beta all the same")
	}

	// A trusted member revokes gamma, which is told: beta applies it.
	a.mustCtl("device", "remove", "gamma")
	waitProblem(t, c, "self-revoked", "", "cet appareil a été révoqué")
	if out := c.mustCtl("dismiss", "self-revoked"); !strings.Contains(out, "effacé") {
		t.Fatalf("dismiss: %s", out)
	}
	waitNoProblem(t, c, "self-revoked", "")
	waitFor(t, "beta applying the revocation", 30*time.Second, func() bool {
		_, ok := b.device(c.id)
		return !ok
	})
	waitFor(t, "beta notifying the revocation", 30*time.Second, func() bool {
		return strings.Contains(b.notifications(), "appareil révoqué")
	})

	// Revoking beta, which knew the key of f, asks for a new key.
	a.mustCtl("device", "remove", b.id)
	waitProblem(t, a, "key-rotation-needed", "f", "clé de dossier à renouveler")
	if out := a.mustCtl("status"); !strings.Contains(out, "rotate-key f") {
		t.Fatalf("no rotate-key action:\n%s", out)
	}
	if out := a.mustCtl("rotate-key", "f"); !strings.Contains(out, "génération 2") {
		t.Fatalf("rotate-key: %s", out)
	}
	waitNoProblem(t, a, "key-rotation-needed", "f")
	// Files are never touched by membership changes.
	if b, err := os.ReadFile(filepath.Join(a.folder, "hello.txt")); err != nil || string(b) != "hello" {
		t.Fatalf("alpha's file: %q %v", b, err)
	}
}

func TestProblemStates(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("permission errors cannot be provoked as root")
	}
	base := baseDir(t)
	a, b := newDaemon(t, base, "alpha"), newDaemon(t, base, "beta")
	pairUp(t, a, b, b.addr, true)
	for i := range 20 {
		os.WriteFile(filepath.Join(a.folder, fmt.Sprintf("doc%02d.txt", i)), []byte(fmt.Sprint("content ", i)), 0o644)
	}
	a.mustCtl("rescan", "f")
	waitSame(t, a, b, 60*time.Second)

	t.Run("file-error", func(t *testing.T) {
		p := filepath.Join(a.folder, "secret.txt")
		os.WriteFile(p, []byte("unreadable"), 0o000)
		a.mustCtl("rescan", "f")
		pr := waitProblem(t, a, "file-error", "f", "fichier en erreur")
		if pr.Name != "secret.txt" || !strings.Contains(pr.Message, "permission") || strings.Contains(pr.Message, a.folder) {
			t.Fatalf("problem %+v", pr)
		}
		os.Chmod(p, 0o644)
		a.mustCtl("rescan", "f")
		waitNoProblem(t, a, "file-error", "f")
		waitSame(t, a, b, 30*time.Second)
	})

	t.Run("mass-deletion", func(t *testing.T) {
		for i := range 15 {
			os.Remove(filepath.Join(a.folder, fmt.Sprintf("doc%02d.txt", i)))
		}
		a.mustCtl("rescan", "f")
		waitProblem(t, b, "mass-deletion", "f", "suppression massive")
		if _, err := os.Stat(filepath.Join(b.folder, "doc00.txt")); err != nil {
			t.Fatal("deleted before confirmation")
		}
		if out := b.mustCtl("status"); !strings.Contains(out, "confirm-deletions f") {
			t.Fatalf("no confirm action:\n%s", out)
		}
		b.mustCtl("confirm-deletions", "f")
		waitSame(t, a, b, 30*time.Second)
		waitNoProblem(t, b, "mass-deletion", "f")
	})

	t.Run("root-missing", func(t *testing.T) {
		rename := func(from, to string) {
			t.Helper()
			if err := os.Rename(from, to); err != nil {
				t.Fatal(err)
			}
		}
		moved := b.folder + ".unmounted"
		rename(b.folder, moved)
		b.mustCtl("rescan", "f")
		waitProblem(t, b, "root-missing", "f", "racine absente")
		if _, err := os.Stat(b.folder); err == nil {
			t.Fatal("the folder root was recreated")
		}

		rename(moved, b.folder)
		b.mustCtl("rescan", "f")
		waitNoProblem(t, b, "root-missing", "f")

		// Away again, leaving its mount point, which is an empty directory:
		// found so while the daemon runs, then when it starts.
		had := tree(a.folder)
		rename(b.folder, moved)
		if err := os.Mkdir(b.folder, 0o755); err != nil {
			t.Fatal(err)
		}
		os.WriteFile(filepath.Join(a.folder, "meanwhile.txt"), []byte("written while the disk was away"), 0o644)
		had["meanwhile.txt"] = entry{kind: "file", hash: hashOf("written while the disk was away"), mode: 0o644}
		a.mustCtl("rescan", "f")
		for _, restarted := range []bool{false, true} {
			if restarted {
				b.stop()
				b.start()
				waitConnected(t, a, b)
			}
			b.mustCtl("rescan", "f")
			waitProblem(t, b, "root-missing", "f", "racine absente")
			time.Sleep(3 * time.Second) // time for a deletion to reach alpha
			if d := diff(had, tree(a.folder)); len(had) < 2 || len(d) > 0 {
				t.Fatalf("restarted %v: alpha's files changed: %v", restarted, d)
			}
			if left, err := os.ReadDir(b.folder); err != nil || len(left) > 0 {
				t.Fatalf("restarted %v: written on the mount point: %v %v", restarted, left, err)
			}
		}
		if err := os.Remove(b.folder); err != nil {
			t.Fatal(err)
		}
		rename(moved, b.folder)
		b.mustCtl("rescan", "f")
		waitNoProblem(t, b, "root-missing", "f")
		waitSame(t, a, b, 30*time.Second)
		if d := diff(had, tree(a.folder)); len(d) > 0 {
			t.Fatalf("once the disk is back: %v", d)
		}
	})

	t.Run("waiting-peer-and-stale-device", func(t *testing.T) {
		// Beta learns about a change it cannot fetch: its folder is
		// paused, then alpha leaves for good.
		b.mustCtl("folder", "pause", "f")
		os.WriteFile(filepath.Join(a.folder, "late.txt"), []byte("late"), 0o644)
		a.mustCtl("rescan", "f")
		waitFor(t, "beta seeing alpha's change", 30*time.Second, func() bool {
			var f struct{ NeedFiles int }
			b.ctlJSON(&f, "folder", "f")
			return f.NeedFiles > 0
		})
		a.stop()
		b.stop()
		ago := time.Now().Add(-10 * 24 * time.Hour)
		editState(t, b, func(st map[string]any) {
			for _, k := range []string{"lastSeen", "firstKnown"} {
				if m, ok := st[k].(map[string]any); ok {
					m[a.id] = ago
				}
			}
			// Alpha's last list of problems also says it was there (D64).
			if m, ok := st["remote"].(map[string]any); ok {
				if r, ok := m[a.id].(map[string]any); ok {
					r["generated"], r["received"] = ago, ago
				}
			}
		})
		b.start()
		b.mustCtl("folder", "resume", "f")
		waitProblem(t, b, "waiting-peer", "f", "en attente d'un appareil absent")
		waitProblem(t, b, "stale-device", "", "appareil non vu depuis longtemps")
		a.start()
		waitNoProblem(t, b, "stale-device", "")
		waitNoProblem(t, b, "waiting-peer", "f")
		waitSame(t, a, b, 30*time.Second)
	})

	t.Run("protocol-incompatible", func(t *testing.T) {
		c := newDaemon(t, base, "gamma", "-protocol-range", "90-99")
		a.mustCtl("device", "add", c.id, "--name", "gamma", "--addr", c.addr)
		c.mustCtl("device", "add", a.id, "--name", "alpha", "--addr", a.addr)
		pr := waitProblem(t, a, "protocol-incompatible", "", "version de protocole incompatible")
		if pr.Device != c.id || pr.Level != "error" {
			t.Fatalf("problem %+v", pr)
		}
		if d, _ := a.device(c.id); d.Connected {
			t.Fatal("incompatible device connected")
		}
	})
}

// editState changes a stopped daemon's persisted state.
func editState(t *testing.T, d *daemon, edit func(map[string]any)) {
	t.Helper()
	p := filepath.Join(d.dir, "state", "state.json")
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	st := map[string]any{}
	if err := json.Unmarshal(b, &st); err != nil {
		t.Fatal(err)
	}
	edit(st)
	if b, err = json.Marshal(st); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, b, 0o600); err != nil {
		t.Fatal(err)
	}
}

// TestLocalDiscovery: two devices that know nothing but each other's ID
// find each other on the LAN.
func TestLocalDiscovery(t *testing.T) {
	if len(discovery.LocalAddresses([]string{":1"})) == 0 {
		t.Skip("no multicast-capable interface")
	}
	// macOS, to a program that was not allowed on the local network.
	if err := discovery.Reachable(); err != nil {
		t.Skipf("the system lets no multicast out: %v", err)
	}
	base := baseDir(t)
	a, b := newDaemonListen(t, base, "alpha", true), newDaemonListen(t, base, "beta", true)
	a.mustCtl("device", "add", b.id, "--name", "beta")
	b.mustCtl("device", "add", a.id, "--name", "alpha")
	a.mustCtl("folder", "add", "f", a.folder, "--device", b.id)
	b.mustCtl("folder", "add", "f", b.folder, "--device", a.id)
	waitConnected(t, a, b)
	d, _ := a.device(b.id)
	if len(d.Addresses) != 0 {
		t.Fatalf("addresses configured: %v", d.Addresses)
	}
	os.WriteFile(filepath.Join(a.folder, "found.txt"), []byte("found on the LAN"), 0o644)
	a.mustCtl("rescan", "f")
	waitSame(t, a, b, 30*time.Second)
}
