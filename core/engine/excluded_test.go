package engine

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"hlekkr/core/index"
	"hlekkr/core/protocol/pb"
)

// excludeLate gives a and b the same files, then has b exclude names.
func excludeLate(t *testing.T, cfg Config, patterns ...string) (a, b *tnode) {
	clock := &testClock{t: time.Unix(1700000000, 0)}
	a, b = newNode(t, "a", clock, Config{}), newNode(t, "b", clock, cfg)
	for _, name := range []string{"doc.txt", "x.log", "out/deep/y.bin", "out/z.bin"} {
		a.write(name, "content of "+name)
	}
	if err := a.fs.Symlink("doc.txt", "out/link"); err != nil {
		t.Fatal(err)
	}
	syncAll(t, a, b)
	b.restart(func(c *Config) { c.Ignores = patterns })
	return a, b
}

// TestPatternAddedLater: files already shared, then excluded on one device,
// stay everywhere. The others are told that this device no longer has them to
// give, under the version they know: they stop counting on it.
func TestPatternAddedLater(t *testing.T) {
	for _, cfg := range []Config{{}, {Type: ReceiveOnly}} {
		t.Run(cfg.Type.String(), func(t *testing.T) {
			a, b := excludeLate(t, cfg, "*.log", "out")
			before := map[string]*pb.FileInfo{}
			for _, name := range []string{"x.log", "out", "out/deep/y.bin", "out/link"} {
				before[name] = b.entry(name)
			}
			tree := liveTree(a)
			if st := b.scan(); st.Deleted != 0 || st.Changed != 6 {
				t.Fatalf("scan: %+v", st)
			}
			for name, was := range before {
				now := b.entry(name)
				if now == nil || !now.Invalid || now.Deleted || !index.VectorEqual(now.Version, was.Version) {
					t.Fatalf("%s: %v, was %v", name, now, was)
				}
			}
			if st := b.scan(); st.Changed+st.Deleted != 0 {
				t.Fatalf("second scan: %+v", st)
			}
			syncAll(t, a, b)
			if got := liveTree(a); fmt.Sprint(got) != fmt.Sprint(tree) {
				t.Fatalf("a: %v", got)
			}
			if !b.exists("x.log") || !b.exists("out/deep/y.bin") {
				t.Fatalf("b: %v", liveTree(b))
			}
			if st := b.status(); st.LocalFiles != 1 || st.ReceiveOnlyChanges != 0 || st.NeedFiles+st.NeedDeletions != 0 {
				t.Fatalf("status: %+v", st)
			}

			// A device that joins now takes them from a, and waits for nothing.
			c := newNode(t, "c", a.clock, Config{})
			send(t, b, c)
			if needs := c.needs(); !slices.Equal(needs, []string{"doc.txt"}) {
				t.Fatalf("needed with b alone: %v", needs)
			}
			send(t, a, c)
			if n, _, err := c.db.NeedsFrom(b.id, 0); err != nil || n != 1 {
				t.Fatalf("waited for from b: %d (%v)", n, err)
			}
			syncAll(t, a, b, c)
			assertSame(t, a, c)

			// Changed and deleted elsewhere meanwhile: nothing moves here.
			a.write("out/z.bin", "second version")
			a.remove("x.log")
			syncAll(t, a, b, c)
			if b.read("out/z.bin") != "content of out/z.bin" || !b.exists("x.log") {
				t.Fatalf("b: %v", liveTree(b))
			}
		})
	}
}

// TestPatternRemoved: a file excluded for a time is what it was before if
// nothing happened to it; a change made meanwhile is a change; a file that is
// gone comes back from the others, it is not deleted there.
func TestPatternRemoved(t *testing.T) {
	for _, cfg := range []Config{{}, {Type: ReceiveOnly}} {
		t.Run(cfg.Type.String(), func(t *testing.T) {
			a, b := excludeLate(t, cfg, "*.log", "out")
			b.scan()
			syncAll(t, a, b)
			b.remove("out/deep/y.bin", "out/link")
			seq := map[string]*pb.FileInfo{}
			for _, name := range []string{"x.log", "out", "out/deep", "out/z.bin"} {
				seq[name] = a.entry(name)
			}

			b.restart(func(c *Config) { c.Ignores = nil })
			b.scan()
			for name, fi := range seq {
				if now := b.entry(name); now.Invalid || now.Deleted || !index.VectorEqual(now.Version, fi.Version) {
					t.Fatalf("%s: %v, want the version %v", name, now, fi.Version)
				}
			}
			if st := b.status(); st.ReceiveOnlyChanges != 0 {
				t.Fatalf("status: %+v", st)
			}
			syncAll(t, a, b)
			assertSame(t, a, b)
			if got := b.read("out/deep/y.bin"); got != "content of out/deep/y.bin" {
				t.Fatalf("y.bin: %q", got)
			}
			if len(trashContents(a))+len(trashContents(b)) != 0 {
				t.Fatalf("trash: %v, %v", trashContents(a), trashContents(b))
			}
			if again := b.scan(); again.Changed+again.Deleted != 0 {
				t.Fatalf("one more scan: %+v", again)
			}
		})
	}
}

// TestChangedWhileExcluded: what happened on both sides while the file was
// excluded is settled as if it had just happened.
func TestChangedWhileExcluded(t *testing.T) {
	a, b := excludeLate(t, Config{}, "*.log", "out")
	b.scan()
	syncAll(t, a, b)
	b.write("x.log", "changed on b")
	a.write("out/z.bin", "changed on a")
	a.remove("out/deep/y.bin")
	syncAll(t, a, b)
	b.restart(func(c *Config) { c.Ignores = nil })
	syncAll(t, a, b)
	assertSame(t, a, b)
	if a.read("x.log") != "changed on b" || b.read("out/z.bin") != "changed on a" || b.exists("out/deep/y.bin") {
		t.Fatalf("a: %v\nb: %v", liveTree(a), liveTree(b))
	}
}

// TestExcludedReceiveOnlyChange: a change made in a receive-only folder is not
// counted while its file is excluded, and is still one afterwards.
func TestExcludedReceiveOnlyChange(t *testing.T) {
	clock := &testClock{t: time.Unix(1700000000, 0)}
	a, b := newNode(t, "a", clock, Config{}), newNode(t, "b", clock, Config{Type: ReceiveOnly})
	a.write("x.log", "from a")
	syncAll(t, a, b)
	b.write("x.log", "mine")
	b.scan()
	for _, tc := range []struct {
		ignores []string
		changes int
	}{{nil, 1}, {[]string{"*.log"}, 0}, {nil, 1}} {
		b.restart(func(c *Config) { c.Ignores = tc.ignores })
		syncAll(t, a, b)
		if st := b.status(); st.ReceiveOnlyChanges != tc.changes || b.read("x.log") != "mine" {
			t.Fatalf("excluded %v: %+v, %v", tc.ignores, st, liveTree(b))
		}
	}
}

// TestDirectoryKeptForExcludedFiles: a directory deleted elsewhere stays when
// it holds excluded files, and nothing more is said of it: neither an error
// here, nor a new directory there.
func TestDirectoryKeptForExcludedFiles(t *testing.T) {
	clock := &testClock{t: time.Unix(1700000000, 0)}
	cfg := Config{Ignores: []string{"node_modules", "*.log"}, MassDeleteRatio: 2}
	a, b := newNode(t, "a", clock, cfg), newNode(t, "b", clock, cfg)
	a.write("app/main.js", "main")
	a.write("app/src/deep/x.js", "x")
	a.write("other.txt", "other")
	syncAll(t, a, b)
	b.write("app/node_modules/m/index.js", "module")
	b.write("app/src/deep/build.log", "log")
	b.scan()

	a.fs.RemoveAll("app")
	left := map[string]string{"other.txt": "other", "app": "<dir>", "app/src": "<dir>", "app/src/deep": "<dir>",
		"app/src/deep/build.log": "log", "app/node_modules": "<dir>", "app/node_modules/m": "<dir>", "app/node_modules/m/index.js": "module"}
	for range 3 {
		syncAll(t, a, b)
		if got := liveTree(b); !maps.Equal(got, left) {
			t.Fatalf("b: %v", got)
		}
		if got := liveTree(a); len(got) != 1 {
			t.Fatalf("a: %v", got)
		}
		if st := b.status(); len(st.Errors) != 0 || st.NeedDeletions != 0 {
			t.Fatalf("b: %+v", st)
		}
	}

	// Made and deleted again elsewhere while this device is away.
	a.fs.Mkdir("app", 0o755)
	a.scan()
	a.fs.RemoveAll("app")
	syncAll(t, a, b)
	if st := b.status(); len(st.Errors) != 0 || st.NeedDeletions != 0 {
		t.Fatalf("b: %+v", st)
	}

	// A file elsewhere cannot have its name: the user is told why.
	a.write("app", "a file")
	a.scan()
	send(t, a, b)
	if st := b.pull(newSource(a)); st.Failed != 1 || !strings.Contains(b.problems()["app"], "excluded files") {
		t.Fatalf("%+v, errors %v", st, b.problems())
	}
	a.remove("app")

	// The same directory made again elsewhere is this one.
	a.write("app/src/new.js", "new")
	syncAll(t, a, b)
	if !b.exists("app/src/new.js") || !b.exists("app/node_modules/m/index.js") || len(b.fileErrors()) != 0 {
		t.Fatalf("b: %v, errors %v", liveTree(b), b.fileErrors())
	}
	a.fs.RemoveAll("app")
	syncAll(t, a, b)

	// Something to synchronize comes into it: the others have it too.
	b.write("app/src/deep/y.js", "y")
	syncAll(t, a, b)
	if !a.exists("app/src/deep/y.js") || a.exists("app/node_modules") {
		t.Fatalf("a: %v", liveTree(a))
	}
	a.fs.RemoveAll("app")
	syncAll(t, a, b)
	for _, n := range []*tnode{a, b} {
		n.restart(func(c *Config) { c.Ignores = []string{"*.log"} })
	}
	syncAll(t, a, b)
	if got := a.read("app/node_modules/m/index.js"); got != "module" {
		t.Fatalf("not excluded any more: %q", got)
	}
}

// TestExcludedFilesAreNotOfTheFolder: the share is that of the files the
// folder synchronizes.
func TestExcludedFilesAreNotOfTheFolder(t *testing.T) {
	kept, logs := names("f", 0, 6), names("log/x", 0, 30)
	a, b := twoWith(t, Config{}, append(kept, logs...)...)
	b.restart(func(c *Config) { c.Ignores = []string{"log"} })
	b.scan()
	deleteOn(t, a, b, append(kept[:4:4], logs...)...)
	b.pull(newSource(a))
	if b.has(kept...) != 6 || b.has(logs...) != 30 || b.status().PendingDeletions != 4 {
		t.Fatalf("%v, %d pending", liveTree(b), b.status().PendingDeletions)
	}
}
