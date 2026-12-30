package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"hlekkr/core/api"
	"hlekkr/core/brand"
	"hlekkr/core/config"
	"hlekkr/core/node"
	"hlekkr/core/protocol"
)

// Every command that changes something is run here against real nodes, and
// judged by what it did: a command that says "done" and did nothing, or did
// something else, is the kind of fault its own output hides.

// station is a node with its API, and the commands typed on it.
type station struct {
	t      *testing.T
	n      *node.Node
	socket string
	dir    string
	folder string // where its folder "f" is
}

// newStation starts a node with the notices it had when it was stopped.
func newStation(t *testing.T, name string, notices ...node.Problem) *station {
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
	run, err := os.MkdirTemp("", "ctl")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(run) })
	s := &station{t: t, n: n, socket: filepath.Join(run, "s"), dir: dir, folder: filepath.Join(dir, "f")}
	ctx, stop := context.WithCancel(context.Background())
	served := make(chan error, 1)
	go func() { served <- api.Serve(ctx, n, s.socket) }()
	t.Cleanup(func() {
		stop()
		if err := <-served; err != nil {
			t.Errorf("API of %s: %v", name, err)
		}
	})
	s.until("answers", func() bool { _, err := s.typed("status"); return err == nil })
	return s
}

// typed runs a command line and returns what it prints.
func (s *station) typed(args ...string) (string, error) {
	var out bytes.Buffer
	err := run(append([]string{"--socket", s.socket}, args...), strings.NewReader(""), &out, io.Discard)
	return out.String(), err
}

// ctl runs a command that must succeed.
func (s *station) ctl(args ...string) string {
	s.t.Helper()
	out, err := s.typed(args...)
	if err != nil {
		s.t.Fatalf("%s: %q: %v", s.n.Name(), args, err)
	}
	return out
}

// read runs a command that prints JSON.
func (s *station) read(v any, args ...string) {
	s.t.Helper()
	if out := s.ctl(append([]string{"--json"}, args...)...); json.Unmarshal([]byte(out), v) != nil {
		s.t.Fatalf("%s: %q: %s", s.n.Name(), args, out)
	}
}

func (s *station) refuses(args ...string) {
	s.t.Helper()
	if out, err := s.typed(args...); err == nil {
		s.t.Errorf("%s: %q: accepted, %s", s.n.Name(), args, out)
	}
}

func (s *station) until(what string, cond func() bool) {
	s.t.Helper()
	for deadline := time.Now().Add(60 * time.Second); !cond(); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			s.t.Fatalf("%s: not reached: %s", s.n.Name(), what)
		}
	}
}

func (s *station) write(name, content string) {
	s.t.Helper()
	if err := os.MkdirAll(s.folder, 0o755); err != nil {
		s.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(s.folder, name), []byte(content), 0o644); err != nil {
		s.t.Fatal(err)
	}
}

// files is what the user sees in the folder.
func (s *station) files() map[string]string {
	out := map[string]string{}
	entries, _ := os.ReadDir(s.folder)
	for _, e := range entries {
		if b, err := os.ReadFile(filepath.Join(s.folder, e.Name())); err == nil {
			out[e.Name()] = string(b)
		}
	}
	return out
}

// state is what the station says of its folder. While the folder is opened
// again, for having been shared with another device for instance, it is not
// found.
func (s *station) state() (f node.FolderStatus) {
	s.t.Helper()
	s.until("the folder is found", func() bool {
		f = node.FolderStatus{}
		out, err := s.typed("--json", "folder", "f")
		return err == nil && json.Unmarshal([]byte(out), &f) == nil
	})
	return f
}

func (s *station) knows(name string) *node.DeviceStatus {
	s.t.Helper()
	var list []node.DeviceStatus
	s.read(&list, "devices")
	for _, d := range list {
		if d.Name == name {
			return &d
		}
	}
	return nil
}

// adopts pairs a new station: a string shown there is used here.
func (s *station) adopts(joining *station, options ...string) {
	s.t.Helper()
	var offer node.PairingOffer
	joining.read(&offer, "join")
	s.ctl(append([]string{"adopt", offer.Payload}, options...)...)
}

// hasVault waits until this node keeps the one file of the folder.
func (s *station) hasVault() {
	s.t.Helper()
	s.until("the vault is complete", func() bool { v := s.state().Vault; return v != nil && v.Entries == 1 && v.Needed == 0 })
}

// TestFolderCommands: folder add, pause, resume, unshare, share and remove,
// and rescan, by their effect on two stations.
func TestFolderCommands(t *testing.T) {
	a, b := newStation(t, "alpha"), newStation(t, "beta")
	a.adopts(b)
	a.write("one.txt", "1")
	a.write("one.tmp", "excluded")
	a.ctl("folder", "add", "f", a.folder, "--label", "Documents", "--device", "beta", "--ignore", "*.tmp")
	b.ctl("folder", "add", "f", b.folder, "--device", "alpha", "--type", "receiveonly")
	b.until("the file came", func() bool { return b.files()["one.txt"] == "1" })
	if st := a.state(); st.Label != "Documents" || !slices.Equal(st.Devices, []string{b.n.ID().String()}) {
		t.Errorf("on alpha: label %q, devices %v", st.Label, st.Devices)
	}
	if st := b.state(); st.Type != "receiveonly" {
		t.Errorf("on beta: type %q", st.Type)
	}

	a.ctl("folder", "pause", "f")
	a.write("two.txt", "2")
	if !a.state().Paused {
		t.Fatal("the folder is not paused")
	}
	b.ctl("rescan", "f")
	if _, came := b.files()["two.txt"]; came {
		t.Error("a paused folder gives its files")
	}
	a.ctl("folder", "resume", "f")
	b.until("the second file came", func() bool { return b.files()["two.txt"] == "2" })

	a.ctl("folder", "unshare", "f", "beta")
	if st := a.state(); len(st.Devices) != 0 {
		t.Errorf("still shared with %v", st.Devices)
	}
	a.write("three.txt", "3")
	a.ctl("rescan", "f")
	a.until("the third file is noted", func() bool { return a.state().LocalFiles == 3 })
	if _, came := b.files()["three.txt"]; came {
		t.Error("a file came although the folder is no longer shared")
	}
	a.ctl("folder", "share", "f", "beta")
	b.until("the third file came", func() bool { return b.files()["three.txt"] == "3" })
	if _, came := b.files()["one.tmp"]; came {
		t.Error("an excluded file came")
	}

	had := a.files()
	a.ctl("folder", "remove", "f")
	a.refuses("folder", "f")
	a.refuses("folder", "remove", "f")
	if left := a.files(); len(had) != 4 || !maps.Equal(left, had) {
		t.Errorf("once the folder is removed: %q, had %q", left, had)
	}
}

// TestRescanCommand: the folder is read again when asked, also when the watch
// has seen nothing.
func TestRescanCommand(t *testing.T) {
	s := newStation(t, "alpha")
	s.write("one.txt", "1")
	s.ctl("folder", "add", "f", s.folder)
	s.until("the folder is at rest", func() bool {
		st := s.state()
		return st.LocalFiles == 1 && time.Since(st.LastScan) > 2*time.Second
	})
	last := s.state().LastScan
	s.ctl("rescan", "f")
	s.until("a new scan", func() bool { return s.state().LastScan.After(last) })
	s.refuses("rescan", "none")
}

// TestResolveKeepsWhatIsAsked: each choice, on its own conflict.
func TestResolveKeepsWhatIsAsked(t *testing.T) {
	s := newStation(t, "alpha")
	suffix := brand.ConflictMarker + "ABCDEFG-20260101-120000.txt"
	for _, name := range []string{"original", "conflict", "both"} {
		s.write(name+".txt", "mine")
		s.write(name+suffix, "theirs")
	}
	s.ctl("folder", "add", "f", s.folder)
	conflicts := func() (list []node.Conflict) { s.read(&list, "conflicts", "f"); return list }
	s.until("the conflicts are listed", func() bool { return len(conflicts()) == 3 })
	s.refuses("resolve", "f", "--keep", "newest", "--", "both"+suffix)
	s.refuses("resolve", "f", "--", "both"+suffix)
	var kept map[string]string
	for _, choice := range []string{"original", "conflict", "both"} {
		s.read(&kept, "resolve", "f", "--keep", choice, "--", choice+suffix)
	}
	want := map[string]string{"original.txt": "mine", "conflict.txt": "theirs", "both.txt": "mine", kept["kept"]: "theirs"}
	if got := s.files(); len(want) != 4 || !maps.Equal(got, want) {
		t.Errorf("in the folder: %q, want %q", got, want)
	}
	s.until("no conflict is left", func() bool { return len(conflicts()) == 0 })
}

// TestConfirmDeletionsCommand: the deletions that wait go once confirmed.
func TestConfirmDeletionsCommand(t *testing.T) {
	const files, deleted = 40, 30
	a, b := newStation(t, "alpha"), newStation(t, "beta")
	a.adopts(b)
	name := func(i int) string { return fmt.Sprintf("%02d.txt", i) }
	for i := range files {
		a.write(name(i), "content of "+name(i))
	}
	a.ctl("folder", "add", "f", a.folder, "--device", "beta")
	b.ctl("folder", "add", "f", b.folder, "--device", "alpha")
	b.until("the files came", func() bool { return len(b.files()) == files })
	b.refuses("confirm-deletions", "f")
	for i := range deleted {
		if err := os.Remove(filepath.Join(a.folder, name(i))); err != nil {
			t.Fatal(err)
		}
	}
	a.ctl("rescan", "f")
	b.until("the deletions wait", func() bool { return b.state().PendingDeletions == deleted })
	if n := len(b.files()); n != files {
		t.Fatalf("%d files left before the confirmation", n)
	}
	b.ctl("confirm-deletions", "f")
	b.until("the deletions are applied", func() bool { return len(b.files()) == files-deleted })
}

// TestDeviceCommands: device add makes a device known; device remove also
// takes it out of the group.
func TestDeviceCommands(t *testing.T) {
	a, b, phone := newStation(t, "alpha"), newStation(t, "beta"), newStation(t, "phone")
	a.adopts(b)
	a.ctl("device", "add", phone.n.ID().String(), "--name", "phone", "--addr", phone.n.ListenAddrs()[0], "--trust", "trusted")
	phone.ctl("device", "add", a.n.ID().String(), "--name", "alpha")
	a.until("the phone is connected", func() bool { d := a.knows("phone"); return d != nil && d.Connected })
	a.ctl("device", "add", newStation(t, "vps").n.ID().String(), "--name", "vps", "--trust", "untrusted")
	if d := a.knows("vps"); d == nil || d.Trust != "untrusted" {
		t.Errorf("a device added as untrusted: %+v", d)
	}
	b.until("beta hears of the phone", func() bool { return b.knows("phone") != nil })

	a.ctl("device", "remove", "phone")
	if a.knows("phone") != nil {
		t.Error("alpha still knows the phone")
	}
	b.until("beta forgets the phone", func() bool { return b.knows("phone") == nil })
	if a.knows("beta") == nil || b.knows("alpha") == nil {
		t.Error("the two others no longer know each other")
	}
	a.refuses("device", "remove", "phone")

	// One that was never here goes by its full identifier, not by the beginning
	// of it: the others may know it.
	lost := newStation(t, "lost").n.ID().String()
	a.refuses("device", "remove", lost[:9])
	if out := a.ctl("device", "remove", lost); !strings.Contains(out, "pas connu ici") {
		t.Errorf("a device that is not known here: %s", out)
	}
	b.until("beta no longer accepts the lost device", func() bool {
		_, err := b.typed("device", "add", lost, "--name", "lost")
		return err != nil
	})
}

// TestPairCommands: a string shown by pair lets one device in; pair cancel
// makes it useless; a folder offered is ignored when asked.
func TestPairCommands(t *testing.T) {
	a, b, c := newStation(t, "alpha"), newStation(t, "beta"), newStation(t, "gamma")
	a.ctl("folder", "add", "f", a.folder)
	var offer node.PairingOffer
	a.read(&offer, "pair", "--folder", "f")
	b.ctl("pair", offer.Payload)
	if d := a.knows("beta"); d == nil || d.Trust != "trusted" {
		t.Fatalf("beta, on alpha: %+v", d)
	}
	a.until("the folder is shared with beta", func() bool { return slices.Equal(a.state().Devices, []string{b.n.ID().String()}) })
	status := func() (st node.Status) { b.read(&st, "status"); return st }
	b.until("the folder is offered", func() bool { return len(status().Offered) == 1 })
	b.ctl("folder", "ignore", "f")
	if st := status(); len(st.Offered) != 0 || len(st.Ignored) != 1 {
		t.Errorf("once ignored: offered %v, ignored %v", st.Offered, st.Ignored)
	}

	c.refuses("pair", offer.Payload)
	a.read(&offer, "pair")
	a.ctl("pair", "cancel")
	c.refuses("pair", offer.Payload)
	if a.knows("gamma") != nil {
		t.Error("a used or cancelled string let a device in")
	}
}

// TestSheetCommands: recovery-sheet prints what restore reads, and rotate-key
// changes the key it covers.
func TestSheetCommands(t *testing.T) {
	a, vps, heir := newStation(t, "alpha"), newStation(t, "vps"), newStation(t, "new")
	a.write("will.txt", "to be found again")
	a.ctl("folder", "add", "f", a.folder)
	a.adopts(vps, "--trust", "untrusted", "--folder", "f")
	if d := a.knows("vps"); d == nil || d.Trust != "untrusted" {
		t.Fatalf("the node, on alpha: %+v", d)
	}
	vps.hasVault()
	var sheet node.RecoverySheet
	a.read(&sheet, "recovery-sheet")

	// The new device only knows the node: the file comes from there.
	file, target := filepath.Join(heir.dir, "sheet.txt"), filepath.Join(heir.dir, "restored")
	if err := os.WriteFile(file, []byte(sheet.Text), 0o600); err != nil {
		t.Fatal(err)
	}
	var res node.RestoreResult
	heir.read(&res, "restore", file, target)
	if !strings.HasPrefix(res.Folders["f"], target+string(filepath.Separator)) {
		t.Errorf("restored in %q, asked in %q", res.Folders["f"], target)
	}
	heir.until("the file is back", func() bool {
		b, _ := os.ReadFile(filepath.Join(res.Folders["f"], "will.txt"))
		return string(b) == "to be found again"
	})
	before := heir.state().KeyGeneration
	heir.ctl("rotate-key", "f")
	if after := heir.state().KeyGeneration; after <= before {
		t.Errorf("rotate-key: generation %d, was %d", after, before)
	}
}

// TestDismissCommand: the warning named goes, not the others.
func TestDismissCommand(t *testing.T) {
	notice := node.Problem{Level: node.StateError, Kind: "vault-tampered", Message: "does not open", Action: "dismiss"}
	f, g := notice, notice
	f.Folder, g.Folder = "f", "g"
	s := newStation(t, "alpha", f, g)
	s.ctl("dismiss", "vault-tampered", "--folder", "f")
	var left []string
	var st node.Status
	s.read(&st, "status")
	for _, p := range st.Problems {
		left = append(left, p.Kind+" "+p.Folder)
	}
	if !slices.Equal(left, []string{"vault-tampered g"}) {
		t.Errorf("still shown: %q", left)
	}
}

// TestNodeCommands: a vault removed on an untrusted node is not taken back
// before it is asked for, and the answer says how. It then has what it had. A
// folder still needs a path everywhere else.
func TestNodeCommands(t *testing.T) {
	a, vps := newStation(t, "alpha"), newStation(t, "vps")
	a.write("one.txt", "1")
	a.ctl("folder", "add", "f", a.folder)
	a.adopts(vps, "--trust", "untrusted", "--folder", "f")
	entries := func() int {
		if v := vps.state().Vault; v != nil && v.Needed == 0 {
			return v.Entries
		}
		return 0
	}
	vps.until("the vault is complete", func() bool { return entries() == 1 })

	const again = brand.CLIName + " folder add f"
	if out := vps.ctl("folder", "remove", "f"); !strings.Contains(out, again) || !strings.Contains(out, "copies chiffrées") {
		t.Errorf("answer to the removal: %s", out)
	}
	if out := vps.ctl("status"); !strings.Contains(out, "f (f)") || strings.Contains(out, "CHEMIN") {
		t.Errorf("state of the node: %s", out)
	}
	vps.refuses("folder", "add", "other")
	vps.refuses("folder", "add", "f", "--label", "x")
	a.refuses("folder", "add", "f2")
	vps.ctl("folder", "add", "f")
	if n := entries(); n != 1 {
		t.Errorf("%d entries found again, want 1", n)
	}
	a.write("two.txt", "2")
	a.ctl("rescan", "f")
	vps.until("the second file came", func() bool { return entries() == 2 })
	if out := a.ctl("folder", "remove", "f"); strings.Contains(out, "chiffrées") {
		t.Errorf("answer to the removal on a trusted device: %s", out)
	}
}
