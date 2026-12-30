package engine

import (
	"path"
	"slices"
	"strings"

	"hlekkr/core/index"
	"hlekkr/core/protocol/pb"
)

// gone is a file or a link whose deletion the guard judges.
type gone struct {
	name    string
	size    int64
	content string // ContentDigest
	start   string // hash of its first block, "" for an empty file and a link
}

func goneFile(fi *pb.FileInfo) gone {
	g := gone{name: fi.Name, size: fi.Size, content: string(ContentDigest(fi))}
	if len(fi.Blocks) > 0 {
		g.start = string(fi.Blocks[0].Hash)
	}
	return g
}

// moves tells, of the files to delete, those that were moved: what they hold
// stays in the folder under another name, or the pull that starts brings it
// there. A name stands for one of them only: of ten files that hold the same,
// nine were not moved because the last one stays.
type moves struct {
	f       *Folder
	waiting []gone
	needs   []index.Need      // of the folder, by name
	to      map[string]string // the new name of each, by the old one
	here    int               // how many of these new names hold it already
}

// findMoves looks for the files of waiting under other names. It reads no
// more of the index than what holds, or is to hold, the same as one of them.
func (f *Folder) findMoves(waiting []gone, needs []index.Need) (*moves, error) {
	m := &moves{f: f, waiting: waiting, needs: needs, to: map[string]string{}}
	for _, find := range []func() error{
		m.inPlace,
		func() error { return m.expected(true) },
		// An empty file or a link is nothing to be found by. Those that
		// went along with the files of their directory come first.
		m.along,
		func() error { return m.expected(false) },
	} {
		if err := find(); err != nil || len(m.to) == len(waiting) {
			return m, err
		}
	}
	return m, nil
}

// lost lists by content the files that are not found yet, among those that
// which selects.
func (m *moves) lost(which func(gone) bool) map[string][]string {
	names := map[string][]string{}
	for _, g := range m.waiting {
		if m.to[g.name] == "" && which(g) {
			names[g.content] = append(names[g.content], g.name)
		}
	}
	return names
}

// pair makes the name of fi the new one of a file of lost that held the same.
func (m *moves) pair(lost map[string][]string, fi *pb.FileInfo) bool {
	content := string(ContentDigest(fi))
	names := lost[content]
	if len(names) == 0 {
		return false
	}
	m.to[names[0]], lost[content] = fi.Name, names[1:]
	return true
}

// staying returns the entry of name if what it holds stays there, nil
// otherwise.
func (m *moves) staying(name string) (*pb.FileInfo, error) {
	_, needed := slices.BinarySearchFunc(m.needs, name, func(n index.Need, name string) int { return strings.Compare(n.Name, name) })
	if needed {
		return nil, nil
	}
	fi, err := m.f.db.Local(name)
	if fi == nil || !m.f.isLiveFile(fi) || fi.Invalid {
		return nil, err
	}
	return fi, nil
}

// inPlace finds the files whose content is here under another name: the
// device that moved them tells the new names first.
func (m *moves) inPlace() error {
	lost := m.lost(func(g gone) bool { return g.start != "" })
	var starts []string
	for _, g := range m.waiting {
		if g.start != "" {
			starts = append(starts, g.start)
		}
	}
	names, err := m.f.db.StartingWith(starts)
	if err != nil {
		return err
	}
	for _, name := range names {
		fi, err := m.staying(name)
		if err != nil {
			return err
		}
		if fi != nil && m.pair(lost, fi) {
			m.here++
		}
	}
	return nil
}

// expected finds the files that this pull brings under another name: those
// with a content, or the others. A new name that did not come when it was
// expected is not waited for again.
func (m *moves) expected(content bool) error {
	sizes := map[int64]bool{}
	lost := m.lost(func(g gone) bool {
		if (g.start != "") != content || m.f.notMoved[g.name] {
			return false
		}
		sizes[g.size] = true
		return true
	})
	for _, n := range m.needs {
		if n.Deletion || !sizes[n.Bytes] {
			continue
		}
		local, err := m.f.db.Local(n.Name)
		if err != nil {
			return err
		}
		remotes, err := m.f.db.Remotes(n.Name)
		if err != nil {
			return err
		}
		d := m.f.decide(n.Name, local, remotes)
		if d.kind == decideNone || d.kind == decideDeleted || !m.f.isLiveFile(d.winner.fi) {
			continue
		}
		if m.pair(lost, d.winner.fi) && local != nil && sameContent(local, d.winner.fi) {
			m.here++
		}
	}
	return nil
}

// along finds the empty files and the links that are here where the files
// found so far say that their directory went.
func (m *moves) along() error {
	type way struct{ from, to string }
	files := map[way]int{}      // that went this way
	dirs := map[string]string{} // where most of a directory went
	for _, g := range m.waiting {
		w := way{g.name, m.to[g.name]}
		if w.to == "" {
			continue
		}
		for w.from != "." && w.to != "." && path.Base(w.from) == path.Base(w.to) {
			w = way{parentOf(w.from), parentOf(w.to)}
		}
		if files[w]++; files[w] > files[way{w.from, dirs[w.from]}] {
			dirs[w.from] = w.to
		}
	}
	taken := map[string]bool{}
	for _, g := range m.waiting {
		if g.start != "" || m.to[g.name] != "" {
			continue
		}
		for dir, rest, below := ".", g.name, true; below; {
			if to := dirs[dir]; to != "" && !taken[path.Join(to, rest)] {
				fi, err := m.staying(path.Join(to, rest))
				if err != nil {
					return err
				}
				if fi != nil && string(ContentDigest(fi)) == g.content {
					m.to[g.name], taken[fi.Name] = fi.Name, true
					m.here++
					break
				}
			}
			var next string
			next, rest, below = strings.Cut(rest, "/")
			dir = path.Join(dir, next)
		}
	}
	return nil
}

// hasMoved reports whether what name holds is here under its new name, on the
// disk as in the index.
func (f *Folder) hasMoved(name, to string) bool {
	was, err := f.db.Local(name)
	if err != nil || was == nil {
		return false
	}
	is, err := f.db.Local(to)
	return err == nil && is != nil && sameContent(was, is) && f.asIndexed(is)
}
