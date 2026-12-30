package node

import (
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"hlekkr/core/config"
	"hlekkr/core/identity"
	"hlekkr/core/pairing"
	"hlekkr/core/protocol/pb"
	"hlekkr/core/transport"
	"hlekkr/core/vault"
)

// sheetFor makes a recovery sheet for folder "f" of a, kept by the node
// given, without telling the group: no node knows it yet.
func sheetFor(t *testing.T, a *tnode, node identity.DeviceID, addrs []string) (*pb.RecoverySheet, string) {
	t.Helper()
	secret, err := vault.NewSecret()
	if err != nil {
		t.Fatal(err)
	}
	sheet := vault.NewSheet(secret, []*pb.SheetFolder{{Id: "f", Label: "Docs", Keys: a.folderKeysPB("f")}},
		[]*pb.SheetNode{{DeviceId: node[:], Addresses: addrs}}, time.Now())
	text, err := vault.EncodeSheet(sheet)
	if err != nil {
		t.Fatal(err)
	}
	return sheet, text
}

// TestRefusedSheetStaysPending: a node that does not know a recovery sheet
// refuses its proof, even while it is being paired and takes connections from
// any device. The restoring device goes on presenting it.
func TestRefusedSheetStaysPending(t *testing.T) {
	a, node := newTestNode(t, "alpha"), newTestNode(t, "node")
	if err := a.AddFolder(config.Folder{ID: "f", Label: "Docs", Path: a.folder}); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(a.folder, "kept.txt"), []byte("kept"), 0o644)
	a.Rescan("f")
	adoptNode(t, a, node, "f")
	waitFor(t, "the vault complete", 30*time.Second, func() bool {
		st, err := node.Folder("f")
		return err == nil && st.Vault != nil && st.Vault.Entries == 1 && st.Vault.Needed == 0
	})
	sheet, text := sheetFor(t, a, node.ID(), node.ListenAddrs())

	if _, err := node.CreatePairing(pairing.KindJoin, pairing.Grant{}); err != nil {
		t.Fatal(err)
	}
	d := newTestNode(t, "delta")
	res, err := d.Restore(text, filepath.Join(d.dir, "restore"))
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the node's answer", 20*time.Second, func() bool {
		return hasEvent(node, "device-rejected", d.ID()) || !hasProblem(d, "restore-pending")
	})
	if !hasProblem(d, "restore-pending") {
		t.Fatal("the node refused the sheet, and the device takes it for accepted")
	}

	// The node learns the sheet: the next proof is the good one.
	rec, err := vault.Record(sheet)
	if err != nil {
		t.Fatal(err)
	}
	a.mergeRecords(rec)
	a.Model().ResendClusterConfig()
	waitFor(t, "the files restored", 30*time.Second, func() bool {
		return readFile(filepath.Join(res.Folders["f"], "kept.txt")) == "kept"
	})
	waitFor(t, "the restoration settled", 10*time.Second, func() bool { return !hasProblem(d, "restore-pending") })
}

// TestSheetAcceptedByWhatItOpens: a node that takes the connection, as an
// older version does while it is being paired, has not accepted the sheet:
// one that did lists the folder it shares.
func TestSheetAcceptedByWhatItOpens(t *testing.T) {
	a := newTestNode(t, "alpha")
	if err := a.AddFolder(config.Folder{ID: "f", Label: "Docs", Path: a.folder}); err != nil {
		t.Fatal(err)
	}
	var sessions atomic.Int32
	var accepted atomic.Bool
	id, addr := byHand(t, "node", func(c *transport.Conn) {
		if accepted.Load() {
			c.WriteMessage(&pb.Message{Body: &pb.Message_ClusterConfig{ClusterConfig: &pb.ClusterConfig{Folders: []*pb.ClusterFolder{{Id: "f"}}}}})
		}
		c.ReadMessage()
		sessions.Add(1)
	})
	_, text := sheetFor(t, a, id.ID, []string{addr})
	d := newTestNode(t, "delta")
	if _, err := d.Restore(text, filepath.Join(d.dir, "restore")); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "two connections to the node", 30*time.Second, func() bool { return sessions.Load() >= 2 })
	if !hasProblem(d, "restore-pending") {
		t.Fatal("a connection that gave nothing was taken for an accepted sheet")
	}
	accepted.Store(true)
	waitFor(t, "the restoration settled", 30*time.Second, func() bool { return !hasProblem(d, "restore-pending") })
}
