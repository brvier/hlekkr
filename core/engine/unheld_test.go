package engine

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"hlekkr/core/index"
)

// lateDevice returns two devices of a folder where put was done then undone on
// the first one before the second came: it never held anything under names,
// and only knows of their deletion.
func lateDevice(t *testing.T, cfg Config, put func(n *tnode), names ...string) (pc, laptop *tnode) {
	t.Helper()
	clock := &testClock{t: time.Unix(1700000000, 0)}
	pc = newNode(t, "pc", clock, Config{SyncPermissions: true})
	cfg.SyncPermissions = true
	laptop = newNode(t, "laptop", clock, cfg)
	pc.write("kept.txt", "kept")
	put(pc)
	pc.scan()
	clock.tick()
	pc.remove(names...)
	pc.scan()
	send(t, pc, laptop)
	return pc, laptop
}

func (n *tnode) mkdir(name string) {
	n.t.Helper()
	n.clock.tick()
	if err := n.fs.UserDo(func() error { return n.fs.MkdirAll(name, 0o755) }); err != nil {
		n.t.Fatal(err)
	}
}

// series returns n names.
func series(format string, n int) (names []string) {
	for i := range n {
		names = append(names, fmt.Sprintf(format, i))
	}
	return names
}

// What a user puts under a name that was deleted elsewhere is his, also on a
// device that never held anything under that name: it stays there, and goes to
// the others.
func TestNameDeletedElsewhereBeforeThisDeviceCame(t *testing.T) {
	photos := series("photos/p%03d.jpg", 800)
	for _, c := range []struct {
		name  string
		put   func(n *tnode)
		names []string
		again func(n *tnode)
	}{
		{"a directory", func(n *tnode) { n.mkdir("New folder") }, []string{"New folder"}, nil},
		{"a file with what it held", func(n *tnode) { n.write("letter.odt", "the letter") }, []string{"letter.odt"}, nil},
		{"a file with something else", func(n *tnode) { n.write("letter.odt", "the letter") }, []string{"letter.odt"},
			func(n *tnode) { n.write("letter.odt", "another letter") }},
		{"a link", func(n *tnode) { n.fs.UserDo(func() error { return n.fs.Symlink("target", "link") }) }, []string{"link"}, nil},
		{"a directory and a file in it", func(n *tnode) { n.write("project/plan.txt", "plan") },
			[]string{"project/plan.txt", "project"}, nil},
		{"files put back from a backup", func(n *tnode) {
			for _, name := range photos {
				n.write(name, name)
			}
		}, append(photos, "photos"), nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			pc, laptop := lateDevice(t, Config{}, c.put, c.names...)
			src := newSource(pc, laptop)
			laptop.scan()
			laptop.pull(src)
			if c.again == nil {
				c.again = c.put
			}
			c.again(laptop)
			want := liveTree(laptop)
			laptop.scan()
			send(t, laptop, pc)
			if st := laptop.pull(src); st.Applied+st.Deferred+st.Failed != 0 {
				t.Errorf("the laptop had something to do: %+v", st)
			}
			pc.pull(src)
			if got := liveTree(laptop); fmt.Sprint(got) != fmt.Sprint(want) {
				t.Errorf("on the laptop: %d entries left out of %d", len(got), len(want))
			}
			if len(trashContents(laptop)) != 0 {
				t.Errorf("%d files in the trash of the laptop", len(trashContents(laptop)))
			}
			syncAll(t, pc, laptop)
			assertSame(t, pc, laptop)
			noConflictCopy(t, pc, laptop)
		})
	}
}

// The deletion of a file that a device never had goes through it all the same:
// one that still has the file may meet no other device.
func TestDeletionGoesThroughADeviceThatNeverHadTheFile(t *testing.T) {
	clock := &testClock{t: time.Unix(1700000000, 0)}
	pc, phone := newNode(t, "pc", clock, Config{}), newNode(t, "phone", clock, Config{})
	for i := range 6 {
		pc.write(fmt.Sprintf("doc%d.txt", i), fmt.Sprint(i))
	}
	syncAll(t, pc, phone)
	pc.remove("doc0.txt", "doc1.txt")
	clock.tick()
	pc.scan()
	hub := newNode(t, "hub", clock, Config{})
	syncAll(t, pc, hub)
	syncAll(t, phone, hub)
	assertSame(t, pc, hub)
	assertSame(t, hub, phone)
}

// Such a deletion is no change of this folder: nothing is needed, nothing
// shows, and it does not count against a mass deletion.
func TestDeletionOfWhatWasNeverHereShowsNowhere(t *testing.T) {
	for _, typ := range []FolderType{SendReceive, SendOnly, ReceiveOnly} {
		t.Run(typ.String(), func(t *testing.T) {
			own, sent := 0, uint64(1) // for own.txt
			if typ == ReceiveOnly {
				own, sent = 1, 0
			}
			names := series("f%02d", 20)
			pc, laptop := lateDevice(t, Config{Type: typ}, func(n *tnode) {
				for _, name := range names {
					n.write(name, name)
				}
			}, names...)
			laptop.write("own.txt", "own")
			laptop.scan()
			laptop.pull(newSource(pc))
			laptop.scan()
			for _, name := range names {
				theirs, _ := pc.db.Local(name)
				if ours := laptop.entry(name); ours == nil || !sameEntry(ours, theirs) || ours.Invalid ||
					!index.VectorEqual(ours.Version, theirs.Version) {
					t.Fatalf("%s: %v, on the PC %v", name, ours, theirs)
				}
			}
			st := laptop.status()
			if st.NeedDeletions != 0 || st.PendingDeletions != 0 || st.ReceiveOnlyChanges != own || len(st.Errors) != 0 {
				t.Errorf("status: %+v", st)
			}
			if n, err := laptop.db.DeletionsSince(time.Unix(0, 0)); err != nil || n != 0 {
				t.Errorf("%d deletions counted (%v)", n, err)
			}
			for _, e := range laptop.events {
				if e.Type == EventItemSynced && e.Name != "kept.txt" || e.Type == EventMassDeletion {
					t.Errorf("event %+v", e)
				}
			}
			// Told once: the PC has the same entries, and has nothing to say of them.
			before := pc.db.Sequence()
			send(t, laptop, pc)
			pc.scan()
			pc.pull(newSource(laptop))
			if len(pc.needs()) != 0 || pc.db.Sequence()-before != sent {
				t.Errorf("the PC needs %v, and has %d new entries", pc.needs(), pc.db.Sequence()-before)
			}
		})
	}
}

// A folder that only sends has the last word on its own files, and a folder
// that only receives keeps to itself what is put in it.
func TestNameDeletedElsewhereInAOneWayFolder(t *testing.T) {
	for _, typ := range []FolderType{SendOnly, ReceiveOnly} {
		t.Run(typ.String(), func(t *testing.T) {
			put := func(n *tnode) {
				n.mkdir("New folder")
				n.write("letter.odt", "the letter")
			}
			pc, laptop := lateDevice(t, Config{Type: typ}, put, "New folder", "letter.odt")
			src := newSource(pc, laptop)
			laptop.scan()
			laptop.pull(src)
			put(laptop)
			for range 3 {
				laptop.scan()
				pc.scan()
				send(t, laptop, pc)
				send(t, pc, laptop)
				laptop.pull(src)
				pc.pull(src)
			}
			if !laptop.exists("New folder") || laptop.read("letter.odt") != "the letter" {
				t.Errorf("on the laptop: %v", liveTree(laptop))
			}
			if there := typ == SendOnly; pc.exists("New folder") != there || pc.exists("letter.odt") != there {
				t.Errorf("on the PC: %v", liveTree(pc))
			}
			if want := map[FolderType]int{ReceiveOnly: 2}[typ]; laptop.status().ReceiveOnlyChanges != want {
				t.Errorf("status: %+v", laptop.status())
			}
		})
	}
}

// What was there before the deletion was heard of is an old copy of what was
// deleted (docs/DECISIONS.md D62), what was put there since is not, however
// long this device takes to look at its disk.
func TestNameTakenBeforeOrAfterItsDeletionIsHeardOf(t *testing.T) {
	for _, before := range []bool{true, false} {
		t.Run(fmt.Sprint("before: ", before), func(t *testing.T) {
			put := func(n *tnode) {
				n.mkdir("New folder")
				n.write("letter.odt", "the letter")
			}
			clock := &testClock{t: time.Unix(1700000000, 0)}
			pc, laptop := newNode(t, "pc", clock, Config{}), newNode(t, "laptop", clock, Config{})
			pc.write("kept.txt", "kept")
			put(pc)
			pc.scan()
			clock.tick()
			pc.remove("New folder", "letter.odt")
			pc.scan()
			if before {
				put(laptop)
			}
			clock.tick()
			send(t, pc, laptop) // no scan and no pull since
			if !before {
				put(laptop)
			}
			syncAll(t, laptop, pc)
			assertSame(t, laptop, pc)
			if stays := !before; laptop.exists("New folder") != stays || laptop.exists("letter.odt") != stays {
				t.Errorf("on the laptop: %v", liveTree(laptop))
			}
		})
	}
}

// Whatever the moment the user takes the name while its deletion is recorded,
// what he puts there is his.
func TestNameTakenWhileItsDeletionIsRecorded(t *testing.T) {
	put := func(n *tnode) {
		n.mkdir("New folder")
		n.write("letter.odt", "the letter")
	}
	for at, done := 1, false; !done; at++ {
		pc, laptop := lateDevice(t, Config{}, put, "New folder", "letter.odt")
		laptop.clock.tick()
		src, count := newSource(pc, laptop), 0
		laptop.through(&diskFS{FS: laptop.fs, before: func(string, string) {
			if count++; count == at {
				put(laptop)
			}
		}})
		laptop.pull(src)
		if done = count < at; done && at < 10 {
			t.Fatalf("%d looks at the disk", count)
		}
		if done {
			put(laptop)
		}
		laptop.through(laptop.fs)
		syncAll(t, laptop, pc)
		assertSame(t, laptop, pc)
		if !laptop.exists("New folder") || !laptop.exists("letter.odt") {
			t.Fatalf("taken before the look number %d at the disk: %v", at, liveTree(laptop))
		}
	}
}

// Nothing is recorded of a disk that is away, or that the system hides: what
// it holds is not known. It is looked at once it is back.
func TestDeletionsWaitForTheDisk(t *testing.T) {
	put := func(n *tnode) { n.write("a.txt", "a"); n.write("b.txt", "b") }
	pc, laptop := lateDevice(t, Config{}, put, "a.txt", "b.txt")
	laptop.write("own.txt", "own")
	src := newSource(pc)
	bare := bareMount(t, laptop.clock, true)
	none := func(why string) {
		t.Helper()
		if laptop.entry("a.txt") != nil || laptop.entry("b.txt") != nil {
			t.Fatalf("recorded without a look at the disk (%s)", why)
		}
	}
	laptop.through(laptop.fs)
	laptop.f.SetAccess(func() bool { return false })
	if _, err := laptop.f.Scan(context.Background()); !errors.Is(err, ErrNoAccess) {
		t.Fatalf("scan: %v", err)
	}
	if _, err := laptop.f.Pull(context.Background(), src); !errors.Is(err, ErrNoAccess) {
		t.Fatalf("pull: %v", err)
	}
	none("access withdrawn")
	for at := 1; ; at++ {
		count, looked, there := 0, false, false
		view := &diskFS{FS: laptop.fs}
		view.before = func(op, name string) {
			if count++; count == at {
				view.FS = bare
			}
			if view.FS != bare {
				there = there || looked && op == "open"
				looked = looked || name == "b.txt"
			}
		}
		laptop.through(view)
		_, err := laptop.f.Scan(context.Background())
		if there {
			break // seen, and the root after them
		}
		if !errors.Is(err, ErrRootMissing) {
			t.Fatalf("disk gone at operation %d: %v", at, err)
		}
		none(fmt.Sprintf("disk gone at operation %d", at))
	}
	laptop.restart(func(*Config) {}) // the wait outlives the daemon
	laptop.scan()
	for _, name := range []string{"a.txt", "b.txt"} {
		if fi := laptop.entry(name); !fi.GetDeleted() {
			t.Errorf("%s: %v", name, fi)
		}
	}
}

// Under the name of a deleted file, a disk that does not tell the cases apart
// shows the one it was renamed to. Renamed back there, that one stays.
func TestDeletionOfAnotherCaseOfAName(t *testing.T) {
	clock := &testClock{t: time.Unix(1700000000, 0)}
	pc, mac := newNode(t, "pc", clock, Config{}), newNode(t, "mac", clock, Config{})
	mac.fs.FoldCase()
	pc.write("kept.txt", "kept")
	pc.write("Photo.jpg", "photo")
	pc.scan()
	clock.tick()
	pc.fs.UserDo(func() error { return pc.fs.Rename("Photo.jpg", "photo.jpg") })
	pc.scan()
	syncAll(t, pc, mac)
	if fi := mac.entry("Photo.jpg"); !fi.GetDeleted() || mac.read("photo.jpg") != "photo" {
		t.Fatalf("on the Mac: %v, %v", fi, liveTree(mac))
	}
	clock.tick()
	mac.fs.UserDo(func() error { return mac.fs.Rename("photo.jpg", "Photo.jpg") })
	syncAll(t, mac, pc)
	assertSame(t, mac, pc)
	if pc.read("Photo.jpg") != "photo" {
		t.Fatalf("on the PC: %v", liveTree(pc))
	}
}

// Two deletions of the same file, each made without knowing of the other, are
// one for a device that never had it.
func TestDeletionsMadeApartOfWhatWasNeverHere(t *testing.T) {
	clock := &testClock{t: time.Unix(1700000000, 0)}
	a, b := newNode(t, "a", clock, Config{}), newNode(t, "b", clock, Config{})
	a.write("kept.txt", "kept")
	a.write("f.txt", "x")
	syncAll(t, a, b)
	for _, n := range []*tnode{a, b} {
		clock.tick()
		n.remove("f.txt")
		n.scan()
	}
	c := newNode(t, "c", clock, Config{})
	c.write("own.txt", "own")
	send(t, a, c)
	send(t, b, c)
	c.scan()
	fi := c.entry("f.txt")
	if !fi.GetDeleted() {
		t.Fatalf("on c: %v", fi)
	}
	for _, n := range []*tnode{a, b} {
		if index.Compare(fi.Version, n.entry("f.txt").Version) != index.Greater {
			t.Errorf("version %v, after %v", fi.Version, n.entry("f.txt").Version)
		}
	}
	c.write("f.txt", "x")
	syncAll(t, a, b, c)
	if a.read("f.txt") != "x" || b.read("f.txt") != "x" || c.read("f.txt") != "x" {
		t.Error("the file put back is gone")
	}
}

// The disk mounted inside the folder is away: its files are not deleted, and
// nothing is said of the names under it until it is back.
func TestDeletionUnderADiskThatIsAway(t *testing.T) {
	clock := &testClock{t: time.Unix(1700000000, 0)}
	pc, laptop := newNode(t, "pc", clock, Config{}), newNode(t, "laptop", clock, Config{})
	pc.write("disk/kept.txt", "kept")
	syncAll(t, pc, laptop)
	if err := laptop.db.SetMeta(mountMeta+"disk", []byte{1}); err != nil {
		t.Fatal(err)
	}
	pc.write("disk/f.txt", "x")
	pc.scan()
	pc.remove("disk/f.txt")
	pc.scan()
	send(t, pc, laptop)
	laptop.pull(newSource(pc))
	if fi := laptop.entry("disk/f.txt"); fi != nil {
		t.Fatalf("recorded: %v", fi)
	}
	if err := laptop.db.SetMeta(mountMeta+"disk", nil); err != nil {
		t.Fatal(err)
	}
	laptop.pull(newSource(pc))
	if fi := laptop.entry("disk/f.txt"); !fi.GetDeleted() {
		t.Fatalf("not recorded: %v", fi)
	}
}

// A name this device excludes is not its business.
func TestDeletionOfAnExcludedName(t *testing.T) {
	pc, laptop := lateDevice(t, Config{Ignores: []string{"*.bak"}}, func(n *tnode) { n.write("a.bak", "a") }, "a.bak")
	laptop.scan()
	laptop.pull(newSource(pc))
	if fi := laptop.entry("a.bak"); fi != nil {
		t.Fatalf("recorded: %v", fi)
	}
	laptop.restart(func(cfg *Config) { cfg.Ignores = nil })
	laptop.scan()
	if fi := laptop.entry("a.bak"); !fi.GetDeleted() {
		t.Fatalf("not recorded once it is not excluded any more: %v", fi)
	}
}

// The index of an earlier version knows of deletions it recorded nowhere:
// they are, the first time it is opened.
func TestDeletionsKnownByAnEarlierVersion(t *testing.T) {
	_, laptop := lateDevice(t, Config{}, func(n *tnode) { n.write("a.txt", "a") }, "a.txt")
	// As it leaves its index: nothing waits, and the settings are not noted.
	err := laptop.db.Update(func(tx *index.Tx) error {
		if err := tx.ForgetUnheld("a.txt"); err != nil {
			return err
		}
		return tx.SetMeta(settingsMeta, nil)
	})
	if err != nil {
		t.Fatal(err)
	}
	laptop.write("own.txt", "own")
	laptop.restart(func(*Config) {})
	laptop.scan()
	if fi := laptop.entry("a.txt"); !fi.GetDeleted() {
		t.Fatalf("not recorded: %v", fi)
	}
}

// A pull stopped before it recorded a file it had put in place leaves a file
// that nobody made here: deleted elsewhere meanwhile, it goes.
func TestFileReceivedUnrecordedThenDeletedElsewhere(t *testing.T) {
	clock := &testClock{t: time.Unix(1700000000, 0)}
	pc, laptop := newNode(t, "pc", clock, Config{}), newNode(t, "laptop", clock, Config{})
	pc.write("kept.txt", "kept")
	syncAll(t, pc, laptop)
	pc.write("f.txt", "x")
	date := clock.now()
	pc.scan()
	send(t, pc, laptop)
	if err := laptop.fs.WriteFile("f.txt", []byte("x"), date); err != nil { // the pull, cut short
		t.Fatal(err)
	}
	clock.tick()
	pc.remove("f.txt")
	pc.scan()
	send(t, pc, laptop)
	syncAll(t, laptop, pc)
	if laptop.exists("f.txt") || pc.exists("f.txt") {
		t.Fatalf("the deleted file came back: %v, %v", liveTree(laptop), liveTree(pc))
	}
}

// TestNameTakenWhileAThirdDeviceStillHasTheFile: a device that is off now had
// told of the file before it knew of its deletion. What the user puts there
// since is his all the same, and so once that device is back.
func TestNameTakenWhileAThirdDeviceStillHasTheFile(t *testing.T) {
	clock := &testClock{t: time.Unix(1700000000, 0)}
	a, b, c := newNode(t, "a", clock, Config{}), newNode(t, "b", clock, Config{}), newNode(t, "c", clock, Config{})
	a.write("kept.txt", "kept")
	a.write("contract.odt", "the contract")
	syncAll(t, a, c)
	a.remove("contract.odt")
	a.scan()
	b.scan()
	send(t, a, b)
	send(t, c, b)
	syncAll(t, a, b)
	if fi, _ := b.db.Remote(c.id, "contract.odt"); fi == nil || fi.Deleted {
		t.Fatalf("what b holds of c: %v", fi)
	}
	clock.t = clock.t.Add(48 * time.Hour)
	b.write("contract.odt", "the contract")
	syncAll(t, a, b)
	if !a.exists("contract.odt") || !b.exists("contract.odt") {
		t.Fatalf("gone while c is off: a has %v, b has %v", liveTree(a), liveTree(b))
	}
	syncAll(t, a, b, c)
	assertSame(t, a, b)
	assertSame(t, a, c)
	if !a.exists("contract.odt") {
		t.Error("gone once c is back")
	}
}

// TestNameTakenWhileTheDaemonIsStopped: the deletion was recorded, then the
// user puts the file there while nothing looks.
func TestNameTakenWhileTheDaemonIsStopped(t *testing.T) {
	a, b := lateDevice(t, Config{}, func(n *tnode) { n.write("contract.odt", "the contract") }, "contract.odt")
	syncAll(t, a, b)
	b.clock.t = b.clock.t.Add(48 * time.Hour)
	b.db.Close()
	b.write("contract.odt", "the contract")
	b.open()
	syncAll(t, a, b)
	assertSame(t, a, b)
	if !a.exists("contract.odt") {
		t.Error("what was made while the daemon was stopped is gone")
	}
}

// An empty folder that has never held anything may be waiting for its disk: the
// deletions are recorded once there is something in it.
func TestDeletionsWaitForTheFirstFile(t *testing.T) {
	pc, laptop := lateDevice(t, Config{Type: SendOnly}, func(n *tnode) { n.write("a.txt", "a") }, "a.txt")
	laptop.scan()
	laptop.pull(newSource(pc))
	if fi := laptop.entry("a.txt"); fi != nil || laptop.db.Sequence() != 0 {
		t.Fatalf("recorded in an empty folder: %v", fi)
	}
	laptop.write("own.txt", "own")
	laptop.scan()
	if fi := laptop.entry("a.txt"); !fi.GetDeleted() {
		t.Fatalf("not recorded: %v", fi)
	}
}
