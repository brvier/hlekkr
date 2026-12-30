package node

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"hlekkr/core/config"
	"hlekkr/core/engine"
)

// aheadBy gives the nodes made with it a clock that the test moves.
func aheadBy(ahead *atomic.Int64) func(*Options) {
	return func(o *Options) { o.Now = func() time.Time { return time.Now().Add(time.Duration(ahead.Load())) } }
}

// writeFiles writes count files in the folder of n.
func writeFiles(t *testing.T, n *tnode, prefix string, count int) {
	t.Helper()
	for i := range count {
		must(t, os.WriteFile(filepath.Join(n.folder, fmt.Sprintf("%s%02d.jpg", prefix, i)), []byte(fmt.Sprint(prefix, i)), 0o644))
	}
	must(t, n.Rescan("f"))
}

// elsewhere waits until n says that count of its files are on no other
// device, and to how many files each absent device it lacks.
func elsewhere(t *testing.T, n *tnode, nowhere int, undelivered map[*tnode]int) {
	t.Helper()
	var st FolderStatus
	waitFor(t, fmt.Sprintf("%d files nowhere else on %s", nowhere, n.Name()), 30*time.Second, func() bool {
		var err error
		if st, err = n.Folder("f"); err != nil || st.Nowhere != nowhere || len(st.Undelivered) != len(undelivered) {
			return false
		}
		for d, count := range undelivered {
			if st.Undelivered[d.ID().String()] != count {
				return false
			}
		}
		return true
	})
}

// TestFilesNobodyReceived: work done while the hub is away is nowhere else.
// The folder says so at once, and warns after a day, for as long as the hub
// is away.
func TestFilesNobodyReceived(t *testing.T) {
	var ahead atomic.Int64
	laptop, hub := newTestNodeWith(t, "laptop", aheadBy(&ahead)), newTestNodeWith(t, "hub", aheadBy(&ahead))
	link(t, laptop, hub)
	writeFiles(t, laptop, "seen", 1)
	waitFor(t, "a first file on the hub", 30*time.Second, func() bool { return saved(t, laptop) == 1 })
	elsewhere(t, laptop, 0, nil)
	addrs := hub.ListenAddrs()
	hub.Stop()
	waitFor(t, "the hub gone", 30*time.Second, func() bool { return !laptop.Model().Connected(hub.ID()) })
	writeFiles(t, laptop, "photo", 50)
	elsewhere(t, laptop, 50, map[*tnode]int{hub: 50})
	var st Status
	waitFor(t, "the end of the scan", 30*time.Second, func() bool {
		st = laptop.Status()
		return st.State != StateSyncing
	})
	if st.State != StateOK {
		t.Errorf("as soon as the hub leaves: %s, %+v", st.State, st.Problems)
	}

	ahead.Store(int64(25 * time.Hour))
	p := folderProblem(laptop, "f", "waiting-peer")
	if p == nil {
		t.Fatalf("nothing said after a day: %+v", laptop.Status().Problems)
	}
	if p.Device != hub.ID().String() || p.Level != StateWarning || p.Since.IsZero() || !strings.Contains(p.Message, "50 files to send") {
		t.Errorf("after a day: %+v", *p)
	}
	must(t, laptop.SetPaused("f", true))
	elsewhere(t, laptop, 50, map[*tnode]int{hub: 50})
	if p := folderProblem(laptop, "f", "waiting-peer"); p != nil {
		t.Errorf("while the user keeps the folder from being exchanged: %+v", *p)
	}
	must(t, laptop.SetPaused("f", false))
	waitFor(t, "the warning again", 30*time.Second, func() bool { return folderProblem(laptop, "f", "waiting-peer") != nil })

	reopened(t, hub, addrs)
	elsewhere(t, laptop, 0, nil)
	waitFor(t, "the end of the warning", 30*time.Second, func() bool { return laptop.Status().State == StateOK })
}

// TestFilesOneDeviceReceived: files that the hub has do not wait for a phone
// that is away, however long. Files that nobody has wait for the hub, once
// it has been away for a day, not for the phone.
func TestFilesOneDeviceReceived(t *testing.T) {
	var ahead atomic.Int64
	hub, laptop, phone := newTestNodeWith(t, "hub", aheadBy(&ahead)), newTestNodeWith(t, "laptop", aheadBy(&ahead)), newTestNodeWith(t, "phone", aheadBy(&ahead))
	sharedByThree(t, hub, laptop, phone)
	phone.Stop()
	waitFor(t, "the phone gone", 30*time.Second, func() bool { return !laptop.Model().Connected(phone.ID()) })
	ahead.Store(int64(3 * 24 * time.Hour))
	writeFiles(t, laptop, "early", 5)
	elsewhere(t, laptop, 0, map[*tnode]int{phone: 5})
	if p := folderProblem(laptop, "f", "waiting-peer"); p != nil {
		t.Errorf("the hub has them all: %+v", *p)
	}

	hub.Stop()
	waitFor(t, "the hub gone", 30*time.Second, func() bool { return !laptop.Model().Connected(hub.ID()) })
	writeFiles(t, laptop, "late", 3)
	elsewhere(t, laptop, 3, map[*tnode]int{phone: 8, hub: 3})
	if p := folderProblem(laptop, "f", "waiting-peer"); p != nil {
		t.Errorf("the hub has just left: %+v", *p)
	}
	ahead.Add(int64(25 * time.Hour))
	p := folderProblem(laptop, "f", "waiting-peer")
	if p == nil || p.Device != hub.ID().String() || !strings.Contains(p.Message, "3 files to send") {
		t.Errorf("a day later: %+v", p)
	}
}

// TestFilesForADeviceNeverSeen: a device that never came has nothing either.
func TestFilesForADeviceNeverSeen(t *testing.T) {
	var ahead atomic.Int64
	laptop, hub := newTestNodeWith(t, "laptop", aheadBy(&ahead)), newTestNode(t, "hub")
	hub.Stop()
	knows(t, laptop, hub, "", false)
	must(t, laptop.AddFolder(config.Folder{ID: "f", Path: laptop.folder, Devices: []string{hub.ID().String()}}))
	writeFiles(t, laptop, "photo", 4)
	elsewhere(t, laptop, 4, map[*tnode]int{hub: 4})
	if p := folderProblem(laptop, "f", "waiting-peer"); p != nil {
		t.Errorf("as soon as it is added: %+v", *p)
	}
	ahead.Store(int64(25 * time.Hour))
	if p := folderProblem(laptop, "f", "waiting-peer"); p == nil || !strings.Contains(p.Message, "never seen: 4 files to send") {
		t.Errorf("a day later: %+v", p)
	}
}

// TestFilesNobodyTakes: a device that only sends the folder does not take
// what is added here, by its own choice: nothing waits for it.
func TestFilesNobodyTakes(t *testing.T) {
	var ahead atomic.Int64
	laptop, camera := newTestNodeWith(t, "laptop", aheadBy(&ahead)), newTestNode(t, "camera")
	knows(t, laptop, camera, "", true)
	knows(t, camera, laptop, "", true)
	must(t, os.MkdirAll(camera.folder, 0o755))
	must(t, os.WriteFile(filepath.Join(camera.folder, "shot.jpg"), []byte("shot"), 0o644))
	must(t, camera.AddFolder(config.Folder{ID: "f", Path: camera.folder, Type: "sendonly", Devices: []string{laptop.ID().String()}}))
	must(t, laptop.AddFolder(config.Folder{ID: "f", Path: laptop.folder, Devices: []string{camera.ID().String()}}))
	waitFor(t, "the shot on the laptop", 30*time.Second, func() bool { return saved(t, laptop) == 1 })
	camera.Stop()
	waitFor(t, "the camera gone", 30*time.Second, func() bool { return !laptop.Model().Connected(camera.ID()) })
	writeFiles(t, laptop, "added", 2)
	elsewhere(t, laptop, 2, nil)
	ahead.Store(int64(25 * time.Hour))
	if st := laptop.Status(); st.State != StateOK {
		t.Errorf("a day later: %s, %+v", st.State, st.Problems)
	}
}

// TestChangesWaitingBothWays: what an absent device has and what it lacks
// are said together.
func TestChangesWaitingBothWays(t *testing.T) {
	var ahead atomic.Int64
	laptop, hub := newTestNodeWith(t, "laptop", aheadBy(&ahead)), newTestNodeWith(t, "hub", aheadBy(&ahead))
	link(t, laptop, hub)
	waitFor(t, "connection", 20*time.Second, func() bool { return laptop.Model().Connected(hub.ID()) && hub.Model().Connected(laptop.ID()) })
	must(t, laptop.SetPaused("f", true))
	writeFiles(t, hub, "there", 2)
	needs(t, laptop, 2)
	hub.Stop()
	waitFor(t, "the hub gone", 30*time.Second, func() bool { return !laptop.Model().Connected(hub.ID()) })
	must(t, laptop.SetPaused("f", false))
	waitFor(t, "the laptop at rest", 30*time.Second, func() bool {
		st, err := laptop.Folder("f")
		return err == nil && st.State == engine.StateIdle
	})
	ahead.Store(int64(25 * time.Hour))
	p := folderProblem(laptop, "f", "waiting-peer")
	if p == nil || !strings.Contains(p.Message, "2 changes to receive") || strings.Contains(p.Message, "send") {
		t.Errorf("only changes to receive: %+v", p)
	}
	writeFiles(t, laptop, "here", 3)
	elsewhere(t, laptop, 3, map[*tnode]int{hub: 3})
	p = folderProblem(laptop, "f", "waiting-peer")
	if p == nil || !strings.Contains(p.Message, "2 changes to receive") || !strings.Contains(p.Message, "3 files to send") {
		t.Errorf("changes both ways: %+v", p)
	}
}
