package engine

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"

	"hlekkr/core/brand"
	"hlekkr/core/fsys"
	"hlekkr/core/index"
)

// plainFS is a storage that shows the same permissions for everything,
// whatever a file is given, unless it has none to show, and dates by steps,
// from one year to another.
type plainFS struct {
	fsys.FS
	file, dir    fs.FileMode
	step         time.Duration
	from, to     int
	noChangeTime bool
	readOnly     bool
	refusals     int // changes of permissions it still refuses for no lasting reason
}

type plainInfo struct {
	fs.FileInfo
	disk *plainFS
}

func (i plainInfo) Mode() fs.FileMode {
	switch m := i.FileInfo.Mode(); {
	case i.disk.file == 0:
		return m
	case m.IsDir():
		return fs.ModeDir | i.disk.dir
	case m.IsRegular():
		return i.disk.file
	default:
		return m
	}
}

func (i plainInfo) ModTime() time.Time {
	t := i.FileInfo.ModTime()
	if i.disk.to != 0 {
		if first := newYear(i.disk.from); t.Before(first) {
			t = first
		}
		if last := newYear(i.disk.to); t.After(last) {
			t = last
		}
	}
	return t.Truncate(max(i.disk.step, 1))
}

func newYear(year int) time.Time { return time.Date(year, 1, 1, 0, 0, 0, 0, time.UTC) }

func (i plainInfo) ChangeTime() int64 {
	if i.disk.noChangeTime {
		return 0
	}
	return fsys.ChangeTime(i.FileInfo)
}

type plainFile struct {
	fsys.File
	disk *plainFS
}

func (f plainFile) Stat() (fs.FileInfo, error) {
	st, err := f.File.Stat()
	return plainInfo{st, f.disk}, err
}

func (p *plainFS) Lstat(name string) (fs.FileInfo, error) {
	st, err := p.FS.Lstat(name)
	if err != nil {
		return nil, err
	}
	return plainInfo{st, p}, nil
}

func (p *plainFS) ReadDir(name string) ([]fs.FileInfo, error) {
	list, err := p.FS.ReadDir(name)
	for i := range list {
		list[i] = plainInfo{list[i], p}
	}
	return list, err
}

func (p *plainFS) Open(name string) (fsys.File, error) {
	return p.OpenFile(name, os.O_RDONLY, 0)
}

func (p *plainFS) OpenFile(name string, flag int, perm fs.FileMode) (fsys.File, error) {
	if p.readOnly && flag&(os.O_WRONLY|os.O_RDWR) != 0 {
		return nil, &fs.PathError{Op: "open", Path: name, Err: syscall.EROFS}
	}
	f, err := p.FS.OpenFile(name, flag, perm)
	if err != nil {
		return nil, err
	}
	return plainFile{f, p}, nil
}

func (p *plainFS) Chmod(name string, mode fs.FileMode) error {
	if p.refusals > 0 {
		p.refusals--
		return &fs.PathError{Op: "chmod", Path: name, Err: syscall.EACCES}
	}
	if p.file == 0 {
		return p.FS.Chmod(name, mode)
	}
	_, err := p.FS.Lstat(name)
	return err
}

// storages are what a folder may be on, besides a disk made for Linux or a Mac.
var storages = map[string]plainFS{
	"shared storage of Android": {file: 0o660, dir: 0o770, noChangeTime: true},
	"FAT card under Android":    {file: 0o660, dir: 0o770, noChangeTime: true, step: 2 * time.Second, from: 1980, to: 2107},
	"FAT":                       {file: 0o755, dir: 0o755, step: 2 * time.Second, from: 1980, to: 2107},
	"exFAT":                     {file: 0o755, dir: 0o755, step: 10 * time.Millisecond, from: 1980, to: 2107},
	"NTFS":                      {file: 0o777, dir: 0o777, step: 100},
}

// on restarts the folder of n on disk, which is made of the files of n.
func (n *tnode) on(disk fsys.FS) {
	n.t.Helper()
	n.f = New(n.f.Config(), disk, n.db, n.id, n.clock.now, func(e Event) { n.events = append(n.events, e) })
	if err := n.f.Init(); err != nil {
		n.t.Fatal(err)
	}
}

func (n *tnode) chmod(name string, mode fs.FileMode) {
	n.t.Helper()
	n.clock.tick()
	if err := n.fs.Chmod(name, mode); err != nil {
		n.t.Fatal(err)
	}
}

// modes returns the permissions of what n holds.
func (n *tnode) modes() map[string]fs.FileMode {
	n.t.Helper()
	out := map[string]fs.FileMode{}
	for name := range liveTree(n) {
		st, err := n.fs.Lstat(name)
		if err != nil {
			n.t.Fatal(err)
		}
		out[name] = st.Mode().Perm()
	}
	return out
}

func assertModes(t *testing.T, when string, n *tnode, want map[string]fs.FileMode) {
	t.Helper()
	if got := n.modes(); !maps.Equal(got, want) {
		t.Fatalf("%s: %s has %v, want %v", when, n.fs.Root(), got, want)
	}
}

// oddClock starts at a date that no storage keeps as it is but the best.
func oddClock() *testClock { return &testClock{t: time.Unix(1700000001, 123456789)} }

// TestStorageWithoutPermissions: a device whose storage has permissions and
// dates of its own takes what it receives for what it is, and has nothing to
// say to the others about them.
func TestStorageWithoutPermissions(t *testing.T) {
	for name, storage := range storages {
		t.Run(name, func(t *testing.T) {
			clock := oddClock()
			cfg := Config{SyncPermissions: true}
			pc, other, phone := newNode(t, "pc", clock, cfg), newNode(t, "other", clock, cfg), newNode(t, "phone", clock, cfg)
			storage.FS = phone.fs
			phone.on(&storage)
			modes := map[string]fs.FileMode{"notes.txt": 0o644, "run.sh": 0o755, "ssh": 0o700, "ssh/id": 0o600}
			for _, file := range []string{"notes.txt", "run.sh", "ssh/id"} {
				pc.write(file, "from the pc")
			}
			for file, mode := range modes {
				pc.chmod(file, mode)
			}
			pc.scan()
			send(t, pc, phone)
			phone.pull(newSource(pc))
			if st := phone.scan(); st.Changed+st.Deleted != 0 {
				t.Fatalf("what the phone has received is a change for it: %+v", st)
			}
			syncAll(t, pc, phone, other)
			assertModes(t, "once received by the phone", pc, modes)

			// What is written there keeps the permissions that others know;
			// what is made there gets ordinary ones.
			clock.tick()
			clock.tick()
			phone.write("run.sh", "from the phone")
			phone.write("ssh/id", "from the phone too")
			phone.write("album/photo.jpg", "photo")
			clock.tick()
			clock.tick()
			syncAll(t, phone, pc, other)
			assertSame(t, pc, phone)
			maps.Copy(modes, map[string]fs.FileMode{"album": 0o755, "album/photo.jpg": 0o644})
			assertModes(t, "once changed on the phone", pc, modes)
			assertModes(t, "once changed on the phone", other, modes)

			for _, n := range []*tnode{pc, phone, other} {
				if st := n.scan(); st.Changed+st.Deleted != 0 {
					t.Fatalf("%s: %+v", n.fs.Root(), st)
				}
			}
		})
	}
}

// TestReceiveOnlyWithoutPermissions: nothing received there counts as changed
// on this device.
func TestReceiveOnlyWithoutPermissions(t *testing.T) {
	for name, storage := range storages {
		t.Run(name, func(t *testing.T) {
			clock := oddClock()
			pc := newNode(t, "pc", clock, Config{SyncPermissions: true})
			phone := newNode(t, "phone", clock, Config{SyncPermissions: true, Type: ReceiveOnly})
			storage.FS = phone.fs
			phone.on(&storage)
			pc.write("dir/file", "text")
			syncAll(t, pc, phone)
			if n := phone.localChanges(); n != 0 {
				t.Fatalf("%d local changes, nobody has touched anything", n)
			}
		})
	}
}

// TestDatesFarAway: a file whose date the index cannot tell, or that the disk
// of another device does not have, gets the nearest one there. It keeps its own
// where it was made, nobody takes it for changed, and what is done to it later
// arrives.
func TestDatesFarAway(t *testing.T) {
	storages := maps.Clone(storages)
	storages["btrfs"] = plainFS{}
	storages["ext4"] = plainFS{from: 1901, to: 2446}
	for name, storage := range storages {
		for _, typ := range []FolderType{SendReceive, ReceiveOnly} {
			t.Run(name+" "+typ.String(), func(t *testing.T) {
				clock := oddClock()
				pc, phone := newNode(t, "pc", clock, Config{}), newNode(t, "phone", clock, Config{Type: typ})
				if storage != (plainFS{}) {
					storage.FS = phone.fs
					phone.on(&storage)
				}
				years := []int{1500, 1601, 1700, 1900, 1970, 1990, 2050, 2200, 2300, 2500}
				write := func(content string) {
					for _, year := range years {
						if err := pc.fs.WriteFile(fmt.Sprint(year), []byte(content), newYear(year)); err != nil {
							t.Fatal(err)
						}
					}
				}
				settled := func(when string) {
					t.Helper()
					syncAll(t, pc, phone)
					for range 3 {
						if st := phone.scan(); st.Changed+st.Deleted != 0 {
							t.Fatalf("%s: changed there: %+v", when, st)
						}
						if st := pc.scan(); st.Changed+st.Deleted != 0 {
							t.Fatalf("%s: changed at home: %+v", when, st)
						}
						syncAll(t, pc, phone)
					}
					if n := phone.localChanges(); n != 0 {
						t.Fatalf("%s: %d local changes, nobody has touched anything", when, n)
					}
					var before time.Time
					for _, year := range years {
						name := fmt.Sprint(year)
						if pc.read(name) != phone.read(name) {
							t.Errorf("%s: %s there: %q", when, name, phone.read(name))
						}
						here, err := pc.fs.Lstat(name)
						if err != nil || !here.ModTime().Equal(newYear(year)) {
							t.Errorf("%s: %s is dated %v where it was made, %v", when, name, here.ModTime(), err)
						}
						there, err := phone.f.fs.Lstat(name)
						if err != nil {
							t.Fatal(err)
						}
						got := there.ModTime()
						if inIndex, onDisk := year > 1677 && year < 2262, storage.to == 0 || year >= storage.from && year <= storage.to; inIndex && onDisk && got.Year() != year || got.Before(before) {
							t.Errorf("%s: %s is dated %v there", when, name, got)
						}
						before = got
					}
				}
				write("first")
				settled("made")
				write("second")
				settled("saved again")
			})
		}
	}
}

// TestConflictOfDatesFarAway: of two files made under one name, the latest
// keeps it, however old or late they are.
func TestConflictOfDatesFarAway(t *testing.T) {
	for _, years := range [][2]int{{1601, 1990}, {2020, 2500}, {1500, 2300}} {
		clock := oddClock()
		a, b := newNode(t, "a", clock, Config{}), newNode(t, "b", clock, Config{})
		for i, n := range []*tnode{a, b} {
			if err := n.fs.WriteFile("notes", []byte(fmt.Sprint(years[i])), newYear(years[i])); err != nil {
				t.Fatal(err)
			}
		}
		syncAll(t, a, b)
		assertSame(t, a, b)
		if got := a.read("notes"); got != fmt.Sprint(years[1]) || len(liveTree(a)) != 2 {
			t.Errorf("%v: %q has the name, among %v", years, got, liveTree(a))
		}
	}
}

// TestReadOnlyStorage: a disk that cannot be tried, because it is mounted read
// only now, does not have its permissions and its dates taken for those that
// somebody gave to the files.
func TestReadOnlyStorage(t *testing.T) {
	clock := oddClock()
	cfg := Config{SyncPermissions: true}
	pc, usb := newNode(t, "pc", clock, cfg), newNode(t, "usb", clock, cfg)
	disk := &plainFS{FS: usb.fs, file: 0o777, dir: 0o777, step: 100}
	usb.on(disk)
	pc.write("ssh/id", "private")
	pc.chmod("ssh/id", 0o600)
	syncAll(t, pc, usb)
	disk.readOnly = true
	usb.on(disk)
	if st := usb.scan(); st.Changed+st.Deleted != 0 {
		t.Fatalf("read only: %+v", st)
	}

	// The same on a disk that has permissions: a change of them is only
	// put off.
	pc.chmod("ssh/id", 0o640)
	refused := func(op, name string) error {
		if strings.HasPrefix(name, brand.ReservedDir) && op != "lstat" {
			return &fs.PathError{Op: op, Path: name, Err: syscall.EROFS}
		}
		return nil
	}
	pc.failWhen(refused)
	if st := pc.scan(); st.Changed+st.Deleted != 0 {
		t.Fatalf("read only: %+v", st)
	}
	pc.on(pc.fs)
	if st := pc.scan(); st.Changed != 1 {
		t.Fatalf("once it can be written to: %+v", st)
	}
}

// TestPermissionsOfADeviceThatLeavesThemAlone: a file changed where
// permissions are not synchronized keeps those it has elsewhere, and what is
// given to it later still reaches everyone.
func TestPermissionsOfADeviceThatLeavesThemAlone(t *testing.T) {
	clock := oddClock()
	a, c := newNode(t, "a", clock, Config{SyncPermissions: true}), newNode(t, "c", clock, Config{SyncPermissions: true})
	p := newNode(t, "p", clock, Config{})
	modes := map[string]fs.FileMode{"run.sh": 0o755, "secret.key": 0o600}
	for name, mode := range modes {
		a.write(name, "1")
		a.chmod(name, mode)
	}
	syncAll(t, a, p, c)
	assertModes(t, "received", c, modes)
	p.write("run.sh", "changed")
	p.write("secret.key", "changed too")
	syncAll(t, a, p, c)
	assertSame(t, a, p)
	assertModes(t, "changed elsewhere", a, modes)
	assertModes(t, "changed elsewhere", c, modes)

	a.chmod("run.sh", 0o700)
	modes["run.sh"] = 0o700
	syncAll(t, a, p, c)
	assertModes(t, "changed on a", c, modes)
}

// TestPermissionsNobodyKnows: the entry of a file made where permissions are
// not synchronized says nothing of them. It gets ordinary ones, and those
// somebody gives it afterwards are for everyone.
func TestPermissionsNobodyKnows(t *testing.T) {
	clock := oddClock()
	a, c := newNode(t, "a", clock, Config{SyncPermissions: true}), newNode(t, "c", clock, Config{SyncPermissions: true})
	p := newNode(t, "p", clock, Config{})
	p.write("notes", "text")
	p.write("run.sh", "text")
	syncAll(t, a, p, c)
	modes := map[string]fs.FileMode{"notes": 0o644, "run.sh": 0o644}
	assertModes(t, "received", a, modes)

	// Something else happens to it: nothing to tell.
	a.chmod("notes", 0o644)
	if st := a.scan(); st.Changed != 0 {
		t.Fatalf("scan: %+v", st)
	}
	a.chmod("run.sh", 0o755)
	modes["run.sh"] = 0o755
	syncAll(t, a, p, c)
	assertModes(t, "made executable on a", a, modes)
	assertModes(t, "made executable on a", c, modes)
}

// TestPermissionsAreNotLostWithTheirEntry: a device of an earlier version
// says nothing of the permissions of a file it has changed. The file has some
// here: they stay.
func TestPermissionsAreNotLostWithTheirEntry(t *testing.T) {
	clock := oddClock()
	a, p := newNode(t, "a", clock, Config{SyncPermissions: true}), newNode(t, "p", clock, Config{})
	a.write("secret.key", "1")
	a.chmod("secret.key", 0o600)
	syncAll(t, a, p)
	p.write("secret.key", "changed")
	p.scan()
	fi, err := p.db.Local("secret.key")
	if err != nil {
		t.Fatal(err)
	}
	fi.Permissions = 0
	if err := p.db.Update(func(tx *index.Tx) error { return tx.PutLocal(fi) }); err != nil {
		t.Fatal(err)
	}
	send(t, p, a)
	a.pull(newSource(p))
	assertModes(t, "changed elsewhere", a, map[string]fs.FileMode{"secret.key": 0o600})
	if a.read("secret.key") != "changed" {
		t.Fatal("not received")
	}
}

// TestPermissionsAtTheFirstPairing: two devices that already had the same
// files agree on the permissions of the one that has some.
func TestPermissionsAtTheFirstPairing(t *testing.T) {
	for _, names := range [][2]string{{"a", "b"}, {"b", "a"}} {
		clock := oddClock()
		cfg := Config{SyncPermissions: true}
		pc, phone, other := newNode(t, names[0], clock, cfg), newNode(t, names[1], clock, cfg), newNode(t, "other", clock, cfg)
		storage := storages["shared storage of Android"]
		storage.FS = phone.fs
		phone.on(&storage)
		for _, n := range []*tnode{pc, phone} {
			if err := n.fs.WriteFile("run.sh", []byte("text"), clock.now()); err != nil {
				t.Fatal(err)
			}
		}
		pc.chmod("run.sh", 0o755)
		syncAll(t, pc, phone)
		syncAll(t, phone, other)
		assertModes(t, "received from the phone", other, map[string]fs.FileMode{"run.sh": 0o755})
	}
}

// TestPermissionsRecordedByAnEarlierVersion: 0.14.4 took the permissions of
// the storage for a change of each file received in a receive-only folder. Once
// the folder sends, a file really changed there goes out without them.
func TestPermissionsRecordedByAnEarlierVersion(t *testing.T) {
	clock := oddClock()
	pc := newNode(t, "pc", clock, Config{SyncPermissions: true})
	phone := newNode(t, "phone", clock, Config{SyncPermissions: true, Type: ReceiveOnly})
	storage := storages["shared storage of Android"]
	storage.FS = phone.fs
	phone.on(&storage)
	pc.write("secret.key", "1")
	pc.chmod("secret.key", 0o600)
	syncAll(t, pc, phone)
	phone.write("secret.key", "changed on the phone")
	phone.scan()
	fi, err := phone.db.Local("secret.key")
	if err != nil {
		t.Fatal(err)
	}
	fi.Permissions = 0o660
	if err := phone.db.Update(func(tx *index.Tx) error { return tx.PutLocal(fi) }); err != nil {
		t.Fatal(err)
	}
	phone.cfg.Type = SendReceive
	phone.db.Close()
	phone.open()
	phone.on(&storage)
	syncAll(t, pc, phone)
	assertSame(t, pc, phone)
	assertModes(t, "changed on the phone", pc, map[string]fs.FileMode{"secret.key": 0o600})
}

// TestSavedAgainSoonAfter: dates that go by steps hide no change, even
// without a change time to tell.
func TestSavedAgainSoonAfter(t *testing.T) {
	const step = 2 * time.Second
	for name, at := range map[string][2]time.Duration{ // the first scan, then the second save
		"in the same step": {0, step / 2},
		"in the next step": {step, step},
	} {
		t.Run(name, func(t *testing.T) {
			start := time.Unix(1700000000, 0)
			clock := &testClock{t: start}
			n := newNode(t, "n", clock, Config{})
			n.on(&plainFS{FS: n.fs, file: 0o660, dir: 0o770, noChangeTime: true, step: step})
			save := func(content string) {
				if err := n.fs.WriteFile("db", []byte(content), clock.now()); err != nil {
					t.Fatal(err)
				}
			}
			save("first")
			clock.t = start.Add(at[0])
			st := n.scan()
			clock.t = start.Add(at[1])
			save("other")
			for range 5 {
				clock.t = clock.t.Add(max(st.RetryAfter, time.Second))
				st = n.scan()
			}
			fi, err := n.db.Local("db")
			if err != nil || fi == nil {
				t.Fatalf("not recorded: %v", err)
			}
			if !n.f.fileMatchesBlocks(context.Background(), "db", fi.Size, fi.Blocks) {
				t.Fatal("the last content is not the one recorded")
			}
			if st.Busy != 0 || len(n.fileErrors()) != 0 {
				t.Fatalf("scan: %+v %v", st, n.fileErrors())
			}
		})
	}
}

// TestStorageTrial: what a disk keeps is found by trying, again after a
// failure, and once for as long as it is there.
func TestStorageTrial(t *testing.T) {
	storages := maps.Clone(storages)
	storages["btrfs"] = plainFS{}
	storages["ext4"] = plainFS{from: 1901, to: 2446}
	storages["HFS+"] = plainFS{step: time.Second, from: 1904, to: 2040}
	for name, storage := range storages {
		n := newNode(t, "n", oddClock(), Config{SyncPermissions: true})
		var disk fsys.FS = n.fs
		if storage != (plainFS{}) {
			storage.FS, storage.readOnly = n.fs, true
			disk = &storage
		}
		n.on(disk)
		if storage.readOnly && n.f.storage.Load() != nil {
			t.Fatalf("%s: known before it was tried", name)
		}
		storage.readOnly = false
		if err := n.f.Init(); err != nil {
			t.Fatal(err)
		}
		if n.f.modTimeWindow() != storage.step || n.f.syncPerm() != (storage.file == 0) {
			t.Errorf("%s: permissions %v, dates by %v", name, n.f.syncPerm(), n.f.modTimeWindow())
		}
		if left, err := n.fs.ReadDir(brand.ReservedDir); err != nil || len(left) != 1 {
			t.Errorf("%s: more than the marker is left: %v %v", name, left, err)
		}
	}
	n := newNode(t, "n", oddClock(), Config{SyncPermissions: true})
	n.on(&plainFS{FS: n.fs, refusals: 1})
	if !n.f.readsPerm() {
		t.Error("one refusal, and the disk passes for one without permissions")
	}
	known := n.f.storage.Load()
	if n.f.Init(); n.f.storage.Load() != known {
		t.Error("tried again")
	}
	gone := errors.New("gone")
	n.failWhen(func(op, name string) error { return gone })
	if n.f.Init(); n.f.storage.Load() != nil {
		t.Error("another disk may come in its place")
	}
}
