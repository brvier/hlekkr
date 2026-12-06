package engine

import (
	"bytes"
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"hlekkr/core/brand"
	"hlekkr/core/fsys"
	"hlekkr/core/identity"
	"hlekkr/core/index"
)

type testClock struct{ t time.Time }

func (c *testClock) now() time.Time { return c.t }
func (c *testClock) tick()          { c.t = c.t.Add(1500 * time.Millisecond) }

type tnode struct {
	t      *testing.T
	id     identity.DeviceID
	fs     *fsys.MemFS
	db     *index.DB
	f      *Folder
	events []Event
	clock  *testClock
	cfg    Config
	dbPath string
}

func newNode(t *testing.T, name string, clock *testClock, cfg Config) *tnode {
	t.Helper()
	n := &tnode{t: t, clock: clock, cfg: cfg}
	n.id = identity.ComputeID([]byte(name), nil)
	n.fs = fsys.NewMemFS(name, clock.now)
	n.dbPath = filepath.Join(t.TempDir(), name+".db")
	n.open()
	if err := n.f.Init(); err != nil {
		t.Fatal(err)
	}
	return n
}

func (n *tnode) open() {
	db, err := index.Open(n.dbPath, index.Options{Synchronous: "OFF"})
	if err != nil {
		n.t.Fatal(err)
	}
	n.db = db
	cfg := n.cfg
	cfg.ID = "f"
	cfg.MaxBlockParallelism = 1
	n.f = New(cfg, n.fs, db, n.id, n.clock.now, func(e Event) { n.events = append(n.events, e) })
	n.t.Cleanup(func() { db.Close() })
}

func (n *tnode) write(name, content string) {
	n.t.Helper()
	n.clock.tick()
	if err := n.fs.WriteFile(name, []byte(content), n.clock.now()); err != nil {
		n.t.Fatal(err)
	}
}

func (n *tnode) read(name string) string {
	n.t.Helper()
	b, err := n.fs.ReadFile(name)
	if err != nil {
		n.t.Fatalf("%s: read %s: %v", n.fs.Root(), name, err)
	}
	return string(b)
}

func (n *tnode) exists(name string) bool {
	_, err := n.fs.Lstat(name)
	return err == nil
}

func (n *tnode) scan() ScanStats {
	n.t.Helper()
	st, err := n.f.Scan(context.Background())
	if err != nil {
		n.t.Fatal(err)
	}
	return st
}

// send transmits a's local index changes that b has not received yet.
func send(t *testing.T, a, b *tnode) {
	t.Helper()
	idx, seq, err := b.db.RemoteState(a.id)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(idx, a.db.IndexID()) {
		seq = 0
	}
	files, err := a.db.LocalSince(seq, 1<<30)
	if err != nil {
		t.Fatal(err)
	}
	if len(files) == 0 && idx != nil {
		return
	}
	if err := b.f.ApplyRemote(a.id, a.db.IndexID(), files); err != nil {
		t.Fatal(err)
	}
}

type source struct {
	nodes map[identity.DeviceID]*tnode
	calls int
}

func (s *source) Fetch(devs []identity.DeviceID, folder, name string, off int64, size uint32, hash []byte) ([]byte, error) {
	for _, d := range devs {
		if n, ok := s.nodes[d]; ok {
			s.calls++
			if data, err := n.f.ReadBlock(name, off, size, hash); err == nil {
				return data, nil
			}
		}
	}
	return nil, ErrNoSource
}

func newSource(nodes ...*tnode) *source {
	s := &source{nodes: map[identity.DeviceID]*tnode{}}
	for _, n := range nodes {
		s.nodes[n.id] = n
	}
	return s
}

func (n *tnode) pull(src BlockSource) PullStats {
	n.t.Helper()
	st, err := n.f.Pull(context.Background(), src)
	if err != nil {
		n.t.Fatal(err)
	}
	return st
}

// syncAll runs rounds of scan/exchange/pull until nothing changes.
func syncAll(t *testing.T, nodes ...*tnode) {
	t.Helper()
	src := newSource(nodes...)
	for round := 0; round < 10; round++ {
		for _, n := range nodes {
			n.scan()
		}
		for _, a := range nodes {
			for _, b := range nodes {
				if a != b {
					send(t, a, b)
				}
			}
		}
		busy := false
		for _, n := range nodes {
			st := n.pull(src)
			if st.Applied > 0 || st.Deferred > 0 {
				busy = true
			}
		}
		if !busy {
			return
		}
	}
	t.Fatal("no convergence after 10 rounds")
}

func liveTree(n *tnode) map[string]string {
	out := map[string]string{}
	for name, e := range n.fs.Snapshot(brand.ReservedDir) {
		switch {
		case e.Dir:
			out[name] = "<dir>"
		case e.Symlink:
			out[name] = "-> " + e.Target
		default:
			out[name] = string(e.Data)
		}
	}
	return out
}

func assertSame(t *testing.T, a, b *tnode) {
	t.Helper()
	ta, tb := liveTree(a), liveTree(b)
	if fmt.Sprint(ta) != fmt.Sprint(tb) {
		t.Fatalf("trees differ:\n%s: %v\n%s: %v", a.fs.Root(), ta, b.fs.Root(), tb)
	}
}

func trashContents(n *tnode) []string {
	var out []string
	for name, e := range n.fs.Snapshot("") {
		if strings.HasPrefix(name, trashDir+"/") && !e.Dir {
			out = append(out, string(e.Data))
		}
	}
	return out
}

func TestBasicSyncBothWays(t *testing.T) {
	clock := &testClock{t: time.Unix(1700000000, 0)}
	a := newNode(t, "a", clock, Config{})
	b := newNode(t, "b", clock, Config{})
	a.write("docs/one.txt", "one")
	a.write("two.txt", "two")
	b.write("three.txt", "three")
	syncAll(t, a, b)
	assertSame(t, a, b)
	if b.read("docs/one.txt") != "one" {
		t.Fatal("content mismatch")
	}

	// Modification and deletion propagate; the old versions go to the trash.
	a.write("two.txt", "two v2")
	b.fs.UserDo(func() error { return b.fs.Remove("three.txt") })
	syncAll(t, a, b)
	assertSame(t, a, b)
	if a.exists("three.txt") || b.read("two.txt") != "two v2" {
		t.Fatal("changes not propagated")
	}
	if got := trashContents(b); len(got) != 1 || got[0] != "two" {
		t.Fatalf("b trash = %v, want the overwritten version", got)
	}
	if got := trashContents(a); len(got) != 1 || got[0] != "three" {
		t.Fatalf("a trash = %v, want the deleted file", got)
	}
}

func TestConcurrentModificationKeepsBoth(t *testing.T) {
	clock := &testClock{t: time.Unix(1700000000, 0)}
	a := newNode(t, "a", clock, Config{})
	b := newNode(t, "b", clock, Config{})
	a.write("f.txt", "base")
	syncAll(t, a, b)
	a.write("f.txt", "from a")
	b.write("f.txt", "from b") // later mtime: b wins
	a.scan()
	b.scan()
	syncAll(t, a, b)
	assertSame(t, a, b)
	tree := liveTree(a)
	if tree["f.txt"] != "from b" {
		t.Fatalf("winner = %q, want b's version", tree["f.txt"])
	}
	found := false
	for name, content := range tree {
		if IsConflictName(name) && content == "from a" {
			found = true
		}
	}
	if !found {
		t.Fatalf("losing version not kept as conflict copy: %v", tree)
	}
	conflicts := 0
	for _, e := range a.events {
		if e.Type == EventConflict {
			conflicts++
		}
	}
	if conflicts == 0 {
		t.Fatal("no conflict event")
	}
}

func TestConcurrentIdenticalNoConflict(t *testing.T) {
	clock := &testClock{t: time.Unix(1700000000, 0)}
	a := newNode(t, "a", clock, Config{})
	b := newNode(t, "b", clock, Config{})
	a.write("same.txt", "x")
	b.write("same.txt", "x")
	syncAll(t, a, b)
	assertSame(t, a, b)
	for name := range liveTree(a) {
		if IsConflictName(name) {
			t.Fatalf("conflict copy for identical content: %s", name)
		}
	}
}

func TestDeleteVersusModifyModificationWins(t *testing.T) {
	clock := &testClock{t: time.Unix(1700000000, 0)}
	a := newNode(t, "a", clock, Config{})
	b := newNode(t, "b", clock, Config{})
	a.write("f.txt", "base")
	syncAll(t, a, b)
	a.fs.UserDo(func() error { return a.fs.Remove("f.txt") })
	b.write("f.txt", "edited")
	a.scan()
	b.scan()
	syncAll(t, a, b)
	assertSame(t, a, b)
	if a.read("f.txt") != "edited" {
		t.Fatal("modification must win over deletion")
	}
}

func TestRenameReusesBlocks(t *testing.T) {
	clock := &testClock{t: time.Unix(1700000000, 0)}
	a := newNode(t, "a", clock, Config{})
	b := newNode(t, "b", clock, Config{})
	big := strings.Repeat("0123456789abcdef", index.BlockSize/16*3+100)
	a.write("old/name.bin", big)
	syncAll(t, a, b)
	a.fs.UserDo(func() error {
		a.fs.MkdirAll("new", 0o755)
		return a.fs.Rename("old/name.bin", "new/name.bin")
	})
	a.scan()
	send(t, a, b)
	src := newSource(a)
	b.pull(src)
	if src.calls != 0 {
		t.Fatalf("rename fetched %d blocks from the network, want 0", src.calls)
	}
	syncAll(t, a, b)
	assertSame(t, a, b)
}

func TestMassDeletionNeedsConfirmation(t *testing.T) {
	clock := &testClock{t: time.Unix(1700000000, 0)}
	a := newNode(t, "a", clock, Config{})
	b := newNode(t, "b", clock, Config{})
	for i := range 20 {
		a.write(fmt.Sprintf("f%02d", i), "x")
	}
	syncAll(t, a, b)
	a.fs.UserDo(func() error {
		for i := range 15 {
			a.fs.Remove(fmt.Sprintf("f%02d", i))
		}
		return nil
	})
	a.scan()
	send(t, a, b)
	st := b.pull(newSource(a))
	if !b.exists("f00") || st.Deferred != 15 {
		t.Fatalf("mass deletion applied without confirmation: %+v", st)
	}
	status, _ := b.f.Status()
	if status.PendingDeletions != 15 {
		t.Fatalf("pending deletions = %d", status.PendingDeletions)
	}
	b.f.ConfirmDeletions()
	b.pull(newSource(a))
	if b.exists("f00") || !b.exists("f19") {
		t.Fatal("confirmed deletion not applied")
	}
}

func TestMissingRootPropagatesNothing(t *testing.T) {
	clock := &testClock{t: time.Unix(1700000000, 0)}
	a := newNode(t, "a", clock, Config{})
	b := newNode(t, "b", clock, Config{})
	a.write("keep.txt", "x")
	syncAll(t, a, b)
	// Unmounted disk: everything vanished, including the marker.
	a.fs.UserDo(func() error {
		a.fs.Remove("keep.txt")
		return a.fs.RemoveAll(brand.ReservedDir)
	})
	if _, err := a.f.Scan(context.Background()); err != ErrRootMissing {
		t.Fatalf("scan error = %v, want ErrRootMissing", err)
	}
	if fi, _ := a.db.Local("keep.txt"); fi == nil || fi.Deleted {
		t.Fatal("deletion recorded on a folder without its marker")
	}
	st, _ := a.f.Status()
	if st.State != StateError {
		t.Fatalf("state = %s, want error", st.State)
	}
}

func TestChangedSinceScanIsNeverOverwritten(t *testing.T) {
	clock := &testClock{t: time.Unix(1700000000, 0)}
	a := newNode(t, "a", clock, Config{})
	b := newNode(t, "b", clock, Config{})
	a.write("f.txt", "v1")
	syncAll(t, a, b)
	a.write("f.txt", "v2 from a")
	a.scan()
	send(t, a, b)
	b.write("f.txt", "unscanned edit on b") // not scanned yet
	st := b.pull(newSource(a))
	if b.read("f.txt") != "unscanned edit on b" || st.Deferred == 0 {
		t.Fatal("a file modified since the last scan was overwritten")
	}
	if !b.f.RescanNeeded() {
		t.Fatal("pull did not ask for a rescan")
	}
	syncAll(t, a, b)
	assertSame(t, a, b)
	vals := map[string]bool{}
	for _, v := range liveTree(a) {
		vals[v] = true
	}
	if !vals["v2 from a"] || !vals["unscanned edit on b"] {
		t.Fatalf("a version was lost: %v", liveTree(a))
	}
}

func TestCrashDuringDownloadResumes(t *testing.T) {
	clock := &testClock{t: time.Unix(1700000000, 0)}
	a := newNode(t, "a", clock, Config{})
	b := newNode(t, "b", clock, Config{})
	big := bytes.Repeat([]byte("z"), index.BlockSize*4+7)
	for i := range big {
		big[i] = byte(i * 7)
	}
	a.fs.WriteFile("big.bin", big, clock.now())
	a.scan()
	send(t, a, b)
	src := newSource(a)
	b.fs.CrashAfter(4) // mkdir tmp, create, write, write -> crash
	func() {
		defer func() {
			if r := recover(); r != fsys.ErrCrash {
				t.Fatalf("expected an injected crash, got %v", r)
			}
		}()
		b.f.Pull(context.Background(), src)
	}()
	b.fs.Crash()
	b.db.Close()
	b.open()
	callsBefore := src.calls
	b.pull(src)
	if got, _ := b.fs.ReadFile("big.bin"); !bytes.Equal(got, big) {
		t.Fatal("file corrupted after crash and resume")
	}
	_ = callsBefore
	syncAll(t, a, b)
	assertSame(t, a, b)
}

func TestSendOnlyAndReceiveOnly(t *testing.T) {
	clock := &testClock{t: time.Unix(1700000000, 0)}
	snd := newNode(t, "snd", clock, Config{Type: SendOnly})
	rcv := newNode(t, "rcv", clock, Config{Type: ReceiveOnly})
	snd.write("photo.jpg", "pixels")
	syncAll(t, snd, rcv)
	if rcv.read("photo.jpg") != "pixels" {
		t.Fatal("receive-only did not receive")
	}
	rcv.write("photo.jpg", "local edit")
	rcv.write("extra.txt", "local only")
	syncAll(t, snd, rcv)
	if snd.exists("extra.txt") || snd.read("photo.jpg") != "pixels" {
		t.Fatal("receive-only local change was propagated")
	}
	st, _ := rcv.f.Status()
	if st.ReceiveOnlyChanges == 0 {
		t.Fatal("receive-only local changes not reported")
	}
}

func TestConflictNameDeterministic(t *testing.T) {
	fi := &pbFile{name: "dir/report.pdf", mtime: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC), by: 42}
	got := ConflictName("dir/report.pdf", fi.info())
	want := "dir/report.conflict-" + identity.ShortString(42) + "-20260102-030405.pdf"
	if got != want {
		t.Fatalf("got %s want %s", got, want)
	}
	if n := ConflictName(".bashrc", fi.info()); !strings.HasPrefix(n, ".bashrc.conflict-") {
		t.Fatalf("dotfile conflict name = %s", n)
	}
}

// TestEqualVersionsDifferentContentConverge reproduces simulation seed
// 100886: two devices resolve conflicts from different partial views and
// reach the same merged version for different states (deleted on c, file
// on b). The states must still converge, the modification winning.
func TestEqualVersionsDifferentContentConverge(t *testing.T) {
	clock := &testClock{t: time.Unix(1700000000, 0)}
	a := newNode(t, "a", clock, Config{})
	b := newNode(t, "b", clock, Config{})
	c := newNode(t, "c", clock, Config{})
	b.write("x", "base")
	syncAll(t, a, b, c)
	src := newSource(a, b, c)

	// a deletes x; only c hears about it.
	a.fs.UserDo(func() error { return a.fs.Remove("x") })
	clock.tick()
	a.scan()
	send(t, a, c)
	c.pull(src)

	// b edits x; a resolves deletion versus edit: the edit wins, with the
	// merged version {a, b}.
	b.write("x", "edited")
	b.scan()
	send(t, b, a)
	a.pull(src)
	if a.read("x") != "edited" {
		t.Fatal("a: the edit must win over its deletion")
	}

	// b deletes x again before hearing from a; c merges the two deletions.
	clock.tick()
	clock.tick()
	b.fs.UserDo(func() error { return b.fs.Remove("x") })
	b.scan()
	send(t, b, c)
	c.pull(src)

	// b now hears a's resolution: edit beats deletion, merged version is
	// the same vector as c's merged deletion.
	send(t, a, b)
	b.pull(src)
	lb, _ := b.db.Local("x")
	lc, _ := c.db.Local("x")
	if lb == nil || lc == nil || !index.VectorEqual(lb.Version, lc.Version) || lb.Deleted == lc.Deleted {
		t.Fatalf("scenario did not produce equal versions with different states: b=%v c=%v", lb, lc)
	}

	syncAll(t, a, b, c)
	assertSame(t, a, b)
	assertSame(t, a, c)
	if c.read("x") != "edited" {
		t.Fatal("c must get the edit back")
	}
}

// TestRefusedNameFailsBeforeDownload: on a platform whose storage refuses
// some characters (Android), such a file is reported at once, with a clear
// message, and none of its blocks is fetched.
func TestRefusedNameFailsBeforeDownload(t *testing.T) {
	old := refusedChars
	refusedChars = `"*:<>?\|`
	t.Cleanup(func() { refusedChars = old })
	clock := &testClock{t: time.Unix(1700000000, 0)}
	a := newNode(t, "a", clock, Config{})
	b := newNode(t, "b", clock, Config{})
	a.write("notes: v2.txt", "draft")
	a.write("ok.txt", "fine")
	a.scan()
	send(t, a, b)
	src := newSource(a)
	st := b.pull(src)
	if b.read("ok.txt") != "fine" || b.exists("notes: v2.txt") {
		t.Fatal("wrong files pulled")
	}
	if st.Failed != 1 || src.calls != 1 {
		t.Fatalf("failed %d, block fetches %d: want 1 and 1 (ok.txt only)", st.Failed, src.calls)
	}
	status, err := b.f.Status()
	if err != nil {
		t.Fatal(err)
	}
	if len(status.Errors) != 1 || status.Errors[0].Name != "notes: v2.txt" || !strings.Contains(status.Errors[0].Message, `":" is refused`) {
		t.Fatalf("errors: %+v", status.Errors)
	}
}

// gatedSource serves its first block at once and the others once released.
type gatedSource struct {
	*source
	served  int
	release chan struct{}
}

func (g *gatedSource) Fetch(devs []identity.DeviceID, folder, name string, off int64, size uint32, hash []byte) ([]byte, error) {
	if g.served > 0 {
		<-g.release
	}
	g.served++
	return g.source.Fetch(devs, folder, name, off, size, hash)
}

// TestPullProgressWhileRunning: a file applied counts as progress before
// the pull ends, so that a long first synchronization is not reported
// stalled.
func TestPullProgressWhileRunning(t *testing.T) {
	clock := &testClock{t: time.Unix(1700000000, 0)}
	a := newNode(t, "a", clock, Config{})
	b := newNode(t, "b", clock, Config{})
	a.write("one.txt", "first file")
	a.write("two.txt", "second file")
	a.scan()
	send(t, a, b)
	if !b.f.LastApplied().IsZero() {
		t.Fatal("progress before any pull")
	}
	g := &gatedSource{source: newSource(a), release: make(chan struct{})}
	done := make(chan PullStats, 1)
	go func() {
		st, _ := b.f.Pull(context.Background(), g)
		done <- st
	}()
	deadline := time.Now().Add(5 * time.Second)
	for b.f.LastApplied().IsZero() {
		if time.Now().After(deadline) {
			close(g.release)
			t.Fatal("no progress while the pull runs")
		}
		time.Sleep(5 * time.Millisecond)
	}
	select {
	case st := <-done:
		t.Fatalf("pull ended before the second block: %+v", st)
	default:
	}
	close(g.release)
	if st := <-done; st.Applied != 2 {
		t.Fatalf("pull %+v", st)
	}
}
