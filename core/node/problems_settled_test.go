package node

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"hlekkr/core/config"
	"hlekkr/core/identity"
	"hlekkr/core/protocol/pb"
)

// leave stops a device once a list of its problems that names kind reached n.
func leave(t *testing.T, device, n *tnode, kind string) {
	t.Helper()
	waitFor(t, "the list of "+device.Name()+" on "+n.Name(), 30*time.Second, func() bool {
		n.mu.Lock()
		defer n.mu.Unlock()
		r := n.remote[device.ID()]
		for i := 0; r != nil && i < len(r.Problems); i++ {
			if r.Problems[i].Kind == kind {
				return true
			}
		}
		return false
	})
	device.Stop()
	waitFor(t, device.Name()+" gone", 20*time.Second, func() bool { return !n.Model().Connected(device.ID()) })
}

// TestConflictSettledWhileADeviceIsAway: the last list of a device that left
// tells of a conflict that was settled here since. There is nothing left to do
// about it: it is not shown.
func TestConflictSettledWhileADeviceIsAway(t *testing.T) {
	a, b := newTestNodeWith(t, "alpha", fastReports), newTestNodeWith(t, "beta", fastReports)
	link(t, a, b)
	awaitLink(t, a, b)
	name := "doc.conflict-ABCDEFG-20261228-120000.txt"
	os.WriteFile(filepath.Join(a.folder, "doc.txt"), []byte("one"), 0o644)
	os.WriteFile(filepath.Join(a.folder, name), []byte("two"), 0o644)
	a.Rescan("f")
	waitFor(t, "the conflict on both", 30*time.Second, func() bool {
		return readFile(filepath.Join(b.folder, name)) == "two" && hasProblem(a, "conflict") && hasProblem(b, "conflict")
	})
	leave(t, b, a, "conflict")
	if _, err := a.ResolveConflict("f", name, "original"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the conflict settled", 20*time.Second, func() bool { return !hasProblem(a, "conflict") })
}

// TestKeyRenewedWhileADeviceIsAway: the last list of a device that left asks
// for a new folder key, which was made here since. The device gets it when it
// is back.
func TestKeyRenewedWhileADeviceIsAway(t *testing.T) {
	a, b := newTestNodeWith(t, "alpha", fastReports), newTestNodeWith(t, "beta", fastReports)
	link(t, a, b)
	awaitSameKeys(t, a, b)
	gone := identity.DeviceID{9}
	for _, n := range []*tnode{a, b} {
		n.keysMu.Lock()
		n.folderKeys["f"].hold(gone, n.folderKeys["f"].current())
		n.keysMu.Unlock()
		n.needKeyRotation(gone, "gone", n.keysKnownTo(gone))
	}
	leave(t, b, a, "key-rotation-needed")
	if _, err := a.RotateKey("f"); err != nil {
		t.Fatal(err)
	}
	if hasProblem(a, "key-rotation-needed") {
		t.Fatal("the renewal is still asked for")
	}
}

// TestProblemsOfOthersNotSettledHere: a problem of another device stays as long
// as nothing here shows that it is over.
func TestProblemsOfOthersNotSettledHere(t *testing.T) {
	a, b, c := newTestNode(t, "alpha"), newTestNode(t, "beta"), newTestNode(t, "gamma")
	knows(t, a, b, "", false)
	knows(t, a, c, "", false)
	if err := a.AddFolder(config.Folder{ID: "f", Path: a.folder, Devices: []string{b.ID().String()}}); err != nil {
		t.Fatal(err)
	}
	a.keysFor(b.ID(), "f") // beta got the key, then left
	says := func(from *tnode, p *pb.Problem) bool {
		p.Level = StateWarning
		a.receiveReport(from.ID(), &pb.ProblemReport{Device: idBytes(b), Generated: time.Now().UnixNano(), Problems: []*pb.Problem{p}})
		return remoteProblem(a, b, p.Kind) != nil
	}
	revoked := identity.DeviceID{9}.String()
	if !says(b, &pb.Problem{Kind: "conflict", Folder: "f", Name: "a.conflict-ABCDEFG-20261228-120000"}) {
		t.Error("a conflict in a file that did not arrive here yet")
	}
	if !says(b, &pb.Problem{Kind: "conflict", Folder: "other", Name: "a.conflict-ABCDEFG-20261228-120000"}) {
		t.Error("a conflict in a folder that this device does not have")
	}
	if !says(b, &pb.Problem{Kind: "no-recovery-sheet", Folder: "f"}) {
		t.Error("a sheet that was not printed")
	}
	if !says(b, &pb.Problem{Kind: "key-rotation-needed", Folder: "f", Device: revoked}) {
		t.Error("the renewal of a key that both devices have")
	}
	if _, err := a.RotateKey("f"); err != nil {
		t.Fatal(err)
	}
	if says(b, &pb.Problem{Kind: "key-rotation-needed", Folder: "f", Device: revoked}) {
		t.Error("the renewal of the key, which that device does not know to be done, is still asked for")
	}
	// Another device may have given it the new key before that one was revoked.
	if !says(c, &pb.Problem{Kind: "key-rotation-needed", Folder: "f", Device: identity.DeviceID{8}.String()}) {
		t.Error("the renewal asked for since, because of another device")
	}
}

// TestKeyRenewedForADeviceBehindAHub: a phone and a laptop only meet through a
// hub, which has no folder. The phone asks for a new folder key, which is made
// on the laptop. It gets that key the day the two meet, and says until then, in
// each list that the hub passes on, that it is to be made: there is nothing left
// to do about it on the laptop.
func TestKeyRenewedForADeviceBehindAHub(t *testing.T) {
	laptop, hub, phone := newTestNode(t, "laptop"), newTestNode(t, "hub"), newTestNode(t, "phone")
	knows(t, laptop, hub, "", false)
	knows(t, laptop, phone, "", false)
	must(t, laptop.AddFolder(config.Folder{ID: "f", Path: laptop.folder, Devices: []string{phone.ID().String()}}))
	shown := func() bool { return remoteProblem(laptop, phone, "key-rotation-needed") != nil }
	asks := func(revoked identity.DeviceID) bool {
		laptop.receiveReport(hub.ID(), &pb.ProblemReport{Device: idBytes(phone), Generated: time.Now().UnixNano(),
			Problems: []*pb.Problem{{Level: StateWarning, Kind: "key-rotation-needed", Folder: "f", Device: revoked.String(), Since: 1}}})
		return shown()
	}
	renew := func() {
		t.Helper()
		_, err := laptop.RotateKey("f")
		must(t, err)
	}
	first, second := identity.DeviceID{9}, identity.DeviceID{8}
	if !asks(first) {
		t.Fatal("the phone asks for a new key, and nothing is shown of it")
	}
	renew()
	if shown() {
		t.Error("still asked for once the key is renewed")
	}
	if asks(first) {
		t.Error("asked for again by the next list of the phone")
	}
	if laptop = startAgain(t, laptop); shown() {
		t.Error("asked for again after a restart")
	}
	if !asks(second) {
		t.Error("nothing is shown of a device revoked since, which may have had the new key")
	}

	// A list kept by a version that did not note the key: the next renewal is
	// after it.
	laptop.Stop()
	state := map[string]any{}
	must(t, json.Unmarshal([]byte(readFile(laptop.statePath())), &state))
	for _, r := range state["remote"].(map[string]any) {
		delete(r.(map[string]any), "keys")
	}
	b, err := json.Marshal(state)
	must(t, err)
	must(t, os.WriteFile(laptop.statePath(), b, 0o600))
	if laptop = startAgain(t, laptop); !shown() {
		t.Error("no longer shown after an update")
	}
	if renew(); shown() {
		t.Error("still asked for once the key is renewed, after an update")
	}
}

// TestSheetPrintedWhileADeviceIsAway: the last list of a device that left asks
// for a recovery sheet, which was printed here since.
func TestSheetPrintedWhileADeviceIsAway(t *testing.T) {
	a, b, node := newTestNode(t, "alpha"), newTestNode(t, "beta"), newTestNode(t, "node")
	knows(t, a, b, "", false)
	must(t, a.AddFolder(config.Folder{ID: "f", Path: a.folder}))
	must(t, os.WriteFile(filepath.Join(a.folder, "kept.txt"), []byte("kept"), 0o644))
	must(t, a.Rescan("f"))
	adoptNode(t, a, node, "f")
	waitFor(t, "the folder kept by the node", 30*time.Second, func() bool { return vaultEntries(node) == 1 })
	a.receiveReport(b.ID(), &pb.ProblemReport{Device: idBytes(b), Generated: time.Now().UnixNano(),
		Problems: []*pb.Problem{{Level: StateWarning, Kind: "no-recovery-sheet", Folder: "f"}}})
	if !hasProblem(a, "no-recovery-sheet") {
		t.Fatal("no sheet asked for")
	}
	if _, err := a.CreateRecoverySheet(); err != nil {
		t.Fatal(err)
	}
	if hasProblem(a, "no-recovery-sheet") {
		t.Fatal("the sheet is still asked for")
	}
}
