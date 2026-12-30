package engine

import (
	"context"
	"errors"
	"io/fs"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"hlekkr/core/brand"
	"hlekkr/core/fsys"
)

// At its first start after an update from version 0.14.4, a folder has no
// token yet, and its marker is that of any directory it was ever set up in:
// what is there decides whether it is the folder. Taken for it by mistake,
// the directory a disk is mounted on has all that it lacks deleted on the
// other devices, and the disk is refused once it is back.

var photos = []string{"1.jpg", "2.jpg", "3.jpg", "4.jpg", "5.jpg"}

// copyTo writes files of n to another disk, with their dates, as a program
// that copies them does.
func (n *tnode) copyTo(disk *fsys.MemFS, names ...string) {
	n.t.Helper()
	n.clock.tick()
	for _, name := range names {
		st, err := n.fs.Lstat(name)
		if err == nil {
			err = disk.WriteFile(name, []byte(n.read(name)), st.ModTime())
		}
		if err != nil {
			n.t.Fatal(err)
		}
	}
}

// changeTimes returns the change times that files have on disk.
func changeTimes(disk fsys.FS) func(name string) int64 {
	return func(name string) int64 {
		st, err := disk.Lstat(name)
		if err != nil {
			return 0
		}
		return fsys.ChangeTime(st)
	}
}

// onADisk returns a folder on a disk, as version 0.14.4 leaves it, another
// device that has the same files, and what is under the disk: the folder was
// there with its first three photos when it was copied to the disk.
func onADisk(t *testing.T) (n, other *tnode, under *fsys.MemFS) {
	t.Helper()
	clock, unguarded := oddClock(), Config{MassDeleteRatio: 2}
	n, other = newNode(t, "n", clock, unguarded), newNode(t, "other", clock, unguarded)
	for _, name := range photos[:3] {
		n.write(name, "pixels of "+name)
	}
	under = n.fs
	disk := fsys.NewMemFS("disk", clock.now)
	n.copyTo(disk, append(photos[:3:3], brand.MountMarker)...)
	n.startOn(disk)
	for _, name := range photos[3:] {
		n.write(name, "pixels of "+name)
	}
	n.link("5.jpg", "last")
	syncAll(t, n, other)
	n.asBefore("f")
	under.WriteFile(brand.MountMarker, []byte("folder f\n"), clock.now())
	return n, other, under
}

// startOn starts the folder of n on another disk.
func (n *tnode) startOn(disk *fsys.MemFS) {
	n.t.Helper()
	n.fs = disk
	n.db.Close()
	n.open()
	if err := n.f.Init(); err != nil {
		n.t.Fatal(err)
	}
}

// TestFirstStartWithoutTheDisk: some of the files are under the disk, of the
// same content and the same date.
func TestFirstStartWithoutTheDisk(t *testing.T) {
	for name, tc := range map[string]struct {
		marker string
		before func(n *tnode, under *fsys.MemFS)
		view   func(under *fsys.MemFS) fsys.FS
		why    string
	}{
		"half of the files":       {why: "3 of the 6 files"},
		"a marker cut by a crash": {marker: "\n", why: "3 of the 6 files"},
		"under a former name":     {marker: "folder former\n", why: `another folder, "former"`},
		"another folder that has them all": {
			marker: "folder album\n",
			before: func(n *tnode, under *fsys.MemFS) {
				n.copyTo(under, photos[3:]...)
				under.Symlink("5.jpg", "last")
			},
			why: `another folder, "album"`,
		},
		"all but a link": {
			before: func(n *tnode, under *fsys.MemFS) { n.copyTo(under, photos[3:]...) },
			why:    "1 of the 6 files",
		},
		// The earlier version was started without the disk, which came while
		// it was looking at the files.
		"already looked at": {
			before: func(n *tnode, under *fsys.MemFS) { n.setCtimes(changeTimes(under), "1.jpg", "2.jpg") },
			why:    "3 of the 6 files",
		},
		"another kind of storage": {
			view: func(under *fsys.MemFS) fsys.FS { return &plainFS{FS: under, noChangeTime: true} },
			why:  "3 of the 6 files",
		},
	} {
		t.Run(name, func(t *testing.T) {
			n, other, under := onADisk(t)
			disk, seq := n.fs, n.db.Sequence()
			if tc.before != nil {
				tc.before(n, under)
			}
			n.fs = under
			if tc.marker != "" {
				n.setMarker(tc.marker)
			}
			marker := n.marker()
			n.open()
			if tc.view != nil {
				n.through(tc.view(under))
			}
			for range 2 {
				if err := n.f.Init(); !errors.Is(err, ErrRootMissing) || !strings.Contains(err.Error(), tc.why) {
					t.Fatalf("init: %v", err)
				}
				if _, err := n.f.Scan(context.Background()); !errors.Is(err, ErrRootMissing) {
					t.Fatalf("scan: %v", err)
				}
			}
			if n.marker() != marker || n.db.Sequence() != seq {
				t.Fatal("touched")
			}

			n.startOn(disk)
			if st := n.scan(); st != (ScanStats{}) {
				t.Fatalf("with the disk: %+v", st)
			}
			syncAll(t, n, other)
			assertSame(t, n, other)
			if got := liveTree(other); len(got) != len(photos)+1 {
				t.Fatalf("on the other device: %v", got)
			}
			n.fs = under
			n.open()
			if err := n.f.Init(); !errors.Is(err, ErrRootMissing) {
				t.Fatalf("without the disk once more: %v", err)
			}
		})
	}
}

// remountedFS is a disk that keeps no change times: it shows the dates of the
// files in their place, but for those written since it was mounted (exFAT).
type remountedFS struct{ fsys.FS }

type remountedInfo struct{ fs.FileInfo }

func (i remountedInfo) ChangeTime() int64 { return i.ModTime().UnixNano() }
func (i remountedInfo) Device() uint64    { return fsys.Device(i.FileInfo) }

func (r remountedFS) Lstat(name string) (fs.FileInfo, error) {
	st, err := r.FS.Lstat(name)
	if err != nil {
		return nil, err
	}
	return remountedInfo{st}, nil
}

// TestFirstStartOnTheSameDirectory: what the user does while the update is
// made is no reason to refuse the directory.
func TestFirstStartOnTheSameDirectory(t *testing.T) {
	// before has the earlier version see what do does.
	before := func(n *tnode, do func()) {
		if err := n.f.Init(); err != nil {
			n.t.Fatal(err)
		}
		do()
		n.scan()
		n.asBefore("f")
	}
	for name, meanwhile := range map[string]func(n *tnode){
		"nothing": func(n *tnode) {},
		"sorted": func(n *tnode) {
			n.remove("1.jpg", "2.jpg", "last")
			n.rename("3.jpg", "best.jpg")
			n.write("4.jpg", "edited")
		},
		"attributes changed": func(n *tnode) {
			n.chmod("1.jpg", 0o600)
			n.remove("2.jpg")
		},
		"attributes of all changed": func(n *tnode) {
			for _, name := range photos {
				n.chmod(name, 0o600)
			}
		},
		"copied to another disk": func(n *tnode) {
			disk := fsys.NewMemFS("another disk", n.clock.now)
			n.copyTo(disk, append(photos, brand.MountMarker)...)
			n.fs = disk
			n.link("5.jpg", "last")
		},
		"a disk that keeps no change times": func(n *tnode) {
			before(n, func() {
				for _, name := range photos {
					n.fs.Chtimes(name, time.Unix(1600000000, 0))
				}
			})
			// Looked at once since it was mounted, unlike the others.
			n.setCtimes(changeTimes(remountedFS{n.fs}), "1.jpg")
			n.remove("2.jpg")
			n.through(remountedFS{n.fs})
		},
		"nothing left in the index": func(n *tnode) {
			before(n, func() { n.remove(append(photos, "last")...) })
			n.write("new.jpg", "new")
		},
	} {
		t.Run(name, func(t *testing.T) {
			n, other, _ := onADisk(t)
			disk := n.fs
			meanwhile(n)
			if n.fs != disk {
				n.open()
			}
			if err := n.f.Init(); err != nil || !strings.HasPrefix(n.marker(), "folder f\ntoken ") {
				t.Fatalf("init: %v, marker %q", err, n.marker())
			}
			syncAll(t, n, other)
			assertSame(t, n, other)
			noConflictCopy(t, n, other)
		})
	}
}

// TestFirstStartOnAnotherDiskWithNothingLeft: an index with no file left says
// nothing of a directory, whose marker then decides. The files of the disk of
// another folder would be sent to the devices of this one.
func TestFirstStartOnAnotherDiskWithNothingLeft(t *testing.T) {
	n, _, under := onADisk(t)
	if err := n.f.Init(); err != nil {
		t.Fatal(err)
	}
	n.remove(append(photos, "last")...)
	n.scan()
	n.asBefore("f")
	n.fs = under
	n.setMarker("folder album\n")
	n.open()
	if err := n.f.Init(); !errors.Is(err, ErrRootMissing) || !strings.Contains(err.Error(), `another folder, "album"`) {
		t.Fatalf("init: %v", err)
	}
}

// TestFirstStartOnAPhone: where no change time is known, one of the files is
// enough. No disk is mounted over the folders of a phone, whose user deletes
// most of the photos once they are sent.
func TestFirstStartOnAPhone(t *testing.T) {
	n, _, _ := onADisk(t)
	n.setCtimes(func(string) int64 { return 0 }, photos...)
	n.remove(append(photos[1:], "last")...)
	n.through(&plainFS{FS: n.fs, noChangeTime: true})
	if err := n.f.Init(); err != nil {
		t.Fatal(err)
	}
}

// TestFirstStartThatNothingProves: the right directory is refused too when
// what was done to it leaves nothing to know it by. The message says so, and
// what to do then costs no file and no change.
func TestFirstStartThatNothingProves(t *testing.T) {
	for name, tc := range map[string]struct {
		meanwhile func(n *tnode)
		why       string
	}{
		"all files changed": {
			meanwhile: func(n *tnode) {
				for _, name := range photos {
					n.write(name, "edited "+name)
				}
			},
			why: "5 of the 6 files",
		},
		// A disk for Windows keeps local dates.
		"clocks changed": {
			meanwhile: func(n *tnode) {
				for _, name := range photos {
					st, err := n.fs.Lstat(name)
					if err != nil {
						n.t.Fatal(err)
					}
					n.fs.Chtimes(name, st.ModTime().Add(time.Hour))
				}
			},
			why: "5 of the 6 files",
		},
		"restored from an older copy": {
			meanwhile: func(n *tnode) {
				disk := fsys.NewMemFS("another disk", n.clock.now)
				n.copyTo(disk, append(photos[:4:4], brand.MountMarker)...)
				n.fs = disk
			},
			why: "2 of the 6 files",
		},
	} {
		t.Run(name, func(t *testing.T) {
			n, other, _ := onADisk(t)
			before := liveTree(other)
			disk := n.fs
			tc.meanwhile(n)
			if n.fs != disk {
				n.open()
			}
			now := liveTree(n)
			if err := n.f.Init(); !errors.Is(err, ErrRootMissing) || !strings.Contains(err.Error(), tc.why) ||
				!strings.Contains(err.Error(), "remove the folder from this device and add it again") {
				t.Fatalf("init: %v", err)
			}
			n.newIndex()
			if err := n.f.Init(); err != nil {
				t.Fatal(err)
			}
			syncAll(t, n, other)
			assertSame(t, n, other)
			held := slices.Collect(maps.Values(liveTree(n)))
			for _, tree := range []map[string]string{before, now} {
				for name, content := range tree {
					if !slices.Contains(held, content) {
						t.Errorf("%q of %s is gone: %q", content, name, held)
					}
				}
			}
		})
	}
}
