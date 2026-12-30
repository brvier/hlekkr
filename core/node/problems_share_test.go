package node

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	"hlekkr/core/protocol/pb"
)

// eventsSince lists the events of one type n published after the one with the
// given ID, the latest first.
func eventsSince(n *tnode, since int64, typ string) []Event {
	return n.Events().Recent(ringSize, func(e Event) bool { return e.ID > since && e.Type == typ })
}

// lastEvent is the ID of the latest event of n.
func lastEvent(n *tnode) int64 {
	if es := n.Events().Recent(1, nil); len(es) > 0 {
		return es[0].ID
	}
	return 0
}

// TestProblemListAlwaysEncodes: a problem names what is on the disk, whatever
// its bytes, and a protobuf string only holds UTF-8.
func TestProblemListAlwaysEncodes(t *testing.T) {
	list := problemsToPB([]Problem{
		{Level: StateWarning, Kind: "file-error", Folder: "f", Name: "caf\xe9.txt", Message: "cannot read caf\xe9.txt"},
		{Level: StateWarning, Kind: "file-error", Folder: "f", Name: "sound.txt", Message: "read error"},
	})
	if _, err := proto.Marshal(&pb.ProblemReport{Problems: list}); err != nil {
		t.Fatalf("a list naming a file outside UTF-8 cannot be sent: %v", err)
	}
	if len(list) != 2 || list[0].Name != "caf\uFFFD.txt" || list[1].Name != "sound.txt" {
		t.Fatalf("list: %v", list)
	}
}

// TestFileNameOutsideUTF8KeepsSessions: a file whose name is not UTF-8 is
// reported to the other devices like any problem. The session goes on, and
// the rest of the folder with it.
func TestFileNameOutsideUTF8KeepsSessions(t *testing.T) {
	a, b := newTestNodeWith(t, "alpha", fastReports), newTestNodeWith(t, "beta", fastReports)
	link(t, a, b)
	waitFor(t, "connection", 10*time.Second, func() bool { return a.Model().Connected(b.ID()) && b.Model().Connected(a.ID()) })
	os.WriteFile(filepath.Join(a.folder, "before.txt"), []byte("before"), 0o644)
	a.Rescan("f")
	waitFor(t, "the first file on beta", 20*time.Second, func() bool { return readFile(filepath.Join(b.folder, "before.txt")) == "before" })

	since := lastEvent(a)
	name := "caf\xe9.txt"
	if err := os.WriteFile(filepath.Join(a.folder, name), []byte("latin-1"), 0o644); err != nil {
		t.Skipf("this file system only takes UTF-8 names: %v", err)
	}
	entries, _ := os.ReadDir(a.folder)
	if !slices.ContainsFunc(entries, func(e os.DirEntry) bool { return e.Name() == name }) {
		t.Skip("this file system changes the names it is given")
	}
	a.Rescan("f")
	waitFor(t, "the file error on alpha", 20*time.Second, func() bool { return hasProblem(a, "file-error") })
	waitFor(t, "alpha's file error on beta", 20*time.Second, func() bool { return remoteProblem(b, a, "file-error") != nil })
	os.WriteFile(filepath.Join(a.folder, "after.txt"), []byte("after"), 0o644)
	a.Rescan("f")
	waitFor(t, "a later file on beta", 20*time.Second, func() bool { return readFile(filepath.Join(b.folder, "after.txt")) == "after" })
	if lost := eventsSince(a, since, "device-disconnected"); len(lost) != 0 {
		t.Fatalf("the session was cut %d times: %s", len(lost), lost[0].Message)
	}
}
