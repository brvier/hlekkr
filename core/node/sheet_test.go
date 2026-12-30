package node

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"hlekkr/core/config"
	"hlekkr/core/identity"
	"hlekkr/core/model"
	"hlekkr/core/pairing"
	"hlekkr/core/protocol"
	"hlekkr/core/protocol/pb"
	"hlekkr/core/vault"
)

// newBackup makes a device whose folders are kept by an untrusted node. Each
// folder has one file, <id>.txt, which says "content of <id>".
func newBackup(t *testing.T, folders ...config.Folder) (a, node *tnode) {
	t.Helper()
	a, node = newTestNode(t, "alpha"), newTestNode(t, "vault")
	var ids []string
	for _, f := range folders {
		f.Path = filepath.Join(a.dir, "folders", f.ID)
		os.MkdirAll(f.Path, 0o755)
		if err := os.WriteFile(filepath.Join(f.Path, f.ID+".txt"), []byte("content of "+f.ID), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := a.AddFolder(f); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, f.ID)
	}
	keepOnNode(t, a, node, ids...)
	return a, node
}

// keepOnNode has a adopt an untrusted node, and waits until the node keeps
// the folders.
func keepOnNode(t *testing.T, a, node *tnode, folders ...string) {
	t.Helper()
	join, err := node.CreatePairing(pairing.KindJoin, pairing.Grant{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.UsePairing(context.Background(), join.Payload, pairing.Grant{Trust: "untrusted", Folders: folders}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "vaults complete on "+node.Name(), 60*time.Second, func() bool {
		for _, id := range folders {
			if st, err := node.Folder(id); err != nil || st.Vault == nil || st.Vault.Entries == 0 || st.Vault.Needed != 0 {
				return false
			}
		}
		return true
	})
}

// printSheet makes a recovery sheet on a and waits until the node knows it.
func printSheet(t *testing.T, a, node *tnode) string {
	t.Helper()
	sheet, err := a.CreateRecoverySheet()
	if err != nil {
		t.Fatal(err)
	}
	records := a.recoveryRecords()
	waitFor(t, "record on "+node.Name(), 20*time.Second, func() bool { return len(node.recoveryRecords()) == len(records) })
	return sheet.Text
}

// nextRun starts a stopped node again, with what it left on the disk.
func nextRun(t *testing.T, old *tnode) *tnode {
	t.Helper()
	n, err := New(Options{Paths: old.paths, Log: quietLog(), DialBackoffMax: 200 * time.Millisecond,
		Session: protocol.SessionOptions{PingInterval: time.Second}})
	if err != nil {
		t.Fatal(err)
	}
	if err := n.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(n.Stop)
	return &tnode{Node: n, dir: old.dir, folder: old.folder}
}

// findAgain gives n the address of a node started again.
func findAgain(t *testing.T, n, node *tnode) {
	t.Helper()
	if err := n.AddPeer(config.Peer{ID: node.ID().String(), Name: node.Name(), Addresses: node.ListenAddrs(), Trust: trustOfPeer(n, node.ID())}); err != nil {
		t.Fatal(err)
	}
}

// restoredFile waits until a restored folder holds its file.
func restoredFile(t *testing.T, res RestoreResult, folder string) {
	t.Helper()
	path := filepath.Join(res.Folders[folder], folder+".txt")
	waitFor(t, path, 60*time.Second, func() bool { return readFile(path) == "content of "+folder })
}

func keptSecret(t *testing.T, n *tnode) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(n.paths.StateDir, restoreSecret))
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return b
}

// TestRestoreFromACopiedSheet: a sheet typed back with one wrong character in
// a folder key restores everything, the folders that have the same name each
// in a directory of its own. With two, nothing is started.
func TestRestoreFromACopiedSheet(t *testing.T) {
	a, node := newBackup(t, config.Folder{ID: "camera-a", Label: "Photos"}, config.Folder{ID: "camera-b", Label: "Photos"})
	text := printSheet(t, a, node)
	a.Stop()
	os.RemoveAll(a.dir)

	wrong := func(s string, i int) string {
		c := "A"
		if s[i] == 'A' {
			c = "B"
		}
		return s[:i] + c + s[i+1:]
	}
	at := len(vault.SheetPrefix) + 110 // in the key of the first folder

	d := newTestNode(t, "new")
	target := filepath.Join(d.dir, "restore")
	if _, err := d.Restore(wrong(wrong(text, at), at+9), target); err == nil {
		t.Fatal("a sheet with two wrong characters was accepted")
	}
	if cfg := d.Config(); len(cfg.Folders)+len(cfg.Peers) != 0 || hasProblem(d, "restore-pending") || len(keptSecret(t, d)) != 0 {
		t.Fatalf("a refused sheet left something behind: %+v", cfg)
	}
	res, err := d.Restore(vault.SheetLayout(wrong(text, at)), target)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(res.Warnings, []string{"sheet-corrected"}) {
		t.Errorf("warnings %q", res.Warnings)
	}
	if res.Folders["camera-a"] != filepath.Join(target, "Photos") || res.Folders["camera-b"] != filepath.Join(target, "Photos (2)") {
		t.Errorf("directories %v", res.Folders)
	}
	restoredFile(t, res, "camera-a")
	restoredFile(t, res, "camera-b")
	for _, id := range []string{"camera-a", "camera-b"} {
		if st, err := node.Folder(id); err != nil || st.Vault.Entries != 1 {
			t.Errorf("%s on the node: %+v, %v", id, st.Vault, err)
		}
	}
	waitFor(t, "end of the restoration", 20*time.Second, func() bool { return !hasProblem(d, "restore-pending") && len(keptSecret(t, d)) == 0 })
	if hasProblem(d, "no-recovery-sheet") {
		t.Error("the sheet that has just been used is said to be missing")
	}
}

// TestRestoreUsedAgain: the same sheet finishes a restoration that was cut
// short, leaves the folders already there as they are, and never touches a
// folder that is not its own.
func TestRestoreUsedAgain(t *testing.T) {
	a, node := newBackup(t, config.Folder{ID: "docs", Label: "Documents"}, config.Folder{ID: "pics", Label: "Images"})
	text := printSheet(t, a, node)

	d := newTestNode(t, "new")
	target := filepath.Join(d.dir, "restore")
	res, err := d.Restore(text, target)
	if err != nil {
		t.Fatal(err)
	}
	restoredFile(t, res, "docs")
	restoredFile(t, res, "pics")
	// As if the device had stopped before the second folder: its directory is
	// there, with nothing of the user in it.
	if err := d.RemoveFolder("pics"); err != nil {
		t.Fatal(err)
	}
	os.Remove(filepath.Join(res.Folders["pics"], "pics.txt"))
	written := filepath.Join(res.Folders["docs"], "written-since.txt")
	os.WriteFile(written, []byte("mine"), 0o644)
	again, err := d.Restore(text, target)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(again.Present, []string{"docs"}) || len(again.Folders) != 1 || again.Folders["pics"] != res.Folders["pics"] {
		t.Fatalf("second restoration: %+v", again)
	}
	restoredFile(t, again, "pics")
	if fc, _ := d.Config().Folder("docs"); fc.Path != res.Folders["docs"] || readFile(written) != "mine" {
		t.Errorf("the folder already there changed: %+v", fc)
	}
	waitFor(t, "end of the restoration", 20*time.Second, func() bool { return !hasProblem(d, "restore-pending") })

	// Another folder that happens to have the same ID, with a key of its own.
	e := newTestNode(t, "other")
	if err := e.AddFolder(config.Folder{ID: "docs", Path: e.folder}); err != nil {
		t.Fatal(err)
	}
	key := e.folderKeysPB("docs")
	if res, err := e.Restore(text, filepath.Join(e.dir, "restore")); err == nil {
		t.Fatalf("restored over another folder: %+v", res)
	}
	if got := e.folderKeysPB("docs"); len(got) != 1 || !bytes.Equal(got[0].Key, key[0].Key) || len(e.Config().Folders) != 1 {
		t.Error("the key of another folder was mixed with those of the sheet")
	}

	// The node itself must never get the keys.
	if _, err := node.Restore(text, filepath.Join(node.dir, "restore")); err == nil {
		t.Error("restored on an untrusted node")
	}
	if node.FolderKeyGeneration("docs") != 0 || node.FolderKeyGeneration("pics") != 0 {
		t.Error("the untrusted node holds a folder key")
	}
}

// readOnlySecrets is a storage of secrets that can stop taking any.
type readOnlySecrets struct {
	identity.SecretStore
	on atomic.Bool
}

func (s *readOnlySecrets) Save(name string, b []byte) error {
	if s.on.Load() {
		return errors.New("no space left on device")
	}
	return s.SecretStore.Save(name, b)
}

// TestRestoreThatCannotBeNoted: a restoration whose secret cannot be written
// does not start, and nothing says that it waits. The same sheet restores once
// there is room.
func TestRestoreThatCannotBeNoted(t *testing.T) {
	a, node := newBackup(t, config.Folder{ID: "docs", Label: "Documents"})
	text := printSheet(t, a, node)
	secrets := &readOnlySecrets{}
	d := newTestNodeWith(t, "new", func(o *Options) {
		secrets.SecretStore = identity.FileStore{Dir: o.Paths.StateDir}
		o.Secrets = secrets
	})
	secrets.on.Store(true)
	if _, err := d.Restore(text, filepath.Join(d.dir, "restore")); err == nil {
		t.Fatal("a restoration that a restart would forget has started")
	}
	if cfg := d.Config(); len(cfg.Folders)+len(cfg.Peers) != 0 || hasProblem(d, "restore-pending") {
		t.Errorf("waits for a node all the same: %+v, %+v", cfg, d.Status().Problems)
	}
	secrets.on.Store(false)
	res, err := d.Restore(text, filepath.Join(d.dir, "restore"))
	if err != nil {
		t.Fatal(err)
	}
	restoredFile(t, res, "docs")
}

// TestRestoreWithAnAddressRefusedNow: a sheet gives the addresses of its nodes
// as they were written in the configuration of the device that made it, which
// an earlier version did not check.
func TestRestoreWithAnAddressRefusedNow(t *testing.T) {
	a, node := newBackup(t, config.Folder{ID: "docs", Label: "Documents"})
	sheet, err := vault.DecodeSheet(printSheet(t, a, node))
	if err != nil {
		t.Fatal(err)
	}
	other := identity.ComputeID([]byte("another node"), nil)
	sheet.Nodes[0].Addresses = append([]string{"https://vault.example.net/"}, sheet.Nodes[0].Addresses...)
	sheet.Nodes = append(sheet.Nodes, &pb.SheetNode{DeviceId: other[:], Addresses: []string{"vault.example.net:"}})
	text, err := vault.EncodeSheet(sheet.RecoverySheet)
	if err != nil {
		t.Fatal(err)
	}

	d := newTestNode(t, "new")
	res, err := d.Restore(text, filepath.Join(d.dir, "restore"))
	if err != nil {
		t.Fatal(err)
	}
	restoredFile(t, res, "docs")
	if p, ok := d.Config().Peer(other); !ok || len(p.Addresses) != 0 {
		t.Errorf("a node whose address is not usable: %+v", p)
	}
}

// TestSheetWithTheNewAddressOfANode: the node moved after a first sheet was
// made. The one made since is used on a device where the first was tried.
func TestSheetWithTheNewAddressOfANode(t *testing.T) {
	a, node := newBackup(t, config.Folder{ID: "docs", Label: "Documents"})
	text := printSheet(t, a, node)
	sheet, err := vault.DecodeSheet(text)
	if err != nil {
		t.Fatal(err)
	}
	sheet.Nodes[0].Addresses = []string{"127.0.0.1:1"}
	former, err := vault.EncodeSheet(sheet.RecoverySheet)
	if err != nil {
		t.Fatal(err)
	}

	d := newTestNode(t, "new")
	target := filepath.Join(d.dir, "restore")
	res, err := d.Restore(former, target)
	if err != nil {
		t.Fatal(err)
	}
	d.cfgMu.Lock()
	_, err = d.updateConfig(func(c *config.Config) error {
		p, _ := c.Peer(node.ID())
		p.Addresses = append(p.Addresses, "https://vault.example.net/") // read from the file, it is left there
		return nil
	})
	d.cfgMu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Restore(text, target); err != nil {
		t.Fatal(err)
	}
	restoredFile(t, res, "docs")
}

// TestRestoreIntoAPlaceThatIsRefused: a directory that cannot hold a folder of
// this device is refused before anything is started.
func TestRestoreIntoAPlaceThatIsRefused(t *testing.T) {
	a, node := newBackup(t, config.Folder{ID: "docs", Label: "Documents"})
	text := printSheet(t, a, node)
	d := newTestNode(t, "new")
	if err := d.AddFolder(config.Folder{ID: "other", Path: filepath.Join(d.dir, "other")}); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{filepath.Join(d.dir, "other"), filepath.Join(d.paths.StateDir, "restore")} {
		if _, err := d.Restore(text, dir); err == nil {
			t.Errorf("restored into %s", dir)
		}
		if cfg := d.Config(); len(cfg.Folders) != 1 || len(cfg.Peers) != 0 || len(keptSecret(t, d)) != 0 || d.keyring("docs").Current() != nil {
			t.Fatalf("refused, and started all the same: %+v", cfg)
		}
	}
	res, err := d.Restore(text, filepath.Join(d.dir, "restore"))
	if err != nil {
		t.Fatal(err)
	}
	restoredFile(t, res, "docs")
}

// TestRestoreEnds: a node of the sheet that no longer exists does not keep a
// restoration waiting for ever, nor the secret of the sheet on the disk.
func TestRestoreEnds(t *testing.T) {
	a, node := newBackup(t, config.Folder{ID: "docs", Label: "Documents"})
	gone := newTestNode(t, "gone")
	keepOnNode(t, a, gone, "docs")
	text := printSheet(t, a, node)
	gone.Stop()

	for name, end := range map[string]func(d *tnode){
		"node removed": func(d *tnode) {
			if err := d.RemovePeer(gone.ID()); err != nil {
				t.Fatal(err)
			}
		},
		"dismissed": func(d *tnode) {
			if n := d.Dismiss("restore-pending", "", gone.ID().String()); n != 1 {
				t.Fatalf("%d dismissed", n)
			}
		},
		"all dismissed": func(d *tnode) {
			if n := d.Dismiss("restore-pending", "", ""); n != 1 {
				t.Fatalf("%d dismissed", n)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			d := newTestNode(t, "new")
			res, err := d.Restore(text, filepath.Join(d.dir, "restore"))
			if err != nil {
				t.Fatal(err)
			}
			restoredFile(t, res, "docs")
			pending := func() (out []Problem) {
				for _, p := range d.Status().Problems {
					if p.Kind == "restore-pending" {
						out = append(out, p)
					}
				}
				return out
			}
			waitFor(t, "one node still waited for", 20*time.Second, func() bool { return len(pending()) == 1 })
			// The sheet names no node: the one that came gave its name.
			if p := pending()[0]; p.Device != gone.ID().String() || p.Action != "give-up-node" || len(keptSecret(t, d)) == 0 ||
				!strings.Contains(p.Message, ": "+gone.ID().Short()+" has not accepted") {
				t.Errorf("%+v", p)
			}
			if got, want := d.deviceName(node.ID()), node.Name(); got != want {
				t.Errorf("the node is called %q, not %q", got, want)
			}
			end(d)
			if len(pending()) != 0 || len(keptSecret(t, d)) != 0 {
				t.Fatalf("still waiting: %+v, secret %d bytes", pending(), len(keptSecret(t, d)))
			}
			d.Stop()
			if again := nextRun(t, d); hasProblem(again, "restore-pending") {
				t.Fatal("the restoration came back with a restart")
			}
		})
	}

	// Left by a version that went on waiting for a node removed since.
	d := newTestNode(t, "earlier")
	d.Stop()
	left, _ := json.Marshal(map[string]any{"secret": bytes.Repeat([]byte{1}, 32), "nodes": []string{gone.ID().String()}, "started": time.Now()})
	if err := os.WriteFile(filepath.Join(d.paths.StateDir, restoreSecret), left, 0o600); err != nil {
		t.Fatal(err)
	}
	if d = nextRun(t, d); hasProblem(d, "restore-pending") || len(keptSecret(t, d)) != 0 {
		t.Error("still waits for a node this device does not know")
	}
}

// TestPairingWindowIsNoAcceptance: a node that is being paired takes a
// connection from any device. One that restores does not take it for the
// acceptance of its sheet, and goes on presenting it.
func TestPairingWindowIsNoAcceptance(t *testing.T) {
	a, node := newBackup(t, config.Folder{ID: "docs", Label: "Documents"})
	// A sheet the node has not heard of yet.
	secret, err := vault.NewSecret()
	if err != nil {
		t.Fatal(err)
	}
	id := node.ID()
	sheet := vault.NewSheet(secret, []*pb.SheetFolder{{Id: "docs", Label: "Documents", Keys: a.folderKeysPB("docs")}},
		[]*pb.SheetNode{{DeviceId: id[:], Addresses: node.ListenAddrs()}}, time.Now())
	text, err := vault.EncodeSheet(sheet)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := node.CreatePairing(pairing.KindJoin, pairing.Grant{}); err != nil {
		t.Fatal(err)
	}
	d := newTestNode(t, "new")
	res, err := d.Restore(text, filepath.Join(d.dir, "restore"))
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, "an answer of the node", 60*time.Second, func() bool {
		return hasEvent(d, "device-connected", id) || hasEvent(node, "device-rejected", d.ID())
	})
	waitFor(t, "the end of the connection", 60*time.Second, func() bool { return d.session(id) == nil })
	if !hasProblem(d, "restore-pending") || len(keptSecret(t, d)) == 0 {
		t.Fatal("the restoration was given up")
	}
	rec, err := vault.Record(sheet)
	if err != nil {
		t.Fatal(err)
	}
	node.mergeRecords(rec)
	restoredFile(t, res, "docs")
	waitFor(t, "end of the restoration", 20*time.Second, func() bool { return !hasProblem(d, "restore-pending") })
}

// TestSheetWithoutItsNodes: once the nodes a sheet lists no longer keep a
// folder, the sheet is to be made again, and until then it still restores
// from the node that replaced them if the user gives its address.
func TestSheetWithoutItsNodes(t *testing.T) {
	a, former := newBackup(t, config.Folder{ID: "docs", Label: "Documents"})
	text := printSheet(t, a, former)
	if hasProblem(a, "no-recovery-sheet") {
		t.Fatal("sheet just made, and said to be missing")
	}
	// A second node is no reason to print again: the sheet restores from the
	// first one.
	node := newTestNode(t, "replacement")
	keepOnNode(t, a, node, "docs")
	if hasProblem(a, "no-recovery-sheet") {
		t.Error("a node more, and the sheet is said to be missing")
	}
	if err := a.RemovePeer(former.ID()); err != nil {
		t.Fatal(err)
	}
	former.Stop()
	missing := func() string {
		for _, p := range a.Status().Problems {
			if p.Kind == "no-recovery-sheet" {
				return p.Message
			}
		}
		return ""
	}
	if m := missing(); !strings.Contains(m, "nodes") {
		t.Errorf("the only node of the sheet was replaced: %q", m)
	}
	waitFor(t, "record on the new node", 20*time.Second, func() bool { return len(node.recoveryRecords()) == 1 })

	d := newTestNode(t, "new")
	res, err := d.Restore(text, filepath.Join(d.dir, "restore"))
	if err != nil {
		t.Fatal(err)
	}
	if err := d.AddPeer(config.Peer{ID: node.ID().String(), Name: "replacement", Addresses: node.ListenAddrs(), Trust: "untrusted"}); err != nil {
		t.Fatal(err)
	}
	if err := d.ShareFolder("docs", node.ID()); err != nil {
		t.Fatal(err)
	}
	restoredFile(t, res, "docs")

	// A record of an earlier version does not say which nodes its sheet
	// lists: nothing can be said against it.
	rec := a.recoveryRecords()[0]
	rec.Nodes = nil
	if m := missing(); m != "" {
		t.Errorf("record of an earlier version: %q", m)
	}
}

// TestRestoredDeviceStaysRestored: a node that lost its state still knows
// which devices it only knows through a sheet. They get nothing until they
// present it again.
func TestRestoredDeviceStaysRestored(t *testing.T) {
	a, node := newBackup(t, config.Folder{ID: "docs", Label: "Documents"})
	text := printSheet(t, a, node)
	d := newTestNode(t, "new")
	res, err := d.Restore(text, filepath.Join(d.dir, "restore"))
	if err != nil {
		t.Fatal(err)
	}
	restoredFile(t, res, "docs")
	shares := func() bool {
		fc, ok := node.Config().Folder("docs")
		return ok && slices.Contains(fc.Devices, d.ID().String())
	}
	waitFor(t, "the vault shared with the restored device", 20*time.Second, shares)

	limited := func(when string) {
		t.Helper()
		if !node.isRestored(d.ID()) {
			t.Fatalf("%s: an ordinary trusted device of the node", when)
		}
		node.acceptOffer(d.ID(), "other")
		if _, err := node.runner("other"); err == nil {
			t.Fatalf("%s: a vault was made for it", when)
		}
		rev, err := pairing.Revoke(d.id, a.ID(), time.Now(), nil)
		if err != nil {
			t.Fatal(err)
		}
		node.handleStatements(d.ID(), []*pb.SignedStatement{rev.Signed})
		if !node.Model().IsKnown(a.ID()) {
			t.Fatalf("%s: it revoked a device of the group", when)
		}
	}
	limited("just restored")

	// The state an earlier version left: the limit was only there.
	node.Stop()
	cfg, err := config.Load(node.paths.ConfigFile)
	if err != nil {
		t.Fatal(err)
	}
	p, _ := cfg.Peer(d.ID())
	p.Restored = false
	if err := cfg.Save(node.paths.ConfigFile); err != nil {
		t.Fatal(err)
	}
	node = nextRun(t, node)
	limited("restored by an earlier version")
	if !shares() {
		t.Fatal("restored by an earlier version: lost its vault")
	}

	node.Stop()
	if err := os.Remove(node.statePath()); err != nil {
		t.Fatal(err)
	}
	node = nextRun(t, node)
	limited("state lost")
	if shares() {
		t.Fatal("state lost: the node still shares the vault, without knowing what the sheet opens")
	}

	// alpha gives the node the record of the sheet again, and the sheet
	// opens the vault again.
	findAgain(t, a, node)
	waitFor(t, "record on the node", 30*time.Second, func() bool { return len(node.recoveryRecords()) == 1 })
	findAgain(t, d, node)
	if again, err := d.Restore(text, filepath.Join(d.dir, "restore")); err != nil || !slices.Equal(again.Present, []string{"docs"}) {
		t.Fatalf("%+v, %v", again, err)
	}
	waitFor(t, "the vault shared again", 30*time.Second, shares)
	limited("sheet presented again")
	os.WriteFile(filepath.Join(a.dir, "folders", "docs", "later.txt"), []byte("later"), 0o644)
	a.Rescan("docs")
	waitFor(t, "a later file on the restored device", 60*time.Second, func() bool {
		return readFile(filepath.Join(res.Folders["docs"], "later.txt")) == "later"
	})

	// Announced by the group, it is an ordinary device, and stays one.
	offer, err := a.CreatePairing(pairing.KindPair, pairing.Grant{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.UsePairing(context.Background(), offer.Payload, pairing.Grant{}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the node told by the group", 30*time.Second, func() bool { return !node.isRestored(d.ID()) })
	node.Stop()
	if node = nextRun(t, node); node.isRestored(d.ID()) || !shares() {
		t.Error("limited to its sheet again after a restart")
	}
}

// TestRemovedDeviceIsNoLongerRestored: a restored device removed from the
// node leaves no limit behind, which would follow it if it is paired again.
func TestRemovedDeviceIsNoLongerRestored(t *testing.T) {
	a, node := newBackup(t, config.Folder{ID: "docs", Label: "Documents"})
	text := printSheet(t, a, node)
	d := newTestNode(t, "new")
	res, err := d.Restore(text, filepath.Join(d.dir, "restore"))
	if err != nil {
		t.Fatal(err)
	}
	restoredFile(t, res, "docs")
	if !node.isRestored(d.ID()) {
		t.Fatal("not limited to its sheet")
	}
	if err := node.RemovePeer(d.ID()); err != nil {
		t.Fatal(err)
	}
	if node.isRestored(d.ID()) {
		t.Fatal("removed, and still limited to its sheet")
	}
}

// TestSheetMadeWithALateClock: the devices keep the latest records only. A
// sheet made by a device whose clock is late is still the latest one.
func TestSheetMadeWithALateClock(t *testing.T) {
	late := time.Now().Add(-60 * 24 * time.Hour)
	n := newTestNodeWith(t, "alpha", func(o *Options) { o.Now = func() time.Time { return late } })
	other := identity.ComputeID([]byte("node"), nil)
	if err := n.AddPeer(config.Peer{ID: other.String(), Name: "vault", Trust: "untrusted"}); err != nil {
		t.Fatal(err)
	}
	if err := n.AddFolder(config.Folder{ID: "docs", Path: n.folder, Devices: []string{other.String()}}); err != nil {
		t.Fatal(err)
	}
	for i := range vault.MaxRecords {
		rec, err := vault.Record(vault.NewSheet(bytes.Repeat([]byte{byte(i + 1)}, 32), nil, nil, time.Now().Add(time.Duration(i)*time.Second)))
		if err != nil {
			t.Fatal(err)
		}
		n.mergeRecords(rec)
	}
	sheet, err := n.CreateRecoverySheet()
	if err != nil {
		t.Fatal(err)
	}
	if hasProblem(n, "no-recovery-sheet") {
		t.Fatal("the sheet just made is not among the records kept")
	}
	read, err := vault.DecodeSheet(sheet.Text)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := vault.VerifyProof(n.recoveryRecords(), mustProof(t, read.Secret), make([]byte, 32)); err != nil {
		t.Fatalf("no device would accept the sheet: %v", err)
	}
}

// TestSheetAfterRecordsDatedYearsAhead: a device sent as many records as are
// kept, dated two centuries ahead. They do not outlive the sheet made next, on
// the device that makes it nor on the node, which has to accept it one day.
func TestSheetAfterRecordsDatedYearsAhead(t *testing.T) {
	a, node := newBackup(t, config.Folder{ID: "docs"})
	other := identity.ComputeID([]byte("beta"), nil)
	var ahead []*pb.RecoveryRecord
	for i := range vault.MaxRecords {
		rec, err := vault.Record(vault.NewSheet(bytes.Repeat([]byte{byte(i + 1)}, 32), nil, nil, time.Now()))
		if err != nil {
			t.Fatal(err)
		}
		rec.CreatedNs = math.MaxInt64 - int64(i)
		ahead = append(ahead, rec)
	}
	for _, n := range []*tnode{a, node} {
		n.model.SetDevice(model.Device{ID: other, Name: "beta", Trust: model.Trusted})
		n.receiveRecords(other, ahead)
		if kept := len(n.recoveryRecords()); kept != len(ahead) {
			t.Fatalf("%s keeps %d of %d records: their date alone is wrong", n.Name(), kept, len(ahead))
		}
	}
	sheet, err := a.CreateRecoverySheet()
	if err != nil {
		t.Fatal(err)
	}
	read, err := vault.DecodeSheet(sheet.Text)
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range []*tnode{a, node} {
		waitFor(t, n.Name()+" accepts the sheet", 20*time.Second, func() bool {
			_, err := vault.VerifyProof(n.recoveryRecords(), mustProof(t, read.Secret), make([]byte, 32))
			return err == nil
		})
	}

	// They were received by an earlier version, which kept their dates.
	a.mu.Lock()
	a.records = nil
	a.mu.Unlock()
	a.mergeRecords(ahead...)
	if _, err := a.CreateRecoverySheet(); err == nil {
		t.Error("a sheet that no device would accept was given as a good one")
	}
}

func mustProof(t *testing.T, secret []byte) []byte {
	t.Helper()
	proof, err := vault.Proof(secret, make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	return proof
}

// TestNodesOfARestorationAcceptTogether: a node accepts this device while
// another one is being dialed (for the race detector).
func TestNodesOfARestorationAcceptTogether(t *testing.T) {
	n := newTestNode(t, "new")
	var ids []identity.DeviceID
	r := &pendingRestore{Secret: bytes.Repeat([]byte{1}, 32), Started: time.Now()}
	for i := range 20 {
		id := identity.ComputeID([]byte(fmt.Sprint("node ", i)), nil)
		ids = append(ids, id)
		r.Nodes = append(r.Nodes, id.String())
	}
	n.mu.Lock()
	n.restore = r
	n.mu.Unlock()
	var wg sync.WaitGroup
	for _, id := range ids[:19] {
		wg.Go(func() { n.dialOptions(ids[19]) })
		wg.Go(func() { n.restoreAccepted(id) })
	}
	wg.Wait()
	if n.dialOptions(ids[19]).RecoveryProof == nil || n.dialOptions(ids[0]).RecoveryProof != nil {
		t.Error("the proof goes to the node that accepted, or not to the one still waited for")
	}
}
