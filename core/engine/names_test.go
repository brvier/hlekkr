package engine

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/text/unicode/norm"

	"hlekkr/core/fsys"
	"hlekkr/core/protocol/pb"
)

// makeAll creates the files and links of a real folder: a target is what
// starts with "-> ".
func makeAll(t *testing.T, dir string, entries map[string]string) {
	t.Helper()
	for name, content := range entries {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		var err error
		if target, link := strings.CutPrefix(content, "-> "); link {
			err = os.Symlink(target, p)
		} else {
			err = os.WriteFile(p, []byte(content), 0o644)
		}
		if err != nil {
			t.Skip(err) // a filesystem that refuses such names has none to check
		}
	}
}

// TestScanRefusesWhatOthersReject: a name or the target of a link that the
// other devices would reject, or that the index cannot hold at all, is an
// error shown on that entry. It is never indexed, with what is under it, and
// keeps nothing else from being synchronized.
func TestScanRefusesWhatOthersReject(t *testing.T) {
	n, dir := onDisk(t, "n", Config{})
	bad := map[string]string{
		"caf\xe9.txt":       "a name in Latin-1",
		"link":              "-> caf\xe9.txt",
		`docs\sub/file.txt`: "an archive made on Windows",
		`docs\file.txt`:     "the same, a file",
		"dir/e\u0301.txt":   "a decomposed name",
	}
	makeAll(t, dir, bad)
	makeAll(t, dir, map[string]string{"dir/ok.txt": "fine", "ok": "-> dir/ok.txt", "z.txt": "last"})

	n.scan()
	files, err := n.db.LocalSince(0, 1<<30)
	if err != nil {
		t.Fatal(err)
	}
	var indexed []string
	for _, fi := range files {
		indexed = append(indexed, fi.Name)
		if err := ValidateRemote(fi); err != nil {
			t.Errorf("indexed, and rejected by the others: %v", err)
		}
	}
	slices.Sort(indexed)
	if want := []string{"dir", "dir/ok.txt", "ok", "z.txt"}; !slices.Equal(indexed, want) {
		t.Fatalf("indexed %q, want %q", indexed, want)
	}
	shown := map[string]string{}
	for _, e := range n.fileErrors() {
		shown[e.Name] = e.Message
	}
	for name, word := range map[string]string{
		"caf\xe9.txt": "Unicode", "link": "target", `docs\sub`: "backslash", `docs\file.txt`: "backslash", "dir/e\u0301.txt": "Unicode",
	} {
		if !strings.Contains(shown[name], word) {
			t.Errorf("%q: error %q does not say %q", name, shown[name], word)
		}
	}
	if len(shown) != len(bad) {
		t.Errorf("errors: %q", shown)
	}

	// Once corrected, each one is synchronized and its error is gone.
	os.Rename(filepath.Join(dir, "caf\xe9.txt"), filepath.Join(dir, "café.txt"))
	os.Remove(filepath.Join(dir, "link"))
	os.Symlink("café.txt", filepath.Join(dir, "link"))
	os.Rename(filepath.Join(dir, `docs\sub`), filepath.Join(dir, "docs"))
	os.Rename(filepath.Join(dir, `docs\file.txt`), filepath.Join(dir, "docs", "other.txt"))
	// Through a third name: a disk that ignores the Unicode form takes the two
	// for one, and has nothing to rename.
	os.Rename(filepath.Join(dir, "dir/e\u0301.txt"), filepath.Join(dir, "dir/third.txt"))
	os.Rename(filepath.Join(dir, "dir/third.txt"), filepath.Join(dir, "dir/\u00e9.txt"))
	n.scan()
	if errs := n.fileErrors(); len(errs) != 0 {
		t.Fatalf("errors after the correction: %+v", errs)
	}
	if fi, err := n.db.Local("link"); err != nil || fi == nil || fi.SymlinkTarget != "café.txt" {
		t.Fatalf("link: %v %v", fi, err)
	}
	for _, name := range []string{"café.txt", "docs/file.txt", "docs/other.txt", "dir/\u00e9.txt"} {
		if fi, err := n.db.Local(name); err != nil || fi == nil {
			t.Fatalf("%s: %v %v", name, fi, err)
		}
	}
}

// TestLinkToRefusedTargetIsNotADeletion: a file replaced by a link that
// cannot be synchronized stays what it was for the other devices.
func TestLinkToRefusedTargetIsNotADeletion(t *testing.T) {
	n, dir := onDisk(t, "n", Config{})
	makeAll(t, dir, map[string]string{"notes": "text"})
	n.scan()
	os.Remove(filepath.Join(dir, "notes"))
	makeAll(t, dir, map[string]string{"notes": "-> caf\xe9.txt"})
	if st := n.scan(); st.Changed+st.Deleted != 0 {
		t.Fatalf("scan: %+v", st)
	}
	if fi, err := n.db.Local("notes"); err != nil || fi == nil || fi.Deleted || fi.Type != pb.FileType_FILE {
		t.Fatalf("entry: %v %v", fi, err)
	}
}

// partlyFS cannot describe some entries of a directory.
type partlyFS struct {
	fsys.FS
	failed map[string][]string // by directory, as the disk names them
}

func (p *partlyFS) ReadDir(name string) ([]fs.FileInfo, error) {
	list, err := p.FS.ReadDir(name)
	bad := p.failed[name]
	if err != nil || len(bad) == 0 {
		return list, err
	}
	list = slices.DeleteFunc(list, func(e fs.FileInfo) bool {
		return slices.ContainsFunc(bad, func(b string) bool { return norm.NFC.String(b) == e.Name() })
	})
	return list, &fsys.EntryError{Names: bad, Err: errors.New("input/output error")}
}

// TestScanOfPartlyReadableDirectory: the entries of a directory that cannot
// be described are in error, taken neither for deleted nor for a reason to
// leave the others out.
func TestScanOfPartlyReadableDirectory(t *testing.T) {
	clock := &testClock{t: time.Unix(1700000000, 0)}
	n := newNode(t, "n", clock, Config{Ignores: []string{"*.tmp"}})
	n.write("bad/inside.txt", "x")
	n.write("dir/bad.txt", "x")
	n.write("dir/caf\u00e9.txt", "x")
	n.write("dir/good.txt", "x")
	n.write("dir/left.tmp", "x")
	n.scan()
	partly := &partlyFS{FS: n.fs, failed: map[string][]string{
		".":   {"bad"},
		"dir": {"bad.txt", "cafe\u0301.txt", "left.tmp"}, // one as a Mac may keep it
	}}
	n.f = New(n.f.Config(), partly, n.db, n.id, clock.now, nil)
	n.write("dir/good.txt", "changed")
	n.write("new.txt", "new")

	if st := n.scan(); st.Changed != 2 || st.Deleted != 0 {
		t.Fatalf("scan: %+v", st)
	}
	var names []string
	for _, e := range n.fileErrors() {
		names = append(names, e.Name)
	}
	if want := []string{"bad", "dir/bad.txt", "dir/caf\u00e9.txt"}; !slices.Equal(names, want) {
		t.Fatalf("errors on %q, want %q", names, want)
	}
	partly.failed = nil
	if st := n.scan(); st.Changed+st.Deleted != 0 {
		t.Fatalf("scan once everything is readable: %+v", st)
	}
	if errs := n.fileErrors(); len(errs) != 0 {
		t.Fatalf("errors: %+v", errs)
	}
}

// TestDamagedTemporaryFile: a temporary file that the disk cannot describe any
// more stops neither the scans nor the receptions of its folder, nor the
// cleaning of the trash. Only the note of a file that was being replaced does:
// that file may have no other name. It is then named.
func TestDamagedTemporaryFile(t *testing.T) {
	for _, damaged := range []string{"795c08678c3eacc2.tmp", "795c08678c3eacc2" + noteExt} {
		t.Run(damaged, func(t *testing.T) {
			clock := &testClock{t: time.Unix(1700000000, 0)}
			a, b := newNode(t, "a", clock, Config{}), newNode(t, "b", clock, Config{TrashRetention: time.Hour})
			a.write("one.txt", "1")
			syncAll(t, a, b)
			b.fs.WriteFile(tmpDir+"/"+damaged, []byte("left"), clock.now())
			b.use(func(disk fsys.FS) fsys.FS { return &partlyFS{FS: disk, failed: map[string][]string{tmpDir: {damaged}}} })
			a.write("one.txt", "2")
			a.scan()
			send(t, a, b)
			b.write("two.txt", "2")
			_, scanned := b.f.Scan(context.Background())
			_, pulled := b.f.Pull(context.Background(), newSource(a))
			cleaned := b.f.CleanReserved()
			if strings.HasSuffix(damaged, noteExt) {
				for _, err := range []error{scanned, pulled, cleaned} {
					if err == nil || !strings.Contains(err.Error(), damaged) {
						t.Errorf("error: %v", err)
					}
				}
				return
			}
			if scanned != nil || pulled != nil || cleaned != nil || b.read("one.txt") != "2" {
				t.Errorf("scan: %v, pull: %v, cleaning: %v, %v", scanned, pulled, cleaned, liveTree(b))
			}
			if fi, err := b.db.Local("two.txt"); err != nil || fi == nil {
				t.Errorf("the file written since is not in the index: %v, %v", fi, err)
			}
		})
	}
}
