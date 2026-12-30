package engine

import (
	"testing"
	"time"

	"hlekkr/core/index"
)

// A device deletes a directory while another one adds a file to it, and is
// lost before it hears of that file. The directory stays, for every device
// that knows of both, without an error nobody can settle.
func TestDirectoryWithANewFileOutlivesItsDeletion(t *testing.T) {
	clock := &testClock{t: time.Unix(1700000000, 0)}
	lost := newNode(t, "lost", clock, Config{})
	b := newNode(t, "b", clock, Config{})
	c := newNode(t, "c", clock, Config{})
	lost.write("photos/2020/old.jpg", "old")
	syncAll(t, lost, b, c)
	src := newSource(b, c)

	lost.fs.UserDo(func() error { return lost.fs.RemoveAll("photos") })
	clock.tick()
	lost.scan()
	b.write("photos/2020/new.jpg", "new")
	b.scan()
	send(t, lost, b)
	send(t, lost, c)

	b.pull(src)
	if b.exists("photos/2020/old.jpg") || b.read("photos/2020/new.jpg") != "new" {
		t.Fatalf("on b: %v", liveTree(b))
	}
	if st, err := b.f.Status(); err != nil || len(st.Errors) != 0 {
		t.Fatalf("errors: %+v (%v)", st.Errors, err)
	}
	if needs, err := b.db.Needs(); err != nil || len(needs) != 0 {
		t.Fatalf("still needs %+v (%v)", needs, err)
	}
	for _, dir := range []string{"photos", "photos/2020"} {
		here, _ := b.db.Local(dir)
		there, _ := lost.db.Local(dir)
		if here.Deleted || index.Compare(here.Version, there.Version) != index.Greater {
			t.Fatalf("%s: %v, deleted as %v", dir, here, there)
		}
	}
	syncAll(t, b, c)
	assertSame(t, b, c)
	if c.read("photos/2020/new.jpg") != "new" {
		t.Fatalf("on c: %v", liveTree(c))
	}
}

// What the group does not know of does not bring a directory back: it stays
// on this device, and the error says why.
func TestDirectoryWithAnUnknownFileIsAnError(t *testing.T) {
	clock := &testClock{t: time.Unix(1700000000, 0)}
	alone := Config{MassDeleteRatio: 2} // the only file may go
	a, b := newNode(t, "a", clock, alone), newNode(t, "b", clock, alone)
	a.write("dir/file", "x")
	syncAll(t, a, b)
	const refused = "dir/cafe\u0301" // no name that is synchronized
	b.write(refused, "x")
	b.scan()
	a.fs.UserDo(func() error { return a.fs.RemoveAll("dir") })
	clock.tick()
	a.scan()
	send(t, a, b)
	b.pull(newSource(a))
	if !b.exists(refused) || b.exists("dir/file") {
		t.Fatalf("on b: %v", liveTree(b))
	}
	st, err := b.f.Status()
	if err != nil || len(st.Errors) != 2 || st.Errors[0].Name != "dir" || st.Errors[1].Name != refused {
		t.Fatalf("errors: %+v (%v)", st.Errors, err)
	}
	if fi, _ := b.db.Local("dir"); index.Get(fi.Version, b.counter()) != 0 {
		t.Fatalf("the directory was given a new version: %v", fi)
	}
}
