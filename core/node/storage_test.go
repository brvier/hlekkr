package node

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"hlekkr/core/brand"
	"hlekkr/core/config"
	"hlekkr/core/engine"
	"hlekkr/core/fsys"
	"hlekkr/core/model"
)

// nas is a network share whose server can go away: whoever asks it something
// is then kept waiting until it is back.
type nas struct {
	mu       sync.Mutex
	back     chan struct{} // closed once it is back; nil: it is there
	kept     int           // the calls that wait
	openings int           // how many engines have worked on it
}

func (s *nas) goAway() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.back == nil {
		s.back = make(chan struct{})
	}
}

func (s *nas) comeBack() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.back != nil {
		close(s.back)
		s.back = nil
	}
}

func (s *nas) answer() {
	s.mu.Lock()
	back := s.back
	if back != nil {
		s.kept++
	}
	s.mu.Unlock()
	if back != nil {
		<-back
		s.mu.Lock()
		s.kept--
		s.mu.Unlock()
	}
}

func (s *nas) keeps() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.kept
}

func (s *nas) opened() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.openings
}

// inTime runs fn, which must not wait for the share. If it does, the share
// comes back, so that the test can end.
func (s *nas) inTime(t *testing.T, what string, fn func()) {
	t.Helper()
	late := time.AfterFunc(30*time.Second, func() {
		t.Errorf("%s waits for a storage that does not answer", what)
		s.comeBack()
	})
	fn()
	if !late.Stop() {
		t.FailNow()
	}
}

// nasFS is the directory of a folder on the share, opened once.
type nasFS struct {
	fsys.FS
	s    *nas
	work sync.Once
}

// atWork is called by what only an engine does: a directory can be looked at,
// or be asked whether it is there, without one.
func (f *nasFS) atWork() {
	f.work.Do(func() {
		f.s.mu.Lock()
		defer f.s.mu.Unlock()
		f.s.openings++
	})
	f.s.answer()
}

func (f *nasFS) Lstat(name string) (fs.FileInfo, error) {
	f.s.answer()
	return f.FS.Lstat(name)
}

func (f *nasFS) Space() (free, total int64, err error) {
	f.s.answer()
	return f.FS.Space()
}

func (f *nasFS) ReadDir(name string) ([]fs.FileInfo, error) {
	f.atWork()
	return f.FS.ReadDir(name)
}

func (f *nasFS) Open(name string) (fsys.File, error) {
	f.atWork()
	return f.FS.Open(name)
}

func (f *nasFS) OpenFile(name string, flag int, perm fs.FileMode) (fsys.File, error) {
	f.atWork()
	return f.FS.OpenFile(name, flag, perm)
}

// onNAS puts the folders whose directory is called "nas" on the share. wait
// is how long the node waits for a storage.
func onNAS(s *nas, wait time.Duration) func(*Options) {
	return func(o *Options) {
		o.StorageWait = wait
		o.FS = func(root string) (fsys.FS, error) {
			disk, err := fsys.NewBasicFS(root)
			if err != nil || filepath.Base(root) != "nas" {
				return disk, err
			}
			return &nasFS{FS: disk, s: s}, nil
		}
	}
}

// withNAS makes a device with a folder on its disk, "docs", and one on a
// share, "nas", both shared with another device, whose options beta sets.
func withNAS(t *testing.T, wait time.Duration, beta func(*Options)) (a, b *tnode, s *nas) {
	t.Helper()
	s = &nas{}
	a, b = newTestNodeWith(t, "alpha", onNAS(s, wait)), newTestNodeWith(t, "beta", beta)
	pairAll(t, b, a)
	for _, id := range []string{"docs", "nas"} {
		for _, p := range [][2]*tnode{{a, b}, {b, a}} {
			must(t, p[0].AddFolder(config.Folder{ID: id, Path: filepath.Join(p[0].dir, id), Devices: []string{p[1].ID().String()}}))
		}
		put(t, a, id, "first")
		arrives(t, b, id, "first")
	}
	return a, b, s
}

// put writes a file, whose name is its content, in a folder of withNAS.
func put(t *testing.T, n *tnode, folder, name string) {
	t.Helper()
	must(t, os.WriteFile(filepath.Join(n.dir, folder, name), []byte(name), 0o644))
}

func arrives(t *testing.T, n *tnode, folder, name string) {
	t.Helper()
	waitFor(t, name+" in "+folder+" on "+n.Name(), 60*time.Second, func() bool {
		return readFile(filepath.Join(n.dir, folder, name)) == name
	})
}

// silent waits until a node says that the storage of its folder "nas" does not
// answer.
func silent(t *testing.T, n *tnode) {
	t.Helper()
	waitFor(t, "the storage reported", 60*time.Second, func() bool {
		p := folderProblem(n, "nas", "folder-error")
		return p != nil && strings.Contains(p.Message, "does not answer")
	})
}

// stuck has the scan of the folder "nas" wait for its storage.
func stuck(t *testing.T, n *tnode, s *nas) {
	t.Helper()
	waitFor(t, "a first scan", 30*time.Second, func() bool {
		f, err := n.Folder("nas")
		return err == nil && f.State == engine.StateIdle && !f.LastScan.IsZero()
	})
	s.goAway()
	must(t, n.Rescan("nas"))
	waitFor(t, "the scan to wait for the storage", 30*time.Second, func() bool { return s.keeps() > 0 })
}

// TestStartBesideASilentStorage: the server of a network share is off when the
// daemon starts. The other folders work, the one on the share says what it
// waits for, and goes on by itself once the server is back.
func TestStartBesideASilentStorage(t *testing.T) {
	a, b, s := withNAS(t, time.Second, nil)
	defer s.comeBack()
	addrs := a.ListenAddrs()
	a.Stop()
	s.goAway()
	s.inTime(t, "the start", func() { a = reopened(t, a, addrs) })
	put(t, a, "docs", "from alpha")
	arrives(t, b, "docs", "from alpha")
	put(t, b, "docs", "from beta")
	arrives(t, a, "docs", "from beta")
	silent(t, a)
	f, err := a.Folder("nas")
	must(t, err)
	if f.State != engine.StateError || f.Path != filepath.Join(a.dir, "nas") || !slices.Equal(f.Devices, []string{b.ID().String()}) {
		t.Errorf("the folder is not described: %+v", f)
	}
	if f, _ := a.Folder("docs"); f.State == engine.StateError {
		t.Errorf("the other folder is in error: %s", f.Error)
	}

	put(t, a, "nas", "meanwhile")
	s.comeBack()
	arrives(t, b, "nas", "meanwhile")
	waitFor(t, "the end of the problem", 30*time.Second, func() bool { return a.Status().State == StateOK })
}

// TestSilentStorageHoldsUpNothingElse: the server of a share goes away while
// the daemon runs. Neither the settings, nor what another device decides, nor
// the stop of the daemon wait for it.
func TestSilentStorageHoldsUpNothingElse(t *testing.T) {
	a, b, s := withNAS(t, time.Second, nil)
	defer s.comeBack()
	x := newTestNode(t, "gamma")
	pairAll(t, b, x)
	waitFor(t, "alpha to know gamma", 30*time.Second, func() bool { return a.Model().IsKnown(x.ID()) })
	must(t, a.ShareFolder("nas", x.ID()))
	stuck(t, a, s)
	// What another device has for it comes by the same way as for the others.
	put(t, b, "nas", "for later")
	waitFor(t, "alpha to hear of a file for the share", 30*time.Second, func() bool {
		f, _ := a.Folder("nas")
		return f.NeedFiles == 1
	})
	put(t, b, "docs", "beside it")
	arrives(t, a, "docs", "beside it")
	silent(t, a)

	s.inTime(t, "the pause of the folder", func() { must(t, a.SetPaused("nas", true)) })
	s.inTime(t, "a setting of another folder", func() {
		must(t, a.SetPaused("docs", true))
		must(t, a.SetPaused("docs", false))
	})
	// Heard from a session, which has the other folders to exchange.
	must(t, b.RevokePeer(x.ID()))
	waitFor(t, "alpha to follow the removal of gamma", 30*time.Second, func() bool {
		return !a.Model().IsKnown(x.ID()) && !shares(a, "nas", x.ID())
	})
	put(t, b, "docs", "after the removal")
	arrives(t, a, "docs", "after the removal")
	s.inTime(t, "the removal of a device", func() { must(t, a.RevokePeer(b.ID())) })
	s.inTime(t, "the stop", a.Stop)
}

// TestSilentFolderLeavesRoomForTheOthers: a device answers a number of
// requests of another one at a time. Those for the files of a storage that does
// not answer do not keep the other folders from being served.
func TestSilentFolderLeavesRoomForTheOthers(t *testing.T) {
	const places = 64 // protocol.SessionOptions.MaxPendingRequests
	a, b, s := withNAS(t, 5*time.Second, func(o *Options) { o.Session.RequestTimeout = 200 * time.Millisecond })
	defer s.comeBack()
	must(t, b.SetPaused("nas", true))
	for i := range 2 * places {
		put(t, a, "nas", fmt.Sprintf("photo %d", i))
	}
	waitFor(t, "the photos to be scanned", 60*time.Second, func() bool {
		f, err := a.Folder("nas")
		return err == nil && f.LocalFiles == 2*places+1 && f.State == engine.StateIdle
	})
	s.goAway()
	must(t, b.SetPaused("nas", false))
	waitFor(t, "beta to take every place", 3*time.Minute, func() bool { return s.keeps() >= places })
	put(t, a, "docs", "letter")
	waitFor(t, "a file of the other folder", 3*time.Minute, func() bool {
		return readFile(filepath.Join(b.dir, "docs", "letter")) == "letter"
	})
	s.comeBack()
	waitFor(t, "the photos", 5*time.Minute, func() bool {
		got, _ := filepath.Glob(filepath.Join(b.dir, "nas", "photo *"))
		return len(got) == 2*places
	})
}

// TestFolderIsNeverOpenedTwice: two engines at work on the same files can lose
// some. As long as one waits for its storage, none takes its place, whatever is
// asked; what was asked last is done once it has ended.
func TestFolderIsNeverOpenedTwice(t *testing.T) {
	a, b, s := withNAS(t, time.Second, nil)
	defer s.comeBack()
	stuck(t, a, s)
	before := s.opened()
	s.inTime(t, "the settings", func() {
		must(t, a.SetPaused("nas", true))
		must(t, a.UnshareFolder("nas", b.ID()))
		must(t, a.SetPaused("nas", false))
	})
	silent(t, a)
	if n := s.opened(); n != before {
		t.Fatalf("opened %d times while the engine before is at work", n-before)
	}
	put(t, a, "nas", "alone")
	s.comeBack()
	waitFor(t, "the folder with its last settings", 60*time.Second, func() bool { return indexed(a, "nas", "alone") })
	if n := s.opened(); n != before+1 {
		t.Errorf("opened %d times for one change of its settings", n-before)
	}
	if devices := a.Model().FolderDevices("nas"); len(devices) != 0 {
		t.Errorf("still shared with %v", devices)
	}

	// Removed, it is not opened again, under its name nor under another one.
	stuck(t, a, s)
	before = s.opened()
	s.inTime(t, "the removal", func() { must(t, a.RemoveFolder("nas")) })
	if _, err := a.Folder("nas"); !errors.Is(err, ErrNotFound) {
		t.Errorf("a removed folder is shown: %v", err)
	}
	again := config.Folder{ID: "nas", Path: filepath.Join(a.dir, "nas")}
	for _, id := range []string{"nas", "NAS", "other"} {
		again.ID = id
		s.inTime(t, "adding it again", func() {
			if err := a.AddFolder(again); err == nil {
				t.Errorf("added again as %s, although its engine is still at work", id)
			}
		})
	}
	s.comeBack()
	again.ID = "nas"
	waitFor(t, "the end of the removed folder", 60*time.Second, func() bool { return a.AddFolder(again) == nil })
	waitFor(t, "the folder added again", 60*time.Second, func() bool { return indexed(a, "nas", "alone") })
	if n := s.opened(); n != before+1 {
		t.Errorf("opened %d times", n-before)
	}
	arrives(t, a, "nas", "alone")
}

// TestIndexOfAFolderRemovedMeanwhile: the index goes with the folder, once the
// engine that uses it has ended.
func TestIndexOfAFolderRemovedMeanwhile(t *testing.T) {
	a, _, s := withNAS(t, time.Second, nil)
	defer s.comeBack()
	stuck(t, a, s)
	s.inTime(t, "the removal", func() { must(t, a.RemoveFolder("nas")) })
	if !exists(a.dbPath("nas")) {
		t.Fatal("deleted under the engine that uses it")
	}
	s.comeBack()
	waitFor(t, "the index to be deleted", 60*time.Second, func() bool { return !exists(a.dbPath("nas")) })
	if readFile(filepath.Join(a.dir, "nas", "first")) != "first" {
		t.Error("the files of the folder were touched")
	}
}

// TestFolderStartedAgainKeepsItsState: a folder is started again after a
// change of its settings, which can last. Until then, it is neither lost nor in
// error, here nor for the group, and what it had to say is still said: a
// problem that comes and goes is notified each time. A command that needs it is
// told to try again.
func TestFolderStartedAgainKeepsItsState(t *testing.T) {
	a, b, s := withNAS(t, time.Minute, nil)
	defer s.comeBack()
	put(t, a, "nas", "note"+brand.ConflictMarker+"ABCDEFG-20260102-030405.txt")
	waitFor(t, "the conflict copy", 30*time.Second, func() bool { return folderProblem(a, "nas", "conflict") != nil })
	stuck(t, a, s)
	before, err := a.Folder("nas")
	must(t, err)
	_, events, cancel := a.Events().Subscribe(1 << 62)
	defer cancel()
	changed := make(chan error, 1)
	go func() { changed <- a.UnshareFolder("nas", b.ID()) }()
	waitFor(t, "the folder to be started again", 30*time.Second, func() bool {
		_, err := a.runner("nas")
		return err != nil
	})

	f, err := a.Folder("nas")
	must(t, err)
	if f.State != engine.StateScanning || f.Error != "" || f.LocalFiles != before.LocalFiles || f.Sequence != before.Sequence {
		t.Errorf("shown as %+v, it was %+v", f, before)
	}
	if len(f.Devices) != 0 {
		t.Error("the new setting is not shown")
	}
	for _, p := range a.Status().Problems {
		if p.Kind != "conflict" {
			t.Errorf("a passing state is a problem: %+v", p)
		}
	}
	if folderProblem(a, "nas", "conflict") == nil {
		t.Error("the conflict is no longer shown")
	}
	a.refreshReport()
	time.Sleep(200 * time.Millisecond)
	if p := remoteProblem(b, a, "folder-error"); p != nil {
		t.Errorf("announced to the group: %+v", p)
	}
	if ex := a.Exchanged(); ex.Done {
		t.Error("everything is said to be exchanged, although the folder is not ready")
	}
	for what, do := range map[string]func() error{
		"the conflicts": func() error { _, err := a.Conflicts("nas"); return err },
		"the files":     func() error { _, err := a.FolderFiles("nas", "", 0); return err },
		"the copies":    func() error { _, err := a.FolderBackup("nas"); return err },
		"the deletions": func() error { return a.ConfirmDeletions("nas", 0) },
		"the key":       func() error { _, err := a.RotateKey("nas"); return err },
		"a choice":      func() error { _, err := a.ResolveConflict("nas", "x", engine.KeepBoth); return err },
	} {
		if err := do(); !errors.Is(err, ErrNotReady) || errors.Is(err, ErrNotFound) {
			t.Errorf("%s: %v", what, err)
		}
	}

	s.comeBack()
	must(t, <-changed)
	if _, err := a.Conflicts("nas"); err != nil {
		t.Errorf("once ready: %v", err)
	}
	for {
		select {
		case e := <-events:
			if e.Folder == "nas" && e.Type == string(engine.EventFolderError) {
				t.Errorf("event %+v", e)
			}
			if e.Type == "folder-devices-changed" {
				return
			}
		case <-time.After(30 * time.Second):
			t.Fatal("no word of the change")
		}
	}
}

// TestStopWithASilentStorage: the daemon stops although a scan waits for its
// storage, with its state written. Nobody else works on its folders until that
// scan has ended.
func TestStopWithASilentStorage(t *testing.T) {
	a, _, s := withNAS(t, time.Second, nil)
	defer s.comeBack()
	stuck(t, a, s)
	must(t, os.Remove(a.statePath()))
	s.inTime(t, "the stop", a.Stop)
	if !exists(a.statePath()) {
		t.Error("the state was not written")
	}
	other, err := New(a.opts)
	must(t, err)
	if err := other.Start(context.Background()); err == nil {
		other.Stop()
		t.Error("another daemon starts beside the scan")
	}
	if err := a.Start(context.Background()); err == nil || !strings.Contains(err.Error(), "nas") {
		t.Errorf("started beside its own scan: %v", err)
	}
	put(t, a, "nas", "later")
	s.comeBack()
	waitFor(t, "the end of the scan", 30*time.Second, func() bool { return a.Start(context.Background()) == nil })
	waitFor(t, "the folder", 30*time.Second, func() bool { return indexed(a, "nas", "later") })
}

// TestAddFolderOnASilentStorage: the folder is refused with the reason, and
// nothing else waits meanwhile.
func TestAddFolderOnASilentStorage(t *testing.T) {
	s := &nas{}
	a := newTestNodeWith(t, "alpha", onNAS(s, 5*time.Second))
	defer s.comeBack()
	must(t, a.AddFolder(config.Folder{ID: "docs", Path: filepath.Join(a.dir, "docs")}))
	s.goAway()
	added := make(chan error, 1)
	go func() { added <- a.AddFolder(config.Folder{ID: "share", Path: filepath.Join(a.dir, "nas")}) }()
	waitFor(t, "the storage to be asked", 30*time.Second, func() bool { return s.keeps() > 0 })
	s.inTime(t, "another setting", func() { must(t, a.SetPaused("docs", true)) })
	select {
	case <-added:
		t.Error("the other setting waited for the storage")
	default:
	}
	s.inTime(t, "the refusal", func() {
		if err := <-added; err == nil || !strings.Contains(err.Error(), "does not answer") {
			t.Errorf("answer: %v", err)
		}
	})
	checkNotAdded(t, a, "share")
}

// TestOfTwoFoldersTheFirstRuns: folders are opened at the same time. Of two
// that overlap, the first of the configuration runs, always the same one.
func TestOfTwoFoldersTheFirstRuns(t *testing.T) {
	a := newTestNode(t, "alpha")
	data, link := filepath.Join(a.dir, "data"), filepath.Join(t.TempDir(), "link")
	must(t, os.MkdirAll(filepath.Join(data, "docs"), 0o755))
	must(t, os.Symlink(data, link))
	around, inside := filepath.Join(link, "docs"), data
	for i := range 10 {
		if i == 5 {
			around, inside = inside, around
		}
		text := ""
		for id, path := range map[string]string{"first": around, "second": inside} {
			block := fmt.Sprintf("[[folders]]\nid = %q\npath = %q\n\n", id, path)
			if id == "first" {
				text = block + text
			} else {
				text += block
			}
		}
		a = reopen(t, a, func(toml string) string {
			head, _, _ := strings.Cut(toml, "[[folders]]")
			return head + "\n" + text + strings.Repeat("\n", i)
		})
		waitFor(t, "the second folder to be refused", 30*time.Second, func() bool {
			return strings.Contains(problemOf(a, "folder-error", "second"), "overlaps folder first")
		})
		if msg := problemOf(a, "folder-error", "first"); msg != "" {
			t.Fatalf("the first folder does not run: %s", msg)
		}
	}
}

// TestCommandsBesideOneThatWaits: a command that waits for a storage holds
// nothing that the others need.
func TestCommandsBesideOneThatWaits(t *testing.T) {
	a, b, s := withNAS(t, time.Minute, nil)
	defer s.comeBack()
	stuck(t, a, s)
	paused := make(chan error, 1)
	go func() { paused <- a.SetPaused("nas", true) }()
	waitFor(t, "the change to be saved", 30*time.Second, func() bool {
		f, _ := a.Config().Folder("nas")
		return f.Paused
	})
	s.inTime(t, "one of the other commands", func() {
		must(t, a.AddFolder(config.Folder{ID: "new", Path: filepath.Join(a.dir, "new")}))
		must(t, a.ShareFolder("new", b.ID()))
		must(t, a.SetFolderNetwork("docs", config.NetworkWiFiOnly, nil))
		must(t, a.AddPeer(config.Peer{ID: b.ID().String(), Name: "BETA"}))
		must(t, a.RemoveFolder("new"))
		a.Status()
	})
	select {
	case err := <-paused:
		t.Fatalf("the pause did not wait: %v", err)
	default:
	}
	if d, _ := a.Model().Device(b.ID()); d.Name != "BETA" || d.Trust != model.Trusted {
		t.Errorf("device %+v", d)
	}
	s.comeBack()
	must(t, <-paused)
}
