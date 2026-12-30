package engine

import (
	"fmt"
	"testing"
	"time"
)

// deletionPair is a folder on two devices with some files, symbolic links and
// empty directories: a deletes some of them, b receives the deletions.
type deletionPair struct {
	t    *testing.T
	a, b *tnode
}

func newDeletionPair(t *testing.T, cfg Config, files, links, dirs int) *deletionPair {
	t.Helper()
	clock := &testClock{t: time.Unix(1700000000, 0)}
	p := &deletionPair{t: t, a: newNode(t, "a", clock, Config{}), b: newNode(t, "b", clock, cfg)}
	for i := range files {
		p.a.write(fmt.Sprintf("file-%03d", i), fmt.Sprint("content ", i))
	}
	for i := range links {
		if err := p.a.fs.Symlink("file-000", fmt.Sprintf("link-%03d", i)); err != nil {
			t.Fatal(err)
		}
	}
	for i := range dirs {
		if err := p.a.fs.Mkdir(fmt.Sprintf("dir-%03d", i), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	syncAll(t, p.a, p.b)
	return p
}

// remove deletes on a the entries of a kind numbered from one number to
// another, and has b receive that. It returns how many of them b still holds.
func (p *deletionPair) remove(kind string, from, to int) int {
	p.t.Helper()
	p.a.fs.UserDo(func() error {
		for i := from; i < to; i++ {
			if err := p.a.fs.Remove(fmt.Sprintf("%s-%03d", kind, i)); err != nil {
				return err
			}
		}
		return nil
	})
	p.a.scan()
	send(p.t, p.a, p.b)
	p.b.pull(newSource(p.a))
	return p.left(kind, from, to)
}

func (p *deletionPair) left(kind string, from, to int) (n int) {
	for i := from; i < to; i++ {
		if p.b.exists(fmt.Sprintf("%s-%03d", kind, i)) {
			n++
		}
	}
	return n
}

func (p *deletionPair) pending() int {
	p.t.Helper()
	st, err := p.b.f.Status()
	if err != nil {
		p.t.Fatal(err)
	}
	return st.PendingDeletions
}

// Deletions wait for a confirmation when they are many for the folder, and
// also when they are many at all: five thousand files of a hundred thousand
// are a small share of it. Symbolic links count like files, directories do
// not: they hold nothing any more.
func TestWhichDeletionsAreHeldBack(t *testing.T) {
	small := Config{MassDeleteMax: 30}
	for what, tc := range map[string]struct {
		cfg                Config
		files, links, dirs int
		kind               string
		deleted            int
		held               bool
	}{
		"more than the maximum, a small share":       {cfg: small, files: 150, kind: "file", deleted: 40, held: true},
		"fewer than the maximum, a small share":      {cfg: small, files: 150, kind: "file", deleted: 20},
		"most of the folder, fewer than the maximum": {files: 60, kind: "file", deleted: 50, held: true},
		"links, most of the folder":                  {files: 20, links: 60, kind: "link", deleted: 55, held: true},
		"files, few next to the links":               {files: 40, links: 90, kind: "file", deleted: 35},
		"empty directories":                          {files: 20, dirs: 60, kind: "dir", deleted: 60},
	} {
		t.Run(what, func(t *testing.T) {
			p := newDeletionPair(t, tc.cfg, tc.files, tc.links, tc.dirs)
			left := p.remove(tc.kind, 0, tc.deleted)
			switch {
			case tc.held && (left != tc.deleted || p.pending() != tc.deleted):
				t.Errorf("%d of %d deletions applied without a confirmation, %d said to wait", tc.deleted-left, tc.deleted, p.pending())
			case !tc.held && (left != 0 || p.pending() != 0):
				t.Errorf("%d of %d deletions held back, %d said to wait", left, tc.deleted, p.pending())
			}
		})
	}
}

// A confirmation is for the deletions the user was shown: neither for more,
// nor for the next ones.
func TestConfirmationIsForTheDeletionsShown(t *testing.T) {
	p := newDeletionPair(t, Config{MassDeleteMax: 30}, 250, 0, 0)
	if err := p.b.f.ConfirmDeletions(40); err == nil {
		t.Fatal("confirmed while nothing waits")
	}
	if left := p.remove("file", 0, 40); left != 40 {
		t.Fatalf("setup: %d deletions held back, want 40", left)
	}
	if left := p.remove("file", 40, 45); left != 5 {
		t.Fatalf("setup: %d more held back, want 5", left)
	}
	if err := p.b.f.ConfirmDeletions(40); err == nil {
		t.Fatal("45 deletions confirmed by who was shown 40")
	}
	if p.b.pull(newSource(p.a)); p.left("file", 0, 45) != 45 {
		t.Fatal("deletions applied on a confirmation that was refused")
	}
	if err := p.b.f.ConfirmDeletions(45); err != nil {
		t.Fatal(err)
	}
	if p.b.pull(newSource(p.a)); p.left("file", 0, 45) != 0 || p.pending() != 0 {
		t.Fatalf("%d confirmed deletions not applied, %d said to wait", p.left("file", 0, 45), p.pending())
	}
	if left := p.remove("file", 45, 90); left != 45 || p.pending() != 45 {
		t.Fatalf("%d of 45 deletions applied on the earlier confirmation, %d said to wait", 45-left, p.pending())
	}
}
