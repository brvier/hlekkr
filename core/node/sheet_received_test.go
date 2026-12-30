package node

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	"hlekkr/core/config"
	"hlekkr/core/identity"
	"hlekkr/core/protocol/pb"
	"hlekkr/core/vault"
)

// awayFrom waits until n has no session with another device.
func awayFrom(t *testing.T, n, other *tnode) {
	t.Helper()
	waitFor(t, other.Name()+" away from "+n.Name(), 20*time.Second, func() bool { return n.session(other.ID()) == nil })
}

// haveSheet waits until n knows that a node has the record of its latest sheet.
func haveSheet(t *testing.T, n, node *tnode) {
	t.Helper()
	waitFor(t, node.Name()+" known to have the sheet by "+n.Name(), 20*time.Second, func() bool {
		r := n.recoveryRecords()
		return len(r) > 0 && vault.HeldBy(r[0], node.ID())
	})
}

// TestSheetMadeWhileTheNodeIsAway: a node accepts a sheet only once it has
// received its record. If the device that made it is lost before, the paper
// opens nothing: it says so until the node was there, across restarts, and the
// sheet restores then.
func TestSheetMadeWhileTheNodeIsAway(t *testing.T) {
	a, node := newBackup(t, config.Folder{ID: "docs", Label: "Documents"})
	node.Stop()
	awayFrom(t, a, node)
	sheet, err := a.CreateRecoverySheet()
	must(t, err)
	if sheet.Connected == nil || len(sheet.Connected) != 0 {
		t.Errorf("connected nodes: %q", sheet.Connected)
	}
	unreceived := func() string { return problemOf(a, "sheet-not-received", "docs") }
	if m := unreceived(); !strings.Contains(m, "vault") || hasProblem(a, "no-recovery-sheet") {
		t.Fatalf("the sheet opens nothing yet, and a says %q, %v", m, problemKinds(a))
	}
	a = restart(t, a)
	if unreceived() == "" {
		t.Error("forgotten by a restart")
	}

	node = nextRun(t, node)
	findAgain(t, a, node)
	waitFor(t, "the end of the warning", 20*time.Second, func() bool { return unreceived() == "" })
	haveSheet(t, a, node)
	node.Stop()
	awayFrom(t, a, node)
	if m := unreceived(); m != "" {
		t.Errorf("the node has the sheet, and is away: %q", m)
	}
	a = restart(t, a)
	if m := unreceived(); m != "" {
		t.Errorf("that the node has the sheet is forgotten by a restart: %q", m)
	}
	a.Stop()

	node = nextRun(t, node)
	d := newTestNode(t, "new")
	res, err := d.Restore(sheet.Text, filepath.Join(d.dir, "restore"))
	must(t, err)
	findAgain(t, d, node)
	restoredFile(t, res, "docs")
}

// TestLatestSheetReceived: the node has an older sheet, that the user may have
// thrown away when printing the new one.
func TestLatestSheetReceived(t *testing.T) {
	a, node := newBackup(t, config.Folder{ID: "docs"})
	printSheet(t, a, node)
	haveSheet(t, a, node)
	node.Stop()
	awayFrom(t, a, node)
	if hasProblem(a, "sheet-not-received") {
		t.Fatal("the node has the sheet")
	}
	_, err := a.CreateRecoverySheet()
	must(t, err)
	if !hasProblem(a, "sheet-not-received") {
		t.Error("nothing says that the node does not have the sheet just printed")
	}
}

// TestSheetGivenToAConnectedNode: the node needs a moment to say that it has
// the sheet, and no warning passes meanwhile. A node that still did not say so
// after a minute does not take it: here because it knows this device through
// an earlier sheet only.
func TestSheetGivenToAConnectedNode(t *testing.T) {
	a, node := newBackup(t, config.Folder{ID: "docs"})
	text := printSheet(t, a, node)
	sheet, err := a.CreateRecoverySheet()
	must(t, err)
	if want := []string{node.ID().String()}; !slices.Equal(sheet.Connected, want) {
		t.Errorf("connected nodes: %q, want %q", sheet.Connected, want)
	}
	waitFor(t, "the node to say that it has the sheet", 20*time.Second, func() bool {
		if m := problemOf(a, "sheet-not-received", "docs"); m != "" {
			t.Fatalf("while the node answers: %q", m)
		}
		return vault.HeldBy(a.recoveryRecords()[0], node.ID())
	})
	a.Stop()

	var ahead atomic.Int64
	d := newTestNodeWith(t, "new", aheadBy(&ahead))
	res, err := d.Restore(text, filepath.Join(d.dir, "restore"))
	must(t, err)
	restoredFile(t, res, "docs")
	waitFor(t, "the end of the restoration", 20*time.Second, func() bool { return !hasProblem(d, "restore-pending") })
	if hasProblem(d, "sheet-not-received") {
		t.Error("the sheet that this device was restored from opens the vault")
	}
	_, err = d.CreateRecoverySheet()
	must(t, err)
	if hasProblem(d, "sheet-not-received") {
		t.Error("said before the node had the time to answer")
	}
	ahead.Store(int64(2 * time.Minute))
	if !hasProblem(d, "sheet-not-received") {
		t.Error("the node ignores the sheets of a restored device, and nothing says so")
	}
}

// TestSheetReceivedThroughAnotherDevice: the device that makes the sheet never
// meets the node, another one does. The node has the sheet through it, and the
// first device learns that. Nobody tells the node which nodes have it.
func TestSheetReceivedThroughAnotherDevice(t *testing.T) {
	hub, node := newBackup(t, config.Folder{ID: "docs"})
	laptop := newTestNode(t, "laptop")
	knows(t, hub, laptop, "", false)
	knows(t, laptop, hub, "", true)
	must(t, laptop.AddPeer(config.Peer{ID: node.ID().String(), Name: "vault", Trust: "untrusted"})) // no address
	must(t, laptop.AddFolder(config.Folder{ID: "docs", Path: laptop.folder, Devices: []string{hub.ID().String(), node.ID().String()}}))
	must(t, hub.ShareFolder("docs", laptop.ID()))
	awaitLink(t, laptop, hub)
	waitFor(t, "the key of the folder", 20*time.Second, func() bool { return laptop.keyring("docs").Current() != nil })

	sheet, err := laptop.CreateRecoverySheet()
	must(t, err)
	if len(sheet.Nodes) != 1 || len(sheet.Connected) != 0 {
		t.Fatalf("a sheet with the nodes %q, of which %q are connected", sheet.Nodes, sheet.Connected)
	}
	haveSheet(t, laptop, node)
	haveSheet(t, hub, node)
	if hasProblem(laptop, "sheet-not-received") || hasProblem(hub, "sheet-not-received") {
		t.Error("the node has the sheet")
	}
	records := node.recoveryRecords()
	if len(records) != 1 || records[0].HeldBy != nil {
		t.Errorf("the node has %d records, and was told who else has them", len(records))
	}
}

// TestSheetHeardOfLate: a device learns of a sheet that was made long ago, and
// a node is there, or seen a moment ago by another device. The node is given
// the time to answer before anything is said. One that is away has nothing to
// answer.
func TestSheetHeardOfLate(t *testing.T) {
	var ahead atomic.Int64
	a, b := newTestNodeWith(t, "alpha", aheadBy(&ahead)), newTestNode(t, "beta")
	node := identity.ComputeID([]byte("node"), nil)
	knows(t, a, b, "", false)
	must(t, a.AddPeer(config.Peer{ID: node.String(), Name: "vault", Trust: "untrusted"}))
	must(t, a.AddFolder(config.Folder{ID: "docs", Path: a.folder, Devices: []string{node.String()}}))
	hears := func(secret byte) bool {
		rec, err := vault.Record(vault.NewSheet(slices.Repeat([]byte{secret}, 32),
			[]*pb.SheetFolder{{Id: "docs", Keys: a.folderKeysPB("docs")}}, []*pb.SheetNode{{DeviceId: node[:]}}, time.Now().Add(-time.Hour)))
		must(t, err)
		rec.HeldBy = &pb.DeviceList{}
		a.receiveRecords(b.ID(), []*pb.RecoveryRecord{rec})
		return hasProblem(a, "sheet-not-received")
	}
	if !hears(1) {
		t.Error("the node is away, and nothing says that it does not have the sheet")
	}
	a.receiveReport(b.ID(), &pb.ProblemReport{Device: idBytes(b), Generated: time.Now().UnixNano(), Contacts: []*pb.Contact{{Device: node[:]}}})
	if hears(2) {
		t.Error("another device is connected to the node, which was not given the time to answer")
	}
	ahead.Store(int64(2 * time.Minute))
	if !hasProblem(a, "sheet-not-received") {
		t.Error("the node did not answer, and nothing says so")
	}
}

// TestNodeSpeaksForItselfOnly: a node tells that it has a record by listing
// it. It adds no record, says nothing of the other nodes, and is sent nothing
// about them.
func TestNodeSpeaksForItselfOnly(t *testing.T) {
	a, node, member := newTestNode(t, "alpha"), newTestNode(t, "node"), newTestNode(t, "member")
	knows(t, a, node, "untrusted", false)
	knows(t, a, member, "trusted", false)
	other := identity.ComputeID([]byte("other"), nil)
	record := func(secret byte) *pb.RecoveryRecord {
		id := node.ID()
		r, err := vault.Record(vault.NewSheet(slices.Repeat([]byte{secret}, 32), nil,
			[]*pb.SheetNode{{DeviceId: id[:]}, {DeviceId: other[:]}}, time.Now().Add(-time.Hour)))
		must(t, err)
		r.HeldBy = &pb.DeviceList{}
		return r
	}
	known, unknown := record(1), record(2)
	a.receiveRecords(member.ID(), []*pb.RecoveryRecord{known})
	said := proto.Clone(known).(*pb.RecoveryRecord)
	said.HeldBy.Ids = [][]byte{other[:]}
	a.receiveRecords(node.ID(), []*pb.RecoveryRecord{said, unknown})
	got := a.recoveryRecords()
	if len(got) != 1 || !vault.HeldBy(got[0], node.ID()) || vault.HeldBy(got[0], other) {
		t.Fatalf("after what the node said: %d records, the first held by %v", len(got), got[0].HeldBy)
	}
	// Of a trusted device, it is taken.
	a.receiveRecords(member.ID(), []*pb.RecoveryRecord{said})
	if got = a.recoveryRecords(); !vault.HeldBy(got[0], node.ID()) || !vault.HeldBy(got[0], other) {
		t.Errorf("after what the member said: %v", got[0].HeldBy)
	}
	if r := a.recordsFor(member.ID()); r[0].HeldBy == nil {
		t.Error("a trusted device is not told which nodes have the sheet")
	}
	for _, to := range []identity.DeviceID{node.ID(), other} {
		if r := a.recordsFor(to); len(r) != 1 || r[0].HeldBy != nil {
			t.Errorf("sent to %s: %d records, the first held by %v", to.Short(), len(r), r[0].HeldBy)
		}
	}
	if got = a.recoveryRecords(); got[0].HeldBy == nil {
		t.Error("what is sent to a node changed what is known here")
	}
}

// TestNodeThatTheSheetDoesNotList: a second node keeps the folder since the
// sheet was made. It is there, and answers for nothing: the sheet still waits
// for the one that it lists.
func TestNodeThatTheSheetDoesNotList(t *testing.T) {
	listed, added := identity.ComputeID([]byte("listed"), nil), identity.ComputeID([]byte("added"), nil)
	now := time.Now()
	sheet := &pb.RecoveryRecord{CreatedNs: now.Add(-time.Hour).UnixNano(), Nodes: [][]byte{listed[:]}}
	names, near := unreceived(sheet, []identity.DeviceID{listed, added}, []DeviceStatus{
		{ID: listed.String(), Name: "listed"},
		{ID: added.String(), Name: "added", Connected: true, LastSeen: now},
	}, nil, now)
	if !slices.Equal(names, []string{"listed"}) || near {
		t.Errorf("waits for %q, one of them near: %v", names, near)
	}
}

// TestSheetOfAnEarlierVersion: version 0.14.4 does not say which nodes have the
// record of a sheet. It gave it to those that were seen since, by this device
// or by another one: on the day of the update, a node that is away must not
// make believe that the sheet opens nothing. One that was not seen since has it
// from nobody.
func TestSheetOfAnEarlierVersion(t *testing.T) {
	a, b := newTestNodeWith(t, "alpha", fastReports), newTestNodeWith(t, "beta", fastReports)
	node := identity.ComputeID([]byte("node"), nil)
	must(t, a.AddPeer(config.Peer{ID: node.String(), Name: "vault", Trust: "untrusted"}))
	must(t, a.AddFolder(config.Folder{ID: "docs", Path: a.folder, Devices: []string{node.String()}}))
	made := time.Now().Add(-time.Hour)
	rec, err := vault.Record(vault.NewSheet(slices.Repeat([]byte{1}, 32),
		[]*pb.SheetFolder{{Id: "docs", Keys: a.folderKeysPB("docs")}}, []*pb.SheetNode{{DeviceId: node[:]}}, made))
	must(t, err)
	a.mergeRecords(rec)

	a.model.SetLastSeen(node, made.Add(-time.Hour))
	if hasProblem(a, "no-recovery-sheet") || !hasProblem(a, "sheet-not-received") {
		t.Fatalf("a node that was away since before the sheet was made: %v", problemKinds(a))
	}
	knows(t, a, b, "", true)
	knows(t, b, a, "", false)
	a.receiveReport(b.ID(), &pb.ProblemReport{Device: idBytes(b), Generated: time.Now().UnixNano(),
		Contacts: []*pb.Contact{{Device: node[:], Last: made.Add(time.Minute).UnixNano()}}})
	if hasProblem(a, "sheet-not-received") {
		t.Error("another device saw the node since")
	}
	a.model.SetLastSeen(node, made.Add(2*time.Minute))
	a = restart(t, a)
	if hasProblem(a, "sheet-not-received") {
		t.Error("this device saw the node since")
	}
}

// TestSheetThatCannotBeRecorded: the record of a sheet is written before the
// sheet is given out. A paper whose record is lost at the next start opens
// nothing, and the other devices must not believe that there is a sheet.
func TestSheetThatCannotBeRecorded(t *testing.T) {
	a, node := newBackup(t, config.Folder{ID: "docs"})
	restore := unwritable(t, a)
	if sheet, err := a.CreateRecoverySheet(); !errors.Is(err, ErrInternal) || sheet.Text != "" {
		t.Errorf("a sheet that cannot be recorded: %v", err)
	}
	if len(a.recoveryRecords()) != 0 || !hasProblem(a, "no-recovery-sheet") || !hasProblem(a, "save-failed") {
		t.Errorf("%d records, problems %v", len(a.recoveryRecords()), problemKinds(a))
	}
	restore()
	text := printSheet(t, a, node)
	if hasProblem(a, "save-failed") {
		t.Error("written, and still said not to be")
	}
	b, err := os.ReadFile(a.statePath())
	must(t, err)
	if !strings.Contains(string(b), `"recovery"`) || text == "" {
		t.Error("the record is not in the state file")
	}
}

// TestRestoringSaysOneThing: the node that a restoration waits for is said
// once, by the warning of the restoration.
func TestRestoringSaysOneThing(t *testing.T) {
	d := newTestNode(t, "new")
	_, err := d.Restore(sheetOf(t, slices.Repeat([]byte{1}, 32), identity.ComputeID([]byte("one"), nil)), filepath.Join(d.dir, "restore"))
	must(t, err)
	if kinds := problemKinds(d); !slices.Contains(kinds, "restore-pending") || slices.Contains(kinds, "sheet-not-received") {
		t.Errorf("problems %v", kinds)
	}
}

// TestSheetReceivedWhileADeviceIsAway: the last list of a device that left
// says that no node has the sheet, and one has said since that it does.
func TestSheetReceivedWhileADeviceIsAway(t *testing.T) {
	a, node := newBackup(t, config.Folder{ID: "docs"})
	b := newTestNode(t, "beta")
	knows(t, a, b, "", false)
	says := func() bool {
		a.receiveReport(b.ID(), &pb.ProblemReport{Device: idBytes(b), Generated: time.Now().UnixNano(),
			Problems: []*pb.Problem{{Level: StateWarning, Kind: "sheet-not-received", Folder: "docs"}}})
		return remoteProblem(a, b, "sheet-not-received") != nil
	}
	if !says() {
		t.Fatal("what another device says of a sheet unknown here is not shown")
	}
	printSheet(t, a, node)
	haveSheet(t, a, node)
	if says() {
		t.Error("the node has the sheet, and it is still said that none has")
	}
}
