package node

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"hlekkr/core/config"
	"hlekkr/core/engine"
	"hlekkr/core/fsys"
	"hlekkr/core/identity"
	"hlekkr/core/index"
	"hlekkr/core/protocol/pb"
)

// reopened starts a stopped node again, as a new process does: with the
// same files, listening on the same address.
func reopened(t *testing.T, n *tnode, addrs []string) *tnode {
	t.Helper()
	c, err := config.Load(n.paths.ConfigFile)
	must(t, err)
	c.Device.Listen = addrs
	must(t, c.Save(n.paths.ConfigFile))
	again, err := New(n.opts)
	must(t, err)
	must(t, again.Start(context.Background()))
	t.Cleanup(again.Stop)
	return &tnode{Node: again, dir: n.dir, folder: n.folder}
}

// slowLink forwards connections to target, target's answers at most at rate
// bytes per second.
func slowLink(t *testing.T, target string, rate int) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	must(t, err)
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			u, err := net.Dial("tcp", target)
			if err != nil {
				c.Close()
				continue
			}
			go func() {
				defer u.Close()
				io.Copy(u, c)
			}()
			go func() {
				defer c.Close()
				buf := make([]byte, 16<<10)
				for {
					n, err := u.Read(buf)
					time.Sleep(time.Duration(n) * time.Second / time.Duration(rate))
					if _, werr := c.Write(buf[:n]); err != nil || werr != nil {
						return
					}
				}
			}()
		}
	}()
	return ln.Addr().String()
}

// TestScanOwedOnceTheRootIsBack: a disk mounted after the daemon started
// holds an edit made elsewhere. It is seen even when another device's change
// arrives first, not at the next periodic rescan.
func TestScanOwedOnceTheRootIsBack(t *testing.T) {
	a := newTestNode(t, "alpha")
	must(t, a.AddFolder(config.Folder{ID: "f", Path: a.folder}))
	notes := filepath.Join(a.folder, "notes")
	must(t, os.WriteFile(notes, []byte("v1"), 0o644))
	recorded := func(size int) bool {
		r, err := a.runner("f")
		if err != nil {
			return false
		}
		e, err := r.db.Local("notes")
		return err == nil && e != nil && e.Size == int64(size)
	}
	waitFor(t, "a first version", 30*time.Second, func() bool { return recorded(len("v1")) })
	addrs := a.ListenAddrs()
	a.Stop()
	away := a.folder + ".away"
	must(t, os.Rename(a.folder, away))
	must(t, os.WriteFile(filepath.Join(away, "notes"), []byte("v2, longer"), 0o644))

	a = reopened(t, a, addrs)
	waitFor(t, "the missing root", 30*time.Second, func() bool { return hasProblem(a, "root-missing") })
	r, err := a.runner("f")
	must(t, err)
	must(t, os.Rename(away, a.folder))
	r.requestPull() // what an update from another device does
	waitFor(t, "the edit", 60*time.Second, func() bool { return recorded(len("v2, longer")) })
	waitFor(t, "the end of the problem", 30*time.Second, func() bool { return a.Status().State == StateOK })
}

// TestChangeLeavesDuringAPull: while a device receives a large folder over an
// ordinary link, which takes hours, what the user writes there is scanned and
// sent without waiting for the end, noticed or asked for.
func TestChangeLeavesDuringAPull(t *testing.T) {
	a, b := newTestNode(t, "alpha"), newTestNode(t, "beta")
	link := slowLink(t, a.ListenAddrs()[0], 1<<20)
	must(t, a.AddPeer(config.Peer{ID: b.ID().String(), Name: "beta"}))
	must(t, b.AddPeer(config.Peer{ID: a.ID().String(), Name: "alpha", Addresses: []string{link}}))
	must(t, os.MkdirAll(a.folder, 0o755))
	const files = 120 // two minutes
	for i := range files {
		must(t, os.WriteFile(filepath.Join(a.folder, fmt.Sprintf("photo%03d", i)), randomBytes(1<<20), 0o644))
	}
	must(t, a.AddFolder(config.Folder{ID: "f", Path: a.folder, Devices: []string{b.ID().String()}}))
	must(t, b.AddFolder(config.Folder{ID: "f", Path: b.folder, Devices: []string{a.ID().String()}}))
	received := func() int {
		got, _ := filepath.Glob(filepath.Join(b.folder, "photo*"))
		return len(got)
	}
	waitFor(t, "a first file", 60*time.Second, func() bool { return received() > 0 })
	for _, name := range []string{"noticed", "asked"} {
		must(t, os.WriteFile(filepath.Join(b.folder, name), []byte("urgent"), 0o644))
		if name == "asked" {
			must(t, b.Rescan("f"))
		}
		waitFor(t, "the change "+name+" on alpha", 5*time.Minute, func() bool {
			return readFile(filepath.Join(a.folder, name)) == "urgent"
		})
		if n := received(); n == files {
			t.Fatalf("the change %s waited for the end of the reception", name)
		}
	}
	// What gave way goes on.
	before := received()
	waitFor(t, "more files", 2*time.Minute, func() bool { return received() > before })
}

// TestUnreadableFileIsNotLookedForInARow: another device has a file under a
// name that is taken here by one that cannot be read. No scan can record it:
// the folder, which may be large, is not scanned again and again for it.
func TestUnreadableFileIsNotLookedForInARow(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads everything")
	}
	a := newTestNode(t, "alpha")
	must(t, os.MkdirAll(a.folder, 0o755))
	must(t, os.WriteFile(filepath.Join(a.folder, "notes"), []byte("notes"), 0o644))
	must(t, os.WriteFile(filepath.Join(a.folder, "secret"), []byte("mine"), 0))
	must(t, a.AddFolder(config.Folder{ID: "f", Path: a.folder}))
	waitFor(t, "a first scan", 30*time.Second, func() bool { return indexed(a, "f", "notes") })
	r, err := a.runner("f")
	must(t, err)
	content := []byte("theirs")
	sum := sha256.Sum256(content)
	theirs := &pb.FileInfo{Name: "secret", Type: pb.FileType_FILE, Size: int64(len(content)), Permissions: 0o644,
		ModifiedNs: time.Now().UnixNano(), Sequence: 1, Version: index.Update(nil, 42, time.Now().Unix()),
		Blocks: []*pb.BlockInfo{{Hash: sum[:], Size: uint32(len(content))}}}
	_, err = r.eng.ApplyRemote(identity.ComputeID([]byte("far"), nil), index.NewBatch([]byte("index"), nil, []*pb.FileInfo{theirs}))
	must(t, err)
	r.requestPull()
	time.Sleep(3 * time.Second)
	_, events, cancel := a.Events().Subscribe(1 << 62)
	defer cancel()
	scans := 0
	for end := time.After(6 * time.Second); ; {
		select {
		case e := <-events:
			if e.Type == string(engine.EventFolderState) && e.Message == string(engine.StateScanning) {
				scans++
			}
			continue
		case <-end:
		}
		break
	}
	if scans > 1 {
		t.Errorf("%d scans in 6 s", scans)
	}
	must(t, os.Remove(filepath.Join(a.folder, "secret")))
	must(t, os.WriteFile(filepath.Join(a.folder, "secret"), []byte("mine, for the others"), 0o644))
	waitFor(t, "the file once it can be read", 30*time.Second, func() bool { return indexed(a, "f", "secret") })
}

// TestFileBeingWrittenIsNotReadInARow: a file that something writes without a
// pause cannot be indexed. It is read again after a pause, not at once.
func TestFileBeingWrittenIsNotReadInARow(t *testing.T) {
	a := newTestNode(t, "alpha")
	must(t, a.AddFolder(config.Folder{ID: "f", Path: a.folder}))
	waitFor(t, "a first scan", 30*time.Second, func() bool {
		f, _ := a.Folder("f")
		return f.State == engine.StateIdle && !f.LastScan.IsZero()
	})
	_, events, cancel := a.Events().Subscribe(1 << 62)
	defer cancel()
	f, err := os.Create(filepath.Join(a.folder, "disk.img"))
	must(t, err)
	defer f.Close()
	const size = 64 << 20
	must(t, f.Truncate(size))
	stop := make(chan struct{})
	defer close(stop)
	go func() {
		for i := int64(0); ; i++ {
			select {
			case <-stop:
				return
			case <-time.After(5 * time.Millisecond):
				f.WriteAt([]byte{byte(i), 1}, i%size)
			}
		}
	}()
	var last time.Time
	for scans := 0; scans < 5; {
		select {
		case e := <-events:
			if e.Type != string(engine.EventFolderState) || e.Message != string(engine.StateScanning) {
				continue
			}
			if d := e.Time.Sub(last); d < debounceQuiet {
				t.Fatalf("read again %s after the start of the previous reading", d)
			}
			last = e.Time
			scans++
		case <-time.After(60 * time.Second):
			t.Fatalf("no reading for a minute, %d so far", scans)
		}
	}
}

// scansOf returns a function that waits for the next scan of the folder f, for
// a minute, and tells when it began and ended.
func scansOf(t *testing.T, n *tnode) (next func(what string) (began, ended time.Time)) {
	t.Helper()
	_, events, cancel := n.Events().Subscribe(1 << 62)
	t.Cleanup(cancel)
	return func(what string) (began, ended time.Time) {
		t.Helper()
		timeout := time.After(time.Minute)
		for {
			select {
			case e := <-events:
				switch {
				case e.Type != string(engine.EventFolderState):
				case e.Message == string(engine.StateScanning):
					began = e.Time
				case !began.IsZero():
					return began, e.Time
				}
			case <-timeout:
				t.Fatalf("no scan for a minute, %s", what)
			}
		}
	}
}

// TestExcludedNamesCauseNoScan: a log or a directory of dependencies left out
// of the folder is written all day, and the folder may be large.
func TestExcludedNamesCauseNoScan(t *testing.T) {
	a := newTestNode(t, "alpha")
	in := func(name string) string { return filepath.Join(a.folder, filepath.FromSlash(name)) }
	must(t, os.MkdirAll(in("app/node_modules/lib"), 0o755))
	must(t, a.AddFolder(config.Folder{ID: "f", Path: a.folder, Ignore: []string{"*.log", "node_modules"}}))
	lastScan := func() time.Time {
		f, err := a.Folder("f")
		must(t, err)
		return f.LastScan
	}
	waitFor(t, "a first scan", 30*time.Second, func() bool { return !lastScan().IsZero() })
	before := lastScan()
	for i := range 30 {
		must(t, os.WriteFile(in("app/debug.log"), fmt.Append(nil, i), 0o644))
		must(t, os.WriteFile(in(fmt.Sprintf("app/node_modules/lib/%d.js", i)), nil, 0o644))
		time.Sleep(100 * time.Millisecond)
	}
	time.Sleep(4 * debounceQuiet)
	if after := lastScan(); !after.Equal(before) {
		t.Error("the folder was scanned for files that are not synchronized")
	}
	// They are, once they have a name that is.
	must(t, os.Rename(in("app/node_modules"), in("app/vendor")))
	waitFor(t, "the directory renamed", 30*time.Second, func() bool { return indexed(a, "f", "app/vendor/lib/29.js") })
	must(t, os.WriteFile(in("app/vendor/lib/new.js"), nil, 0o644))
	waitFor(t, "what is written in it since", 30*time.Second, func() bool { return indexed(a, "f", "app/vendor/lib/new.js") })
}

// slowDir is the directory of a large folder: listing it takes a while.
type slowDir struct{ fsys.FS }

func (d slowDir) ReadDir(name string) ([]fs.FileInfo, error) {
	if name == "." {
		time.Sleep(200 * time.Millisecond)
	}
	return d.FS.ReadDir(name)
}

// TestScansThatFindNothingAreSpaced: a program that touches a file again and
// again, without changing it, does not have a large folder scanned without a
// pause. A change puts an end to it, and what the user asks for does not wait.
func TestScansThatFindNothingAreSpaced(t *testing.T) {
	a := newTestNodeWith(t, "alpha", func(o *Options) {
		o.FS = func(root string) (fsys.FS, error) {
			disk, err := fsys.NewBasicFS(root)
			return slowDir{disk}, err
		}
	})
	state := filepath.Join(a.folder, "state.json")
	must(t, os.MkdirAll(a.folder, 0o755))
	must(t, os.WriteFile(state, []byte("{}"), 0o644))
	next := scansOf(t, a)
	must(t, a.AddFolder(config.Folder{ID: "f", Path: a.folder}))
	_, last := next("the first one")
	touch := func() { must(t, os.Chmod(state, 0o644)) }
	wait := func(what string) (pause time.Duration) {
		t.Helper()
		began, ended := next(what)
		pause, last = began.Sub(last), ended
		return pause
	}
	touch()
	wait("after a first touch")
	for _, least := range []time.Duration{time.Second, 2 * time.Second, 4 * time.Second} {
		touch()
		if pause := wait("after another touch"); pause < least {
			t.Errorf("scanned again %s after a scan that found nothing, want %s at least", pause, least)
		}
	}
	// The watcher is not listened to for 8 seconds now.
	must(t, a.Rescan("f"))
	if pause := wait("asked for"); pause > 6*time.Second {
		t.Errorf("a scan asked for came %s after the previous one", pause)
	}
	must(t, os.WriteFile(filepath.Join(a.folder, "notes"), []byte("v1"), 0o644))
	wait("after a change")
	if !indexed(a, "f", "notes") {
		t.Error("the change was not recorded")
	}
	must(t, os.WriteFile(filepath.Join(a.folder, "more"), []byte("v1"), 0o644))
	if pause := wait("after another change"); pause > 6*time.Second {
		t.Errorf("a change was scanned %s after the one before", pause)
	}
	if !indexed(a, "f", "more") {
		t.Error("the other change was not recorded")
	}
}

// TestSpacingOfScans: how long the watcher is not listened to after each scan
// of a row that found nothing.
func TestSpacingOfScans(t *testing.T) {
	const ms = time.Millisecond
	for cost, want := range map[time.Duration][]time.Duration{
		2 * ms:    {200 * ms, 200 * ms}, // a small folder: a hundredth of the time is soon over
		50 * ms:   {1000 * ms, 2000 * ms, 4000 * ms, 5000 * ms, 5000 * ms},
		time.Hour: {1000 * ms, 2000 * ms, 4000 * ms, 8000 * ms, 16000 * ms, 32000 * ms, time.Minute, time.Minute},
	} {
		var pause time.Duration
		for i, w := range want {
			if pause = spacing(pause, cost, pause+debounceMax); pause != w {
				t.Fatalf("scans of %s: pause %d of %s, want %s", cost, i+1, pause, w)
			}
		}
		if after := spacing(pause, cost, time.Hour); after != want[0] {
			t.Errorf("scans of %s: %s after a calm hour, want %s", cost, after, want[0])
		}
	}
}

// TestRespite: during a reception, the scans take a tenth of the time, a change
// waits for five minutes at most, and no folder is so large that nothing comes.
func TestRespite(t *testing.T) {
	for cost, want := range map[time.Duration]time.Duration{
		0:                0,
		2 * time.Second:  20 * time.Second,
		30 * time.Second: 5 * time.Minute,
		2 * time.Minute:  5 * time.Minute,
		10 * time.Minute: 10 * time.Minute,
	} {
		if got := respite(cost); got != want {
			t.Errorf("after a scan of %s: %s, want %s", cost, got, want)
		}
	}
}

// writtenFile is a disk where the file "written" grows each time it is read,
// and where reading any other one takes a while.
type writtenFile struct {
	fsys.FS
	dir string
}

func (d writtenFile) Open(name string) (fsys.File, error) {
	if name == "written" {
		f, err := os.OpenFile(filepath.Join(d.dir, name), os.O_WRONLY|os.O_APPEND, 0)
		if err != nil {
			return nil, err
		}
		if _, err := f.WriteString("more"); err != nil {
			return nil, err
		}
		if err := f.Close(); err != nil {
			return nil, err
		}
	} else {
		time.Sleep(300 * time.Millisecond)
	}
	return d.FS.Open(name)
}

// TestOnlyNoticesAreSpaced: a scan that finds something puts an end to the
// pauses, whatever it was owed to. One that was asked for, or that came at its
// time, and finds nothing says nothing of what the watcher notices. A file that
// something goes on writing is nothing to find: its folder would be scanned
// without a pause. What a scan costs does not count the files it reads.
func TestOnlyNoticesAreSpaced(t *testing.T) {
	dir := t.TempDir()
	db, err := index.Open(filepath.Join(t.TempDir(), "index.db"), index.Options{})
	must(t, err)
	defer db.Close()
	disk, err := fsys.NewBasicFS(dir)
	must(t, err)
	r := &runner{ctx: context.Background(), eng: engine.New(engine.Config{ID: "f"}, writtenFile{disk, dir}, db, identity.DeviceID{}, time.Now, nil)}
	must(t, r.eng.Init())
	for i, s := range []struct {
		what     string
		change   bool
		onNotice bool
		paused   bool
	}{
		{"the first scan", true, false, false},
		{"asked for", false, false, false},
		{"for nothing", false, true, true},
		{"asked for since", false, false, true},
		{"for nothing again", false, true, true},
		{"for a change", true, true, false},
		{"for nothing after it", false, true, true},
		{"asked for after a change", true, false, false},
		{"for a file being written", false, true, true},
		{"for that file again", false, true, true},
		{"for a change beside it", true, true, false},
	} {
		if s.change {
			must(t, os.WriteFile(filepath.Join(dir, fmt.Sprint(i)), nil, 0o644))
		}
		if s.what == "for a file being written" {
			must(t, os.WriteFile(filepath.Join(dir, "written"), []byte("some"), 0o644))
		}
		r.onNotice = s.onNotice
		began := time.Now()
		must(t, r.scan())
		if paused := r.heedAt.After(r.scanned); paused != s.paused || r.onNotice {
			t.Errorf("scan %s: paused %v, want %v", s.what, paused, s.paused)
		}
		if took := r.scanned.Sub(began); s.change && (took < 300*time.Millisecond || r.scanCost > took-300*time.Millisecond) {
			t.Errorf("scan %s: it cost %s of %s, with a file read in 300ms", s.what, r.scanCost, took)
		}
	}
	if fi, err := db.Local("written"); err != nil || fi != nil {
		t.Errorf("the file being written is recorded as %v (%v)", fi, err)
	}
}
