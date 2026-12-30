package api

import (
	"context"
	"encoding/json"
	"log/slog"
	"maps"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"hlekkr/core/brand"
	"hlekkr/core/config"
	"hlekkr/core/node"
	"hlekkr/core/pairing"
	"hlekkr/core/protocol"
)

// The interfaces trust the code of an answer: they show "done" for a success.
// These tests ask for each thing over the socket, as an interface does, and
// look at what became of it: on the disk, in the configuration, on the other
// devices.

// device is a node with its API on a socket.
type device struct {
	t      *testing.T
	n      *node.Node
	c      *Client
	id     string
	folder string // where its folder "f" is
}

// startDevice starts a node with the notices it had when it was stopped.
func startDevice(t *testing.T, name string, notices ...node.Problem) *device {
	t.Helper()
	dir := t.TempDir()
	paths := config.Paths{ConfigFile: filepath.Join(dir, "config.toml"), StateDir: filepath.Join(dir, "state")}
	off := false
	cfg := &config.Config{Device: config.Device{Name: name, Listen: []string{"127.0.0.1:0"}, LocalDiscovery: &off}}
	if err := cfg.Save(paths.ConfigFile); err != nil {
		t.Fatal(err)
	}
	if len(notices) > 0 {
		b, err := json.Marshal(map[string]any{"notices": notices})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(paths.StateDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(paths.StateDir, "state.json"), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	n, err := node.New(node.Options{Paths: paths, Log: slog.New(slog.DiscardHandler), DialBackoffMax: 200 * time.Millisecond,
		Session: protocol.SessionOptions{PingInterval: time.Second}, ReportInterval: 50 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	if err := n.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(n.Stop)
	// Not t.TempDir: with the name of the test, the path of a socket is too
	// long.
	run, err := os.MkdirTemp("", "api")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(run) })
	ctx, stop := context.WithCancel(context.Background())
	served := make(chan error, 1)
	socket := filepath.Join(run, "s")
	go func() { served <- Serve(ctx, n, socket) }()
	t.Cleanup(func() {
		stop()
		if err := <-served; err != nil {
			t.Errorf("API of %s: %v", name, err)
		}
	})
	d := &device{t: t, n: n, c: NewClient(socket), id: n.ID().String(), folder: filepath.Join(dir, "f")}
	d.until("answers", func() bool { return d.c.Do(context.Background(), "GET", "/status", nil, nil) == nil })
	return d
}

func (d *device) until(what string, cond func() bool) {
	d.t.Helper()
	for deadline := time.Now().Add(60 * time.Second); !cond(); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			d.t.Fatalf("%s: not reached: %s", d.n.Name(), what)
		}
	}
}

// do makes a request that must be accepted.
func (d *device) do(method, path string, body, out any) {
	d.t.Helper()
	if err := d.c.Do(context.Background(), method, path, body, out); err != nil {
		d.t.Fatalf("%s: %s %s: %v", d.n.Name(), method, path, err)
	}
}

// refused makes a request that must not be accepted.
func (d *device) refused(method, path string, body any) {
	d.t.Helper()
	if err := d.c.Do(context.Background(), method, path, body, nil); err == nil {
		d.t.Errorf("%s: %s %s %+v: accepted", d.n.Name(), method, path, body)
	}
}

func (d *device) write(name, content string) {
	d.t.Helper()
	p := filepath.Join(d.folder, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		d.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		d.t.Fatal(err)
	}
}

// files is what the user sees in the folder.
func (d *device) files() map[string]string {
	out := map[string]string{}
	entries, _ := os.ReadDir(d.folder)
	for _, e := range entries {
		if b, err := os.ReadFile(filepath.Join(d.folder, e.Name())); err == nil {
			out[e.Name()] = string(b)
		}
	}
	return out
}

func (d *device) problem(kind string) *node.Problem {
	d.t.Helper()
	var st node.Status
	d.do("GET", "/status", nil, &st)
	for _, p := range st.Problems {
		if p.Kind == kind && p.Source == "" {
			return &p
		}
	}
	return nil
}

// adopt pairs another device with d: joining shows a code, d uses it.
func (d *device) adopt(joining *device, trust string, folders ...string) {
	d.t.Helper()
	var offer node.PairingOffer
	joining.do("POST", "/pairing", PairingRequest{Kind: string(pairing.KindJoin)}, &offer)
	var res node.PairResult
	d.do("POST", "/pairing/adopt", PairingUseRequest{Payload: offer.Payload, Trust: trust, Folders: folders}, &res)
	if res.Device != joining.id || res.Trust != trust {
		d.t.Fatalf("adopted %+v, want %s", res, joining.id)
	}
}

// status is what the device says of its folder. While the folder is opened
// again, for having been shared with another device for instance, it is not
// found.
func (d *device) status() (st node.FolderStatus) {
	d.t.Helper()
	d.until("the folder is found", func() bool {
		st = node.FolderStatus{}
		return d.c.Do(context.Background(), "GET", "/folders/f", nil, &st) == nil
	})
	return st
}

func (d *device) knows(other *device) *node.DeviceStatus {
	d.t.Helper()
	var list []node.DeviceStatus
	d.do("GET", "/devices", nil, &list)
	for _, s := range list {
		if s.ID == other.id {
			return &s
		}
	}
	return nil
}

// TestConflictChoiceIsApplied: each of the three choices keeps what it says,
// and what is set aside is in the trash.
func TestConflictChoiceIsApplied(t *testing.T) {
	const copyName = "report" + brand.ConflictMarker + "ABCDEFG-20260101-120000.txt"
	for keep, tc := range map[string]struct {
		kept  string
		left  map[string]string
		trash []string
	}{
		"original": {"report.txt", map[string]string{"report.txt": "mine"}, []string{"theirs"}},
		"conflict": {"report.txt", map[string]string{"report.txt": "theirs"}, []string{"mine"}},
		"both":     {"", map[string]string{"report.txt": "mine", "": "theirs"}, nil},
	} {
		t.Run(keep, func(t *testing.T) {
			d := startDevice(t, "alpha")
			d.write("report.txt", "mine")
			d.write(copyName, "theirs")
			d.do("POST", "/folders", FolderRequest{ID: "f", Path: d.folder}, nil)
			var list []node.Conflict
			d.until("the conflict is listed", func() bool {
				d.do("GET", "/folders/f/conflicts", nil, &list)
				return len(list) == 1
			})
			if list[0].Name != copyName || list[0].Original != "report.txt" {
				t.Fatalf("listed: %+v", list[0])
			}
			d.refused("POST", "/conflicts/resolve", ResolveRequest{Folder: "f", Name: copyName, Keep: "newest"})
			var res map[string]string
			d.do("POST", "/conflicts/resolve", ResolveRequest{Folder: "f", Name: copyName, Keep: keep}, &res)
			want := maps.Clone(tc.left)
			if tc.kept == "" { // the copy takes an ordinary name, given in the answer
				want[res["kept"]] = want[""]
				delete(want, "")
			} else if res["kept"] != tc.kept {
				t.Errorf("kept: %q, want %q", res["kept"], tc.kept)
			}
			if got := d.files(); !maps.Equal(got, want) {
				t.Errorf("in the folder: %q, want %q", got, want)
			}
			var trash []string
			set, _ := filepath.Glob(filepath.Join(d.folder, brand.ReservedDir, "trash", "*", "*"))
			for _, p := range set {
				b, _ := os.ReadFile(p)
				trash = append(trash, string(b))
			}
			if !slices.Equal(trash, tc.trash) {
				t.Errorf("in the trash: %q, want %q", trash, tc.trash)
			}
			d.until("no conflict is left", func() bool {
				d.do("GET", "/folders/f/conflicts", nil, &list)
				return len(list) == 0
			})
		})
	}
}

// TestFolderOrders: a folder is shared, paused, resumed, no longer shared,
// then removed, each with its effect on the two devices.
func TestFolderOrders(t *testing.T) {
	a, b := startDevice(t, "alpha"), startDevice(t, "beta")
	a.adopt(b, "trusted")
	a.write("one.txt", "1")
	a.do("POST", "/folders", FolderRequest{ID: "f", Label: "Documents", Path: a.folder, Ignore: []string{"*.tmp"}}, nil)
	a.refused("POST", "/folders", FolderRequest{ID: "f", Path: filepath.Join(filepath.Dir(a.folder), "other")})
	b.do("POST", "/folders", FolderRequest{ID: "f", Path: b.folder, Devices: []string{a.id}}, nil)
	a.do("POST", "/folders/f/devices", ShareRequest{Device: b.id}, nil)
	a.refused("POST", "/folders/none/devices", ShareRequest{Device: b.id})
	b.until("the file came", func() bool { return b.files()["one.txt"] == "1" })
	if st := a.status(); st.Label != "Documents" || !slices.Equal(st.Devices, []string{b.id}) {
		t.Errorf("the folder: label %q, devices %v", st.Label, st.Devices)
	}

	// Paused, the folder gives nothing; resumed, it gives what was written.
	a.do("POST", "/folders/f/pause", nil, nil)
	if st := a.status(); !st.Paused {
		t.Fatal("the folder is not paused")
	}
	a.write("two.txt", "2")
	a.write("two.tmp", "excluded")
	b.write("three.txt", "3")
	b.do("POST", "/folders/f/rescan", nil, nil)
	b.until("beta has its own file", func() bool {
		var s node.BackupSummary
		b.do("GET", "/folders/f/backup", nil, &s)
		return s.Files == 2
	})
	if b.files()["two.txt"] != "" || a.files()["three.txt"] != "" {
		t.Error("files exchanged while the folder is paused")
	}
	a.do("POST", "/folders/f/resume", nil, nil)
	for _, d := range []*device{a, b} {
		d.until("everything is exchanged", func() bool { return d.files()["two.txt"] == "2" && d.files()["three.txt"] == "3" })
	}
	if _, sent := b.files()["two.tmp"]; sent {
		t.Error("an excluded file was sent")
	}

	// What says where the files are.
	b.until("every file is on alpha too", func() bool {
		var s node.BackupSummary
		b.do("GET", "/folders/f/backup", nil, &s)
		return s.Files == 3 && s.OnTrusted == 3 && s.Nowhere == 0
	})
	var page node.FilesPage
	b.do("GET", "/folders/f/files?limit=2", nil, &page)
	if len(page.Files) != 2 || page.Next == "" || !slices.Equal(page.Files[0].Trusted, []string{a.id}) {
		t.Errorf("first page: %+v", page)
	}

	// Unshared: nothing passes any more, nothing is deleted.
	a.do("DELETE", "/folders/f/devices/"+b.id, nil, nil)
	if st := a.status(); len(st.Devices) != 0 {
		t.Fatalf("still shared with %v", st.Devices)
	}
	kept := b.files()
	if err := os.Remove(filepath.Join(a.folder, "one.txt")); err != nil {
		t.Fatal(err)
	}
	a.do("POST", "/folders/f/rescan", nil, nil)
	a.until("the deletion is noted", func() bool { return a.status().LocalFiles == 2 })
	if got := b.files(); !maps.Equal(got, kept) {
		t.Errorf("on beta, once unshared: %q, had %q", got, kept)
	}

	// Removed: its files stay.
	own := a.files()
	a.do("DELETE", "/folders/f", nil, nil)
	a.refused("DELETE", "/folders/f", nil)
	a.refused("GET", "/folders/f", nil)
	if got := a.files(); len(own) != 3 || !maps.Equal(got, own) {
		t.Errorf("once the folder is removed: %q, had %q", got, own)
	}
}

// TestRescanIsDoneWhenAsked: also when the watch has seen nothing, which is
// why the user asks.
func TestRescanIsDoneWhenAsked(t *testing.T) {
	d := startDevice(t, "alpha")
	d.write("one.txt", "1")
	d.do("POST", "/folders", FolderRequest{ID: "f", Path: d.folder}, nil)
	d.until("the folder is at rest", func() bool {
		st := d.status()
		return st.LocalFiles == 1 && time.Since(st.LastScan) > 2*time.Second
	})
	last := d.status().LastScan
	d.do("POST", "/folders/f/rescan", nil, nil)
	d.until("a new scan", func() bool { return d.status().LastScan.After(last) })
	d.refused("POST", "/folders/none/rescan", nil)
}

// TestDeletionsAreConfirmedByTheirNumber: the deletions wait until they are
// confirmed; a confirmation of fewer is refused.
func TestDeletionsAreConfirmedByTheirNumber(t *testing.T) {
	const files, deleted = 40, 30
	a, b := startDevice(t, "alpha"), startDevice(t, "beta")
	a.adopt(b, "trusted")
	name := func(i int) string { return strconv.Itoa(100+i) + ".txt" }
	for i := range files {
		a.write(name(i), "content of "+name(i))
	}
	a.do("POST", "/folders", FolderRequest{ID: "f", Path: a.folder, Devices: []string{b.id}}, nil)
	b.do("POST", "/folders", FolderRequest{ID: "f", Path: b.folder, Devices: []string{a.id}}, nil)
	b.until("the files came", func() bool { return len(b.files()) == files })
	b.refused("POST", "/folders/f/confirm-deletions", nil)
	for i := range deleted {
		if err := os.Remove(filepath.Join(a.folder, name(i))); err != nil {
			t.Fatal(err)
		}
	}
	a.do("POST", "/folders/f/rescan", nil, nil)
	b.until("the deletions wait", func() bool { return b.status().PendingDeletions == deleted })
	b.refused("POST", "/folders/f/confirm-deletions", ConfirmRequest{Count: deleted - 1})
	b.refused("POST", "/folders/none/confirm-deletions", nil)
	if n := len(b.files()); n != files {
		t.Fatalf("%d files left before the confirmation", n)
	}
	b.do("POST", "/folders/f/confirm-deletions", ConfirmRequest{Count: deleted}, nil)
	b.until("the deletions are applied", func() bool { return len(b.files()) == files-deleted })
}

// TestRemovedDeviceIsRevoked: a device removed here, one that was stolen, is
// not only forgotten here: the others no longer accept it either.
func TestRemovedDeviceIsRevoked(t *testing.T) {
	a, b, stolen := startDevice(t, "alpha"), startDevice(t, "beta"), startDevice(t, "phone")
	a.adopt(b, "trusted")
	a.adopt(stolen, "trusted")
	b.until("beta knows the phone", func() bool { return b.knows(stolen) != nil })
	connected := func(to *device) bool { s := stolen.knows(to); return s != nil && s.Connected }
	stolen.until("the phone is connected to both", func() bool { return connected(a) && connected(b) })

	a.do("DELETE", "/devices/"+stolen.id, nil, nil)
	if a.knows(stolen) != nil {
		t.Error("alpha still knows the phone")
	}
	b.until("beta forgets the phone", func() bool { return b.knows(stolen) == nil })
	stolen.until("both refuse the phone", func() bool { return !connected(a) && !connected(b) })
	if a.knows(b) == nil || b.knows(a) == nil {
		t.Error("the two others no longer know each other")
	}
}

// TestNoticeIsDismissed: a notice stays until the user says that it was seen,
// and only that one goes.
func TestNoticeIsDismissed(t *testing.T) {
	d := startDevice(t, "alpha",
		node.Problem{Level: node.StateError, Kind: "vault-tampered", Folder: "f", Message: "does not open", Action: "dismiss"},
		node.Problem{Level: node.StateError, Kind: "vault-tampered", Folder: "g", Message: "does not open", Action: "dismiss"})
	var res map[string]int
	d.do("POST", "/problems/dismiss", DismissRequest{Kind: "self-revoked"}, &res)
	if res["removed"] != 0 {
		t.Errorf("%d notices dismissed, of a kind that is not shown", res["removed"])
	}
	d.do("POST", "/problems/dismiss", DismissRequest{Kind: "vault-tampered", Folder: "f"}, &res)
	if p := d.problem("vault-tampered"); res["removed"] != 1 || p == nil || p.Folder != "g" {
		t.Errorf("%d notices dismissed, still shown: %+v", res["removed"], p)
	}
	d.refused("POST", "/problems/dismiss", DismissRequest{Kind: "vault-tampered", Source: "nobody"})
	d.do("POST", "/problems/dismiss", DismissRequest{Kind: "vault-tampered", Source: d.id}, &res)
	if res["removed"] != 1 || d.problem("vault-tampered") != nil {
		t.Errorf("%d notices of this device dismissed, still shown: %+v", res["removed"], d.problem("vault-tampered"))
	}
}

// TestDeviceDeclaredByHand: POST /devices is what makes a device known without
// a code: with the trust given, never more.
func TestDeviceDeclaredByHand(t *testing.T) {
	a, node := startDevice(t, "alpha"), startDevice(t, "vps")
	a.refused("POST", "/devices", DeviceRequest{ID: node.id, Trust: "somewhat"})
	a.refused("POST", "/devices", DeviceRequest{ID: "ABCD"})
	if a.knows(node) != nil {
		t.Fatal("a refused request made the device known")
	}
	a.do("POST", "/devices", DeviceRequest{ID: node.id, Name: "vps", Addresses: node.n.ListenAddrs(), Trust: "untrusted"}, nil)
	node.do("POST", "/devices", DeviceRequest{ID: a.id, Name: "alpha"}, nil)
	s := a.knows(node)
	if s == nil || s.Trust != "untrusted" || s.Name != "vps" || !slices.Equal(s.Addresses, node.n.ListenAddrs()) {
		t.Fatalf("the device: %+v", s)
	}
	a.until("connected", func() bool { s := a.knows(node); return s != nil && s.Connected })
}

// TestDiscoveredDeviceIsDialled: on Android the host looks for the devices of
// the local network, and tells where they are.
func TestDiscoveredDeviceIsDialled(t *testing.T) {
	phone, pc := startDevice(t, "phone"), startDevice(t, "pc")
	phone.do("POST", "/devices", DeviceRequest{ID: pc.id}, nil) // no address
	pc.do("POST", "/devices", DeviceRequest{ID: phone.id}, nil)
	host, port, err := net.SplitHostPort(pc.n.ListenAddrs()[0])
	if err != nil {
		t.Fatal(err)
	}
	number, _ := strconv.Atoi(port)
	phone.refused("POST", "/discovered", FoundRequest{Device: "nobody", Host: host, Port: number})
	phone.do("POST", "/discovered", FoundRequest{Device: pc.id, Host: host, Port: number}, nil)
	phone.until("connected", func() bool { s := phone.knows(pc); return s != nil && s.Connected })
}

// TestPairingCodeIsUsedOnceAndCancelled: a code shown on the screen gives
// access to the group: once, and no longer when it is cancelled.
func TestPairingCodeIsUsedOnceAndCancelled(t *testing.T) {
	a, b, c := startDevice(t, "alpha"), startDevice(t, "beta"), startDevice(t, "gamma")
	a.do("POST", "/folders", FolderRequest{ID: "f", Path: a.folder}, nil)
	var offer node.PairingOffer
	a.do("POST", "/pairing", PairingRequest{Trust: "trusted", Folders: []string{"f"}}, &offer)
	b.refused("POST", "/pairing/adopt", PairingUseRequest{Payload: offer.Payload})
	b.do("POST", "/pairing/use", PairingUseRequest{Payload: offer.Payload}, nil)
	if a.knows(b) == nil || b.knows(a) == nil {
		t.Fatal("paired, the devices do not know each other")
	}
	a.until("the folder is shared with beta", func() bool { return slices.Equal(a.status().Devices, []string{b.id}) })
	b.until("the folder is offered to beta", func() bool {
		var s node.Status
		b.do("GET", "/status", nil, &s)
		return len(s.Offered) == 1 && s.Offered[0].ID == "f"
	})
	b.do("POST", "/offered/f/ignore", nil, nil)
	var s node.Status
	if b.do("GET", "/status", nil, &s); len(s.Offered) != 0 || len(s.Ignored) != 1 {
		t.Errorf("once ignored: offered %v, ignored %v", s.Offered, s.Ignored)
	}

	c.refused("POST", "/pairing/use", PairingUseRequest{Payload: offer.Payload})
	a.do("POST", "/pairing", nil, &offer)
	a.do("DELETE", "/pairing", nil, nil)
	c.refused("POST", "/pairing/use", PairingUseRequest{Payload: offer.Payload})
	if a.knows(c) != nil {
		t.Error("a used or cancelled code let a device in")
	}
}

// TestSheetGivesTheFilesBack: the text of a recovery sheet and an untrusted
// node are enough for a new device; the sheet says no more once the key is
// renewed.
func TestSheetGivesTheFilesBack(t *testing.T) {
	a, vps, heir := startDevice(t, "alpha"), startDevice(t, "vps"), startDevice(t, "new")
	a.write("will.txt", "to be found again")
	a.do("POST", "/folders", FolderRequest{ID: "f", Label: "Papers", Path: a.folder}, nil)
	a.adopt(vps, "untrusted", "f")
	vps.until("the vault is complete", func() bool {
		v := vps.status().Vault
		return v != nil && v.Entries == 1 && v.Needed == 0
	})
	a.until("a sheet is asked for", func() bool { return a.problem("no-recovery-sheet") != nil })
	var sheet node.RecoverySheet
	a.do("POST", "/recovery-sheet", nil, &sheet)
	if a.problem("no-recovery-sheet") != nil {
		t.Error("a sheet is still asked for")
	}

	// The new device only knows the node: the file comes from there.
	target := filepath.Join(filepath.Dir(heir.folder), "restored")
	heir.refused("POST", "/restore", RestoreRequest{Sheet: "not a sheet", Dir: target})
	var res node.RestoreResult
	heir.do("POST", "/restore", RestoreRequest{Sheet: sheet.Text, Dir: target}, &res)
	heir.until("the file is back", func() bool {
		b, _ := os.ReadFile(filepath.Join(res.Folders["f"], "will.txt"))
		return string(b) == "to be found again"
	})
	if heir.knows(a) != nil {
		t.Error("the new device knows the one that has the files")
	}
	var key map[string]uint32
	heir.do("POST", "/folders/f/rotate-key", nil, &key)
	if st := heir.status(); key["generation"] < 2 || st.KeyGeneration != key["generation"] {
		t.Errorf("key renewed: generation %d, the folder has %d", key["generation"], st.KeyGeneration)
	}
}

// TestNetworkOrders: what a phone says of its network, and what the user
// allows on it, decide what leaves.
func TestNetworkOrders(t *testing.T) {
	phone, pc := startDevice(t, "phone"), startDevice(t, "pc")
	phone.adopt(pc, "trusted")
	phone.do("POST", "/network", NetworkRequest{Network: "metered"}, nil)
	phone.refused("POST", "/network", NetworkRequest{Network: "pigeon"})
	phone.write("photo.jpg", strings.Repeat("large ", 1000))
	phone.do("POST", "/folders", FolderRequest{ID: "f", Path: phone.folder, Devices: []string{pc.id}, Network: "wifi-only"}, nil)
	pc.do("POST", "/folders", FolderRequest{ID: "f", Path: pc.folder, Devices: []string{phone.id}}, nil)
	phone.until("the photo is scanned", func() bool { return phone.status().LocalFiles == 1 })
	if st := phone.status(); !st.WaitingNetwork || st.Network != "wifi-only" {
		t.Errorf("on mobile data: network %q, waiting %v", st.Network, st.WaitingNetwork)
	}
	phone.until("connected", func() bool { s := phone.knows(pc); return s != nil && s.Connected })

	limit := int64(1000)
	phone.do("POST", "/folders/f/network", NetworkRequest{Network: "any", MobileMaxFileSize: &limit}, nil)
	phone.write("note.txt", "small")
	phone.do("POST", "/folders/f/rescan", nil, nil)
	pc.until("the small file came", func() bool { return pc.files()["note.txt"] == "small" })
	if _, came := pc.files()["photo.jpg"]; came {
		t.Error("a file over the limit left on mobile data")
	}
	if st := phone.status(); st.SizeLimit != limit {
		t.Errorf("the limit in force is %d", st.SizeLimit)
	}

	phone.refused("POST", "/mobile-data", MobileDataRequest{Cap: -1})
	var used node.MobileData
	phone.do("POST", "/mobile-data", MobileDataRequest{Cap: 1}, &used)
	if used.Cap != 1 {
		t.Errorf("monthly cap: %+v", used)
	}
	phone.until("the cap is reached", func() bool { return phone.problem("mobile-data-cap") != nil })
	phone.do("POST", "/network", NetworkRequest{Network: "unmetered"}, nil)
	pc.until("the photo came", func() bool { return len(pc.files()["photo.jpg"]) == 6000 })
	phone.until("there is nothing left to exchange", func() bool {
		var ex node.Exchange
		phone.do("GET", "/exchanged", nil, &ex)
		return ex.Done
	})
}

// TestEventsAreFollowed: an interface that reads the events gets those it
// missed, then each one as it happens.
func TestEventsAreFollowed(t *testing.T) {
	d := startDevice(t, "alpha")
	d.do("POST", "/folders", FolderRequest{ID: "before", Path: d.folder}, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	var got []string
	last := int64(0)
	err := d.c.Events(ctx, 0, true, func(_ []byte, e node.Event) bool {
		if e.ID <= last {
			t.Errorf("event %d after %d", e.ID, last)
		}
		last = e.ID
		if e.Type != "folder-added" && e.Type != "folder-removed" {
			return true
		}
		if got = append(got, e.Type+" "+e.Folder); len(got) == 1 {
			// Something happens while the events are read.
			go d.c.Do(ctx, "DELETE", "/folders/before", nil, nil)
		}
		return len(got) < 2
	})
	if err != nil || !slices.Equal(got, []string{"folder-added before", "folder-removed before"}) {
		t.Fatalf("events: %q, %v", got, err)
	}
	var again []int64
	if err := d.c.Events(ctx, last-1, false, func(_ []byte, e node.Event) bool { again = append(again, e.ID); return true }); err != nil || len(again) == 0 || again[0] != last {
		t.Errorf("from event %d: %v, %v", last, again, err)
	}
}
