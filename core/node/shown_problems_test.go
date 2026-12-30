package node

import (
	"crypto/sha256"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	"hlekkr/core/config"
	"hlekkr/core/identity"
	"hlekkr/core/model"
	"hlekkr/core/protocol/pb"
)

// shownProblem finds a problem of n itself.
func shownProblem(n *tnode, kind, folder string) *Problem {
	for _, p := range n.Status().Problems {
		if p.Kind == kind && p.Folder == folder && p.Source == "" {
			return &p
		}
	}
	return nil
}

// TestFolderProblemsAreShown: nothing that keeps a folder from being up to
// date is left in a log alone. Each condition is in the status while it lasts,
// at its level, with what it is about.
func TestFolderProblemsAreShown(t *testing.T) {
	var ahead atomic.Int64
	n := newTestNodeWith(t, "alpha", func(o *Options) {
		o.Now = func() time.Time { return time.Now().Add(time.Duration(ahead.Load())) }
		// A folder that cannot be opened: something else is in the place of
		// its index.
		if err := os.MkdirAll(filepath.Join(o.Paths.StateDir, "index", "closed.db"), 0o700); err != nil {
			t.Fatal(err)
		}
		cfg, err := config.Load(o.Paths.ConfigFile)
		if err != nil {
			t.Fatal(err)
		}
		cfg.Folders = []config.Folder{{ID: "closed", Path: filepath.Join(filepath.Dir(o.Paths.ConfigFile), "closed")}}
		if err := cfg.Save(o.Paths.ConfigFile); err != nil {
			t.Fatal(err)
		}
	})
	expect := func(kind, folder, level string, says func(p Problem) bool) {
		t.Helper()
		var p *Problem
		waitFor(t, kind+" about "+folder, 60*time.Second, func() bool { p = shownProblem(n, kind, folder); return p != nil })
		if p.Level != level || !says(*p) {
			t.Errorf("%s: %+v", kind, *p)
		}
		if st := n.Status().State; level == StateError && st != StateError {
			t.Errorf("%s: the state of the device is %s", kind, st)
		}
	}
	gone := func(kind, folder string) {
		t.Helper()
		waitFor(t, "the end of "+kind+" about "+folder, 60*time.Second, func() bool { return shownProblem(n, kind, folder) == nil })
	}

	expect("folder-error", "closed", StateError, func(p Problem) bool { return p.Message != "" })
	if err := n.RemoveFolder("closed"); err != nil {
		t.Fatal(err)
	}
	gone("folder-error", "closed")
	if st := n.Status(); st.State == StateError {
		t.Fatalf("setup: the device is in error: %+v", st.Problems)
	}

	// A folder shared with a device that sends one file, then is gone.
	friend := newPlayed(t, n, "laptop", "")
	if err := n.AddFolder(config.Folder{ID: "f", Path: n.folder, Devices: []string{friend.id.ID.String()}}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(n.folder, "own.txt"), []byte("own"), 0o644); err != nil {
		t.Fatal(err)
	}
	n.Rescan("f")
	waitFor(t, "the folder scanned", 60*time.Second, func() bool {
		st, err := n.Folder("f")
		return err == nil && st.LocalFiles == 1
	})

	away := n.folder + " elsewhere"
	if err := os.Rename(n.folder, away); err != nil {
		t.Fatal(err)
	}
	n.Rescan("f")
	expect("root-missing", "f", StateError, func(p Problem) bool { return p.Action == "rescan" })
	if _, err := os.Stat(n.folder); err == nil {
		t.Error("the missing directory was made again")
	}
	if err := os.Rename(away, n.folder); err != nil {
		t.Fatal(err)
	}
	n.Rescan("f")
	gone("root-missing", "f")

	// No other device could write this name.
	bad := filepath.Join(n.folder, `back\slash.txt`)
	if err := os.WriteFile(bad, []byte("not sent"), 0o644); err != nil {
		t.Fatal(err)
	}
	n.Rescan("f")
	expect("file-error", "f", StateWarning, func(p Problem) bool { return strings.Contains(p.Name, "slash.txt") && p.Message != "" })
	if err := os.Remove(bad); err != nil {
		t.Fatal(err)
	}
	n.Rescan("f")
	gone("file-error", "f")

	friend.connect(n)
	friend.send(&pb.Message{Body: &pb.Message_ClusterConfig{ClusterConfig: &pb.ClusterConfig{Folders: []*pb.ClusterFolder{
		{Id: "f", IndexId: []byte("index of the laptop"), MaxSequence: proto.Uint64(1)}}}}})
	friend.send(&pb.Message{Body: &pb.Message_IndexUpdate{IndexUpdate: &pb.IndexUpdate{Folder: "f",
		IndexId: []byte("index of the laptop"), PrevSequence: proto.Uint64(0), Files: []*pb.FileInfo{announcedFile(friend.id.ID, "late.txt", "never sent")}}}})
	waitFor(t, "a file to receive", 60*time.Second, func() bool {
		st, err := n.Folder("f")
		return err == nil && st.NeedFiles == 1
	})
	friend.s.Close("the laptop leaves")
	waitFor(t, "the laptop gone", 60*time.Second, func() bool { return !n.Model().Connected(friend.id.ID) })
	if p := shownProblem(n, "waiting-peer", "f"); p != nil {
		t.Errorf("said to be waited for as soon as it leaves: %+v", *p)
	}
	ahead.Store(int64(30 * time.Hour))
	expect("waiting-peer", "f", StateWarning, func(p Problem) bool {
		return p.Device == friend.id.ID.String() && strings.Contains(p.Message, "laptop") && !p.Since.IsZero()
	})
}

// announcedFile is the entry of a new file, as its device announces it.
func announcedFile(by identity.DeviceID, name, content string) *pb.FileInfo {
	hash := sha256.Sum256([]byte(content))
	return &pb.FileInfo{Name: name, Type: pb.FileType_FILE, Size: int64(len(content)), ModifiedNs: 1, Permissions: 0o644, Sequence: 1,
		Version: &pb.Vector{Counters: []*pb.Counter{{Id: by.ShortID(), Value: 1}}}, ModifiedBy: by.ShortID(),
		Blocks: []*pb.BlockInfo{{Hash: hash[:], Size: uint32(len(content))}}}
}

// TestTamperingIsShownUntilDismissed: a node that altered what it keeps is an
// event, over in a moment. The user is told all the same when looking days
// later, after a restart, and until saying that it was seen.
func TestTamperingIsShownUntilDismissed(t *testing.T) {
	n := newTestNode(t, "alpha")
	node := newPlayed(t, n, "vps", "untrusted")
	n.modelEvent(model.Event{Type: "vault-tampered", Folder: "f", Device: node.id.ID.String(), Name: "letter.odt", Message: "does not open"})
	is := func(p *Problem) bool {
		return p != nil && p.Level == StateError && p.Device == node.id.ID.String() && p.Name == "letter.odt" && p.Message != "" && p.Action == "dismiss" && !p.Since.IsZero()
	}
	if p := shownProblem(n, "vault-tampered", "f"); !is(p) {
		t.Fatalf("shown: %+v", p)
	}
	n.Stop()
	again, err := New(Options{Paths: n.paths, Log: quietLog()})
	if err != nil {
		t.Fatal(err)
	}
	restarted := &tnode{Node: again, dir: n.dir, folder: n.folder}
	if p := shownProblem(restarted, "vault-tampered", "f"); !is(p) {
		t.Fatalf("shown after a restart: %+v", p)
	}
	if removed := restarted.Dismiss("vault-tampered", "f", node.id.ID.String()); removed != 1 || shownProblem(restarted, "vault-tampered", "f") != nil {
		t.Fatalf("%d dismissed, still shown: %v", removed, shownProblem(restarted, "vault-tampered", "f"))
	}
}
