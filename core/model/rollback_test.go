package model

import (
	"maps"
	"slices"
	"strings"
	"testing"
	"time"
)

// A device whose state goes back to an earlier one (a backup, a snapshot, a
// disk that lost its last writes) has forgotten changes that the others
// received from it. It receives them again, and what it changes from then on
// reaches everyone, what it changes before it meets them included.
func TestStatePutBack(t *testing.T) {
	for _, c := range []struct {
		name  string
		files bool // put back too, not only the index
		old   bool // the other device has version 0.14.4
		node  bool // the two devices only meet through an untrusted node
	}{
		{name: "index and files", files: true},
		{name: "index only"},
		{name: "index and files, with version 0.14.4", files: true, old: true},
		{name: "index only, with version 0.14.4", old: true},
		{name: "index and files, through a node", files: true, node: true},
		{name: "index only, through a node", node: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			l := newLab(t)
			a, b := l.add("a", Trusted), l.add("b", Trusted)
			b.old = c.old
			meet := func() { a.connect(b) }
			if c.node {
				node := l.add("node", Untrusted)
				meet = func() {
					node.connect(a)
					node.connect(b)
				}
			}
			l.share()
			meet()
			a.write("kept", "one")
			a.write("changed", "one")
			a.write("removed", "one")
			l.settle()

			backup := a.save()
			meet()
			a.write("changed", "two")
			a.write("added", "two")
			a.remove("removed")
			l.settle()
			a.putBack(backup, c.files)
			a.start()
			a.write("kept", "three")
			a.write("late", "three")
			a.scan()
			meet()
			l.settle()
			want := map[string]string{"kept": "three", "changed": "two", "added": "two", "late": "three"}
			a.check(want)
			b.check(want)

			a.write("late", "four")
			a.remove("added")
			l.settle()
			want = map[string]string{"kept": "three", "changed": "two", "late": "four"}
			a.check(want)
			b.check(want)
		})
	}
}

// What a device changes after its state went back, before it hears of the
// changes it forgot, was not made from them: both are kept.
func TestChangeMadeOnStatePutBack(t *testing.T) {
	for _, old := range []bool{false, true} {
		l := newLab(t)
		a, b, c := l.add("a", Trusted), l.add("b", Trusted), l.add("c", Trusted)
		b.old = old
		l.share()
		a.connect(b, c)
		b.connect(c)
		a.write("x", "first")
		a.write("y", "first")
		l.settle()
		backup := a.save()
		a.connect(b, c)
		a.write("x", "forgotten")
		l.settle()

		a.putBack(backup, true)
		a.start()
		// More changes than were forgotten: their numbers go past those the
		// others know.
		for range 5 {
			a.write("x", "made after")
			a.write("y", "made after")
			a.scan()
		}
		a.connect(b)
		l.settle()
		a.connect(c)
		l.settle()
		for _, d := range l.members {
			got := d.files()
			if got["x"] != "made after" || got["y"] != "made after" {
				t.Errorf("old=%v, %s: %q", old, d.name, got)
			}
			if !slices.Contains(slices.Collect(maps.Values(got)), "forgotten") {
				t.Errorf("old=%v, %s lost a change without a word: %q", old, d.name, got)
			}
			if len(got) != 3 {
				t.Errorf("old=%v, %s has %q", old, d.name, got)
			}
		}
	}
}

// The same with a disk that lost the last writes of the index, but kept the
// files: nothing was changed by anyone, no conflict comes out of it.
func TestIndexThatLostItsLastWrites(t *testing.T) {
	l := newLab(t)
	a, b := l.add("a", Trusted), l.add("b", Trusted)
	l.share()
	a.connect(b)
	a.write("x", "one")
	l.settle()
	backup := a.save()
	a.connect(b)
	for _, content := range []string{"two", "three", "four"} {
		a.write("x", content)
		a.write("z "+content, content)
		l.settle()
	}
	a.putBack(backup, false)
	a.late = time.Hour // the battery of its clock is empty too
	a.start()
	a.connect(b)
	l.settle()
	want := map[string]string{"x": "four", "z two": "two", "z three": "three", "z four": "four"}
	a.check(want)
	b.check(want)
}

// An untrusted node put back to an earlier state receives again what it
// forgot, and a device that never met the one it came from gets it there.
func TestNodePutBack(t *testing.T) {
	l := newLab(t)
	a, b, node := l.add("a", Trusted), l.add("b", Trusted), l.add("node", Untrusted)
	l.share()
	node.connect(a)
	a.write("x", "one")
	l.settle()
	backup := node.save()
	node.connect(a)
	a.write("x", "two")
	a.write("y", "two")
	l.settle()

	node.putBack(backup, false)
	node.start()
	node.connect(a)
	l.settle()
	// Meanwhile it gave numbers of its own to other entries.
	node.connect(b)
	b.write("z", "three")
	l.settle()
	want := map[string]string{"x": "two", "y": "two", "z": "three"}
	a.check(want)
	b.check(want)
	for _, d := range []*member{a, b} {
		for _, e := range d.events {
			if strings.HasPrefix(e.Type, "vault-") && e.Type != "vault-tampered" {
				t.Errorf("%s: %+v", d.name, e)
			}
		}
	}
}

// Before it meets again the device that had read them, such a node may have
// given the numbers it forgot to other entries: that device asks from a number
// that the node knows, and would never hear of them.
func TestNodePutBackThatCaughtUp(t *testing.T) {
	for _, old := range []bool{false, true} { // the devices have version 0.14.4
		l := newLab(t)
		a, b, node := l.add("a", Trusted), l.add("b", Trusted), l.add("node", Untrusted)
		a.old, b.old = old, old
		l.share()
		node.connect(a)
		a.write("x", "one")
		l.settle()
		backup := node.save()
		node.connect(a)
		a.write("x", "two")
		a.write("y", "two")
		l.settle()

		node.putBack(backup, false)
		node.start()
		node.connect(b)
		want := map[string]string{"x": "two", "y": "two"}
		for _, name := range []string{"u", "v", "w"} {
			b.write(name, "three")
			want[name] = "three"
		}
		l.settle()
		node.connect(a)
		l.settle()
		a.check(want)
		b.check(want)
	}
}
