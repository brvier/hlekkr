package model

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"fmt"
	"sync"
	"testing"
	"time"

	"hlekkr/core/index"
	"hlekkr/core/protocol/pb"
	"hlekkr/core/vault"
)

// exec changes the index of a device behind its back.
func (s *station) exec(query string) {
	s.g.t.Helper()
	db, err := sql.Open("sqlite3", "file:"+s.dbPath+"?_pragma=busy_timeout(10000)")
	if err != nil {
		s.g.t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(query); err != nil {
		s.g.t.Fatal(err)
	}
}

// scan indexes the files of a device.
func (s *station) scan() {
	s.g.t.Helper()
	if _, err := s.eng.Scan(context.Background()); err != nil {
		s.g.t.Fatal(err)
	}
}

// receive has the node take what it was sent, nothing more.
func (g *group) receive() vault.Counts {
	g.t.Helper()
	g.deliver()
	if _, err := g.node.vf.Pull(context.Background(), g.node.m); err != nil {
		g.t.Fatal(err)
	}
	c, err := g.store().Counts()
	if err != nil {
		g.t.Fatal(err)
	}
	return c
}

// nodeError is what a device says of the sending of the folder to the node.
func (s *station) nodeError() string {
	s.g.t.Helper()
	nodes := s.m.VaultPeers("f")
	if len(nodes) != 1 {
		s.g.t.Fatalf("%d untrusted nodes", len(nodes))
	}
	return nodes[0].Error
}

// A device that cannot record the blocks it encrypts would not find them when
// the node asks for them: it sends nothing, says so, and goes on once it can.
func TestNothingIsSentWhenBlocksAreNotRecorded(t *testing.T) {
	k1 := mustKey(t, 1, 1)
	g := newGroup(t)
	a := g.add("a", k1)
	for i := range 3 {
		a.write(content(i))
	}
	a.scan()
	a.exec(`CREATE TRIGGER full_disk BEFORE INSERT ON vault_blocks BEGIN SELECT RAISE(ABORT, 'database or disk is full'); END`)
	a.connect(-1)
	if c := g.receive(); c.Needed != 0 || c.Entries != 0 {
		t.Fatalf("the node was told of files whose blocks nobody can find: %+v", c)
	}
	if a.nodeError() == "" {
		t.Fatal("nothing says that the folder is not sent")
	}

	a.exec(`DROP TRIGGER full_disk`)
	g.now = g.now.Add(unsentRetry)
	a.m.CheckPurges("f")
	if c := g.receive(); c.Entries != 3 || c.Needed != 0 {
		t.Fatalf("the node holds %+v, want the three files", c)
	}
	if e := a.nodeError(); e != "" {
		t.Fatalf("still said: %s", e)
	}
}

// A session that ends stops the sealing at once, and the next one goes on
// from there: a large folder ends up sent over a link that is often cut, and
// by a phone that only works a moment at a time.
func TestSealingGoesOnWhereItWas(t *testing.T) {
	const files, cutAt = 400, 300
	k1 := mustKey(t, 1, 1)
	g := newGroup(t)
	a := g.add("a", k1)
	for i := range files {
		a.write(content(i))
	}
	a.scan()

	reads, activity := 0, uint64(0)
	a.fs.opened = func(string) {
		if reads++; reads == cutAt {
			activity = a.m.Activity()
			a.disconnect()
		}
	}
	before := a.m.Activity()
	a.connect(-1)
	g.deliver()
	if reads != cutAt {
		t.Fatalf("%d files read, want the sealing to stop with the session after %d", reads, cutAt)
	}
	if n := activity - before; n < cutAt/2 {
		t.Fatalf("%d files encrypted count for %d activities: a phone would give up", cutAt, n)
	}

	reads = 0
	a.fs.opened = func(string) { reads++ }
	a.connect(-1)
	g.deliver()
	if want := files - cutAt + recordEvery; reads > want {
		t.Fatalf("%d files read again, want %d at most", reads, want)
	}
	a.fs.opened = nil
	if c := g.receive(); c.Entries != files {
		t.Fatalf("the node holds %d files, want %d", c.Entries, files)
	}
}

// The disk of a folder is unplugged while its files are sealed: none of them
// can be read any more, which says nothing about them. The sealing stops, and
// goes on from there once the disk is back.
func TestSealingWaitsForTheDisk(t *testing.T) {
	const files, awayAt = 10, 4
	k1 := mustKey(t, 1, 1)
	g := newGroup(t)
	a := g.add("a", k1)
	for i := range files {
		a.write(content(i))
	}
	a.scan()
	last := a.db.Sequence()

	reads := 0
	a.fs.opened = func(string) {
		if reads++; reads == awayAt {
			a.fs.away = true
		}
	}
	a.connect(-1)
	g.receive()
	if reads != awayAt {
		t.Errorf("%d files looked for on a disk that is away", reads-awayAt)
	}
	if left := a.m.Unannounced("f"); len(left) > 0 {
		t.Errorf("%d files said to be unreadable: %s", len(left), left[0].Message)
	}
	if e := a.nodeError(); e != "" {
		t.Errorf("the folder says it already, and the node had nothing to do with it: %s", e)
	}

	// Its scans fail until the disk is there: this is the first check after one.
	a.fs.away = false
	a.m.CheckPurges("f")
	if c := g.receive(); c.Entries != files || c.Needed != 0 {
		t.Fatalf("the node holds %+v, want %d files", c, files)
	}
	if a.db.Sequence() != last {
		t.Errorf("%d entries sent to every device again for nothing", a.db.Sequence()-last)
	}
}

// What was encrypted goes without waiting for a whole message of entries,
// which may stand for tens of gigabytes.
func TestSealedFilesAreSentAsTheyCome(t *testing.T) {
	defer func(n int) { sealedAtOnce = n }(sealedAtOnce)
	sealedAtOnce = 8 << 20
	const files = 40
	k1 := mustKey(t, 1, 1)
	g := newGroup(t)
	a := g.add("a", k1)
	big := make([]byte, index.BlockSize)
	for i := range files {
		big[0] = byte(i)
		a.write(fmt.Sprintf("video-%02d", i), string(big))
	}
	a.scan()
	c := a.connect(-1)
	g.deliver()
	updates := 0
	for _, m := range c.sent {
		if m.GetSealedIndexUpdate() != nil {
			updates++
		}
	}
	if want := files * index.BlockSize / sealedAtOnce; updates < want {
		t.Fatalf("%d MiB sent in %d messages, want %d at least", files, updates, want)
	}
}

// The key is renewed while files are being encrypted, and the session ends once
// those are sent. The node does not take them for files under the new key: they
// are sent again in the next session, and the former key opens nothing any more.
func TestKeyRenewedWhileFilesAreSealed(t *testing.T) {
	const files = 5
	k1, k2 := mustKey(t, 1, 1), mustKey(t, 2, 2)
	g := newGroup(t)
	a := g.add("a", k1)
	for i := range files {
		a.write(content(i))
	}
	a.scan()
	reads := 0
	a.fs.opened = func(string) {
		if reads++; reads == 3 {
			a.ring = vault.NewKeyring("f", []*vault.Key{k1, k2}) // KeysChanged waits for the batch
		}
	}
	a.connect(2) // what the device shares, and the batch
	if c := g.receive(); c.Entries != files {
		t.Fatalf("setup: the node holds %+v, want %d files", c, files)
	}
	a.fs.opened = nil
	a.m.KeysChanged("f")

	a.connect(-1)
	g.settle()
	if got := g.kept(); got[2] != files || len(got) != 1 {
		t.Fatalf("files on the node by generation of their key: %v, want %d under the new one", got, files)
	}
	if held, err := g.store().HoldsKey(k1.ID); err != nil || held {
		t.Fatalf("the former key still opens files of the node (%v)", err)
	}
}

// A file that could only be read later is sent again if the session ends
// before the node got it: the node asks for what follows the last entry it
// received, which comes after that file.
func TestFileReadableLaterIsNotLostOnTheWay(t *testing.T) {
	k1 := mustKey(t, 1, 1)
	g := newGroup(t)
	a := g.add("a", k1)
	a.write("1-before", "1")
	a.write("2-locked", "2")
	a.write("3-after", "3")
	a.scan()
	a.fs.unreadable["2-locked"] = true
	c := a.connect(-1)
	if n := g.receive().Entries; n != 2 {
		t.Fatalf("setup: the node holds %d files, want the two readable ones", n)
	}

	a.fs.unreadable["2-locked"] = false
	g.now = g.now.Add(unsentRetry)
	c.room = 0
	a.m.CheckPurges("f")
	g.receive()
	a.connect(-1)
	if n := g.receive().Entries; n != 3 {
		t.Fatalf("the node holds %d files, want 3", n)
	}
	if list := a.m.Unannounced("f"); len(list) != 0 {
		t.Fatalf("still reported: %+v", list)
	}
}

// The folder goes on while its files are sealed for a node, which may take
// hours: the check that follows each pull does not wait for it.
func TestFolderDoesNotWaitForSealing(t *testing.T) {
	k1 := mustKey(t, 1, 1)
	g := newGroup(t)
	a := g.add("a", k1)
	a.write("locked", "1")
	a.write("x", "2")
	a.scan()
	a.fs.unreadable["locked"] = true
	a.connect(-1)
	g.deliver()

	a.write("y", "3")
	var later sync.WaitGroup
	reads := 0
	a.fs.opened = func(name string) {
		if name == "y" {
			reads++
		}
		if name != "y" || reads != 2 {
			return // read by the scan first
		}
		a.m.hooks.Async = func(fn func()) { later.Go(fn) }
		g.now = g.now.Add(unsentRetry)
		checked := make(chan struct{})
		go func() { a.m.CheckPurges("f"); close(checked) }()
		select {
		case <-checked:
		case <-time.After(10 * time.Second):
			t.Error("the folder waits for the end of the sealing")
		}
	}
	a.scan()
	if reads < 2 {
		t.Fatalf("setup: the new file was read %d times", reads)
	}
	later.Wait()
}

// Version 0.14.4 could send entries whose blocks it had not recorded: the
// node asks for them forever. They are recorded once it does.
func TestBlocksNeverRecordedAreFoundAgain(t *testing.T) {
	k1 := mustKey(t, 1, 1)
	g := newGroup(t)
	a := g.add("a", k1)
	for i := range 3 {
		a.write(content(i))
	}
	a.scan()
	a.connect(-1)
	g.deliver()
	a.exec(`DELETE FROM vault_blocks`)
	if c := g.receive(); c.Entries != 0 || c.Needed != 3 {
		t.Fatalf("setup: %+v", c)
	}
	g.now = g.now.Add(unsentRetry)
	a.m.CheckPurges("f")
	if c := g.receive(); c.Entries != 3 || c.Needed != 0 {
		t.Fatalf("the node holds %+v, want the three files", c)
	}
}

// A file whose sealed entry fills a frame on its own is sent; a larger one is
// reported, and does not hold back the others.
func TestLargestFilesSentToANode(t *testing.T) {
	k1 := mustKey(t, 1, 1)
	g := newGroup(t)
	a := g.add("a", k1)
	a.connect(-1)
	g.settle()

	// Every block is the same: only the size of the entry matters here.
	hash := sha256.Sum256([]byte("block"))
	if err := a.db.PutVaultBlocks([]index.VaultBlock{{KeyID: k1.ID, Hash: hash[:], ID: hash[:]}}); err != nil {
		t.Fatal(err)
	}
	var files []*pb.FileInfo
	for i, gib := range []int{1, 140, 200, 1} {
		n := gib << 10
		fi := &pb.FileInfo{Name: fmt.Sprintf("%d GiB (%d)", gib, i), Type: pb.FileType_FILE, Size: int64(n) * index.BlockSize,
			Version: vec(1, 1), Sequence: uint64(i + 1)}
		for range n {
			fi.Blocks = append(fi.Blocks, &pb.BlockInfo{Hash: hash[:], Size: index.BlockSize})
		}
		files = append(files, fi)
	}
	for _, want := range []int{1, 1, 1} { // one message each: the large one is alone
		out, last, err := a.m.sealBatch(a.m.peers[g.node.id], a.m.folders["f"], k1, files)
		if err != nil || len(out.Files) != want {
			t.Fatalf("%d entries up to %d (%v), want %d", len(out.Files), last, err, want)
		}
		files = files[last:]
		for _, fi := range files {
			fi.Sequence -= last
		}
	}
	if len(files) != 0 {
		t.Fatalf("%d entries left", len(files))
	}
	list := a.m.Unannounced("f")
	if len(list) != 1 || list[0].Name != "200 GiB (2)" {
		t.Fatalf("reported as not sent: %+v", list)
	}
}

// The keys a node says it retired matter for those this device has. The node
// is not trusted: it does not fill the index with others.
func TestOnlyKnownRetiredKeysAreKept(t *testing.T) {
	k1, k2 := mustKey(t, 1, 1), mustKey(t, 2, 2)
	g := newGroup(t)
	a := g.add("a", k1, k2)
	a.connect(-1)
	g.settle()
	conn := a.conns[g.node]
	retired := [][]byte{k1.ID}
	for i := range 100 {
		h := sha256.Sum256([]byte{byte(i)})
		retired = append(retired, h[:vault.KeyIDSize])
	}
	if err := a.m.OnMessage(conn, &pb.Message{Body: &pb.Message_ClusterConfig{ClusterConfig: &pb.ClusterConfig{
		Folders: []*pb.ClusterFolder{{Id: "f", IndexId: g.store().IndexID(), RetiredKeys: retired}},
	}}}); err != nil {
		t.Fatal(err)
	}
	kept, err := a.db.NodeRetired(g.node.id)
	if err != nil {
		t.Fatal(err)
	}
	if len(kept) != 1 || !hasID(kept, k1.ID) {
		t.Fatalf("%d retired keys kept, want the one this device has", len(kept))
	}
}
