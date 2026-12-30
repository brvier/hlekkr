package sim

import (
	"bytes"
	"crypto/sha256"
	"maps"
	"slices"
	"strings"
	"time"

	"hlekkr/core/brand"
	"hlekkr/core/engine"
	"hlekkr/core/fsys"
	"hlekkr/core/identity"
	"hlekkr/core/index"
	"hlekkr/core/protocol/pb"
)

// contents follows what the users write.
//
// A content that no user replaced or removed must be in the folder at the
// end, under its name or in a conflict copy: being in a trash is not enough,
// nobody would look for it there. One that a user replaced or removed is, on
// each device that had it, in the trash at least; only the user who does it
// destroys anything, on his own disk.
type contents struct {
	counter int
	// written holds every content that a file was given, with where it was
	// last; dates, when it was first; given, those that each name had; left,
	// those that a user took from each name for everybody, or aDirectory. The
	// empty one is left out of all this.
	written map[string]string
	dates   map[string]time.Time
	given   map[string][]string
	left    map[string][]string
	// gone are the contents that a user replaced or removed for everybody,
	// or that were lost with the disk they were on: false for one that a
	// user has wanted back since.
	gone map[string]bool
	// removed are the conflict copies that a user took away, or wrote in: he is
	// owed what he wrote, no more the copy.
	removed map[string]bool
	// dirs are the directories that must be there at the end, with the user
	// who made each: nothing that he did not know of was done under its name,
	// and nobody removed it.
	dirs map[string]string

	// twins are the files every trusted device started with (Options.Twins);
	// changed counts, per twin and per device, the user's changes to it.
	twins   map[string]bool
	changed map[string]map[int]int
}

// aDirectory stands for a directory among the contents of files.
const aDirectory = "a directory"

func newContents() contents {
	return contents{
		written: map[string]string{}, dates: map[string]time.Time{}, given: map[string][]string{},
		left: map[string][]string{}, gone: map[string]bool{}, removed: map[string]bool{},
		dirs: map[string]string{},
	}
}

// userFiles returns the content of the files of a disk that are the user's.
func userFiles(m *fsys.MemFS) map[string]string {
	out := map[string]string{}
	for name, e := range m.Snapshot(brand.ReservedDir) {
		if !e.Dir && !e.Symlink {
			out[name] = string(e.Data)
		}
	}
	return out
}

// storage is the disk the folder of n is on, whether it is there or not.
func (n *Node) storage() *fsys.MemFS {
	if n.unplugged != nil {
		return n.unplugged
	}
	return n.mfs
}

// publishes reports whether what the user of n does at a name is for the
// other devices too.
func (n *Node) publishes(name string) bool {
	return !n.away && n.kind != engine.ReceiveOnly && !n.excluded(name)
}

// inSomeFolder reports whether a content is in the folder of some device.
func (c *Cluster) inSomeFolder(data string) bool {
	for _, n := range c.trusted() {
		for _, d := range userFiles(n.storage()) {
			if d == data {
				return true
			}
		}
	}
	return false
}

// stays reports whether a content that the user of n removes there stays on
// another device: under a name that nobody took it from for everybody.
func (c *Cluster) stays(n *Node, data string) bool {
	for _, o := range c.trusted() {
		for name, d := range userFiles(o.storage()) {
			if d == data && o != n && !slices.Contains(c.left[name], data) {
				return true
			}
		}
	}
	return false
}

// track notes what an action of the user of n writes and makes disappear. The
// function it returns is to be called after the action.
func (c *Cluster) track(n *Node) func() {
	n.acts++
	before := n.mfs.Snapshot(brand.ReservedDir)
	return func() {
		after := n.mfs.Snapshot(brand.ReservedDir)
		// more counts the files that others know of, per content; here are
		// the contents still in the folder of n.
		more, here := map[string]int{}, map[string]bool{}
		for name, e := range after {
			data := string(e.Data)
			if e.Dir && !before[name].Dir {
				delete(c.dirs, name)
				if n.comesAfter(name) {
					c.dirs[name] = n.name
				}
			}
			if e.Dir || e.Symlink {
				if _, ok := before[name]; !ok {
					n.emptied[name] = true // by the engine, if the index still has it
				}
				continue
			}
			here[data] = true
			if n.publishes(name) {
				more[data]++
			}
			if b, ok := before[name]; !ok || b.Dir || b.Symlink || string(b.Data) != data {
				c.gives(n, name, data)
				if engine.IsConflictName(name) {
					c.removed[name] = true
				}
			}
			if n.plain && e.Mode.Perm() != plainFile {
				n.mfs.UserDo(func() error { return n.mfs.Chmod(name, plainFile) })
			}
		}
		for name, e := range before {
			a, there := after[name]
			if e.Dir && !a.Dir {
				delete(c.dirs, name)
			}
			if e.Symlink || !n.publishes(name) {
				continue
			}
			data := string(e.Data)
			if e.Dir {
				data = aDirectory
			} else {
				more[data]--
			}
			if data != "" && (!there || a.Dir != e.Dir || a.Symlink || !e.Dir && string(a.Data) != data) {
				c.left[name] = append(c.left[name], data)
			}
		}
		for data, k := range more {
			if k < 0 {
				c.gone[data] = true
			}
		}
		for name, e := range before {
			data := string(e.Data)
			_, there := after[name]
			if !there {
				n.emptied[name] = true
				if engine.IsConflictName(name) {
					c.removed[name] = true
				}
			}
			if e.Dir || e.Symlink || here[data] {
				continue
			}
			delete(n.custody, data)
			delete(n.kept, data)
			_, left := c.gone[data]
			switch {
			case n.publishes(name):
			case left || !c.stays(n, data):
				c.gone[data] = true
			case n.away:
			case there:
				n.private[data] = name
			default:
				n.unseen[data] = name
			}
		}
		for name := range c.twins {
			b, a := before[name], after[name]
			if b.Mode != a.Mode || b.Target != a.Target || !bytes.Equal(b.Data, a.Data) {
				if c.changed[name] == nil {
					c.changed[name] = map[int]int{}
				}
				c.changed[name][n.idx]++
			}
		}
	}
}

// gives notes that a file of n was given a content.
func (c *Cluster) gives(n *Node, name, data string) {
	if data == "" {
		return // nobody misses an empty file
	}
	switch _, known := c.written[data]; {
	case n.publishes(name):
		delete(n.kept, data)
	case !known && !n.away:
		n.kept[data] = name
	}
	c.written[data] = n.name + ":" + name
	if st, err := n.mfs.Lstat(name); err == nil && c.dates[data].IsZero() {
		c.dates[data] = st.ModTime()
	}
	n.custody[data] = name
	if n.publishes(name) {
		for _, was := range n.past[name] {
			if was != data && n.replaces(name, was) {
				c.gone[was] = true
				c.left[name] = append(c.left[name], was)
			}
		}
	}
	given, taken := slices.Contains(c.given[name], data), slices.Contains(c.left[name], data)
	if !given {
		c.given[name] = append(c.given[name], data)
	}
	back := n.returns(name, data)
	if (given || taken) && (!n.publishes(name) || !back && !n.comesAfter(name)) {
		// The others had it there, and n did not, or its index does not
		// follow what is there: nothing tells it from an old copy of theirs,
		// which gives way to what was made from it (D62), a deletion say.
		if taken {
			c.gone[data] = true
		}
		return
	}
	if c.gone[data] {
		c.gone[data] = false
	}
	if taken && back {
		n.async(func() {
			// A pull that had just put something else there has recorded it.
			if now, err := n.mfs.ReadFile(name); err == nil && string(now) == data && !n.returns(name, data) {
				c.gone[data] = true
			}
		})
	}
}

// replaces reports whether what the user of n writes under a name comes after
// a content that it had there, and that he removed while it was excluded or
// while the folder only received: the index still has it, or has forgotten it
// but not the versions that it gave, or knows which one is missing here alone.
func (n *Node) replaces(name, was string) bool {
	if n.db == nil {
		return false
	}
	fi, err := n.db.Local(name)
	if fi == nil {
		return err == nil && n.c.written[was] == n.name+":"+name
	}
	return holds(fi, was) || fi.Deleted && fi.Invalid && len(fi.GetVersion().GetCounters()) > 0
}

// returns reports whether the index of n knows a content that is given to a
// name for one that comes back: it had it there, then something else. What it
// received since says which way the file went elsewhere, and no more. When
// another device went the same way, content after content, nothing tells the
// two apart: what it did next was made from this one too.
func (n *Node) returns(name, data string) bool {
	past := n.past[name]
	if !slices.Contains(past, data) || past[len(past)-1] == data {
		return false
	}
	if n.db != nil {
		fi, _ := n.db.Local(name)
		if fi != nil && identity.ShortString(fi.ModifiedBy) != n.id.Short() && !hadLeft(fi, data) {
			return false
		}
	}
	held := func(o *Node) []string {
		return slices.DeleteFunc(slices.Clone(o.past[name]), func(was string) bool { return was == "" })
	}
	// What the devices have seen themselves, and what their indexes say of it,
	// which is known of a file they have received as well.
	way, told := append(held(n), data), append(n.told(name), string(digestOf(data)))
	return !slices.ContainsFunc(n.c.trusted(), func(o *Node) bool {
		return o != n && (within(held(o), way) || within(o.told(name), told))
	})
}

// told returns the digests of the contents that a file had, one after the
// other, as far as the index of n knows.
func (n *Node) told(name string) []string {
	if n.db == nil {
		return nil
	}
	fi, _ := n.db.Local(name)
	if fi == nil {
		return nil
	}
	var out []string
	for _, a := range fi.Ancestors {
		out = append(out, string(a))
	}
	if now := engine.ContentDigest(fi); now != nil {
		out = append(out, string(now))
	}
	return out
}

// within reports whether list has the elements of part in a row.
func within(list, part []string) bool {
	for i := 0; i+len(part) <= len(list); i++ {
		if slices.Equal(list[i:i+len(part)], part) {
			return true
		}
	}
	return false
}

// comesAfter reports whether what the user of n puts under a name is for all
// a change made after what was done there: every device has seen what its own
// user did, n has heard of it, and has nothing to receive. Only Again looks at
// it.
func (n *Node) comesAfter(name string) bool {
	c := n.c
	if !c.traits.Has(Again) || len(c.traits.Without(knowing)) > 0 || n.db == nil || n.seen < n.news {
		return false
	}
	mine, _ := n.db.Local(name)
	for _, o := range c.trusted() {
		if o == n {
			continue
		}
		theirs, _ := o.db.Local(name)
		_, err := o.mfs.Lstat(name)
		switch {
		case theirs == nil || theirs.Deleted:
			if err == nil {
				return false
			}
		case !o.recorded()[name]:
			return false
		}
		switch {
		case theirs == nil:
		case mine != nil:
			if order := index.Compare(mine.Version, theirs.Version); order != index.Equal && order != index.Greater {
				return false
			}
		case !theirs.Deleted || !n.heardOf(theirs):
			return false
		}
	}
	return true
}

// remember notes what the index of n holds by now.
func (n *Node) remember() {
	files := userFiles(n.mfs)
	for name := range n.past {
		files[name] += "" // those that are gone too
	}
	for name, data := range files {
		if fi, _ := n.db.Local(name); fi != nil && fi.Permissions != 0 {
			n.modes[name] = true
			if st, err := n.mfs.Lstat(name); err == nil && !fi.Invalid && uint32(st.Mode().Perm()) == fi.Permissions {
				delete(n.given, name)
			}
		}
		past := n.past[name]
		if len(past) == 0 && data == "" || len(past) > 0 && past[len(past)-1] == data {
			continue
		}
		if fi, _ := n.db.Local(name); holds(fi, data) || data == "" && fi != nil && fi.Deleted {
			n.past[name] = append(past, data)
		}
	}
}

// reveal notes which changes that n kept for itself are now for the others
// too: its settings changed.
func (n *Node) reveal() {
	take := func(name, data string) {
		n.c.gone[data] = true
		n.c.left[name] = append(n.c.left[name], data)
	}
	for _, changes := range []map[string]string{n.private, n.unseen} {
		for data, name := range changes {
			if n.publishes(name) {
				take(name, data)
				delete(changes, data)
			}
		}
	}
	var shown []string
	for name, data := range userFiles(n.storage()) {
		if !n.publishes(name) {
			continue
		}
		shown = append(shown, data)
		past := n.past[name]
		// What he wrote while the folder only received, after a scan had seen the
		// name empty, is new to the others even if the index has it by now.
		if len(past) == 0 || past[len(past)-1] == data && n.kept[data] == "" {
			continue
		}
		for _, was := range past {
			if was != data {
				take(name, was) // what he wrote or moved there replaces it
			}
		}
	}
	for _, data := range shown {
		delete(n.kept, data)
	}
}

// checkCustody looks at the disk of n after the engine worked on it: what was
// there and that its user did not remove still is.
func (c *Cluster) checkCustody(n *Node) {
	if n.untrusted {
		return
	}
	for name, data := range userFiles(n.storage()) {
		if data != "" {
			n.custody[data] = name
		}
	}
	n.answer(c.problems.add)
}

// answer verifies that every content n has custody of is in its folder or in
// its trash.
func (n *Node) answer(add func(string, ...any)) {
	settled := n.settled()
	for data, name := range n.custody {
		if !settled[data] {
			add("%s: the content of %s (%q...) is neither in the folder nor in the trash", n.name, name, truncate(data))
		}
	}
}

// settled returns the contents of the files of n and of its trash.
func (n *Node) settled() map[string]bool {
	out := map[string]bool{}
	for name, e := range n.storage().Snapshot("") {
		if !e.Dir && !e.Symlink && (!reserved(name) || strings.HasPrefix(name, trash)) {
			out[string(e.Data)] = true
		}
	}
	return out
}

// checkDeletions looks at the deletions that a scan of n recorded, among the
// entries it numbered after since: each is the work of its user or of another
// device. A file missing for any other reason would be removed everywhere.
func (c *Cluster) checkDeletions(n *Node, since uint64) {
	if c.traits.Has(Unshare) {
		return // nothing is known any more of what the others removed
	}
	entries, err := n.db.LocalSince(since, 1<<20)
	if err != nil {
		c.problems.add("%s: %v", n.name, err)
	}
	for _, fi := range entries {
		switch {
		case !fi.Deleted || fi.Invalid: // one that is invalid only says that n has it not
		case identity.ShortString(fi.ModifiedBy) != n.id.Short():
			// Another device said so, which may have changed its mind since.
		case n.hasEmptied(fi.Name) || n.removedElsewhere(fi.Name):
		case fi.Type == pb.FileType_DIRECTORY && c.traits.Has(NoExchange):
			// An empty directory leaves before the file that takes its place
			// comes, and a crash in between shows.
		default:
			c.problems.add("%s: the scan takes %s for removed, nobody did it", n.name, fi.Name)
		}
	}
}

// hasEmptied reports whether the user of n took what was under this name. On a
// disk that ignores case, he may have named it in another one, or made in
// another one the directory that a pull was about to make: what the pull put in
// it is then there under his own name.
func (n *Node) hasEmptied(name string) bool {
	if n.emptied[name] || !n.folds {
		return n.emptied[name]
	}
	for other := range n.emptied {
		if strings.EqualFold(other, name) {
			return true
		}
	}
	_, err := n.mfs.Lstat(name)
	return err == nil
}

// removedElsewhere reports whether another device told n that a file is gone.
func (n *Node) removedElsewhere(name string) bool {
	entries, _ := n.db.Remotes(name)
	return slices.ContainsFunc(entries, func(e index.RemoteEntry) bool { return e.File.Deleted })
}

// excuse notes the files that the index of n has and its disk has not, or in
// another case: the two are not of the same day, and nothing tells them from
// those that its user removed, for everybody.
func (n *Node) excuse() {
	here := n.storage().Snapshot(brand.ReservedDir)
	n.db.LocalAll(func(fi *pb.FileInfo) error {
		if _, ok := here[fi.Name]; ok {
			return nil
		}
		n.emptied[fi.Name] = true
		for data := range n.c.written {
			if holds(fi, data) {
				n.c.gone[data] = true
			}
		}
		return nil
	})
}

// forget notes that n loses its index: it knows no more that a content had
// left its name, then came back, when the others may know the first half.
func (n *Node) forget() {
	for name, data := range userFiles(n.storage()) {
		if i := slices.Index(n.past[name], data); i >= 0 && i < len(n.past[name])-1 {
			n.c.gone[data] = true
		}
	}
	clear(n.past)
}

// fail has the disk of n lose what it had not received yet. The index must
// hold none of it: the other devices would take its word.
func (c *Cluster) fail(n *Node) {
	before, recorded := n.live(), n.recorded()
	n.mfs.Crash()
	if n.untrusted {
		return
	}
	n.writeOff()
	n.halfway(true)
	after := n.live()
	for name, was := range before {
		now, there := after[name]
		switch {
		case recorded[name] && (now.kind != was.kind || now.content != was.content):
			c.problems.add("%s: the crash took %s (%q...), which the index holds", n.name, name, truncate(was.content))
		case !there:
			n.emptied[name] = true
		case was.kind == "file" && now.kind == "file" && now.content == "":
			// A program was writing it: for everybody, what is left is what
			// the user made of it.
			c.gone[was.content] = true
		}
	}
	c.forgetReturns(n)
}

// forgetReturns notes the contents that a user had wanted back, and that the
// disk of n, now in an earlier state, does not have where he had put them: he
// never did it, as far as anybody knows.
func (c *Cluster) forgetReturns(n *Node) {
	now := n.live()
	for data, gone := range c.gone {
		if name, here := strings.CutPrefix(c.written[data], n.name+":"); here && !gone && now[name].content != data {
			c.gone[data] = true
		}
	}
}

// takenUnseen excuses what the user of n wrote in a file right before the engine
// replaced it, when n stopped before it looked at what it had taken away: the
// trash has it, and nothing tells it there from the version before.
func (n *Node) takenUnseen(data string) {
	if n.settled()[data] && !slices.Contains(slices.Collect(maps.Values(userFiles(n.storage()))), data) {
		n.c.gone[data] = true
	}
}

// halfway notes the names that a pull of n emptied on its disk without saying so
// in its index. Others had deleted these files, and it could not record it:
// when a scan finds out, they may have put them back, or be away. Or the winner
// of a conflict left the name of a conflict copy, where it had been since a
// crash, and the copy did not come: only a pull that was disturbed at that very
// moment, by a crash or by the user, does that.
func (n *Node) halfway(disturbed bool) {
	if n.away {
		return
	}
	entries, _ := n.db.LocalSince(0, 1<<20)
	for _, fi := range entries {
		switch _, err := n.mfs.Lstat(fi.Name); {
		case err == nil || fi.Deleted:
		case n.removedElsewhere(fi.Name):
			n.emptied[fi.Name] = true
		case disturbed && engine.IsConflictName(fi.Name):
			n.emptied[fi.Name] = true
			n.c.removed[fi.Name] = true // everywhere, with what the winner holds
		}
	}
}

// recorded lists the names under which the disk of n has what its index says,
// and nothing happened there since the index saw it.
func (n *Node) recorded() map[string]bool {
	out := map[string]bool{}
	if n.untrusted || n.away {
		return out
	}
	tree := n.live()
	n.db.LocalAllCtime(func(fi *pb.FileInfo, seen int64) error {
		e, there := tree[fi.Name]
		if !there || n.emptied[fi.Name] || fi.Deleted || fi.Invalid {
			return nil
		}
		switch st, err := n.mfs.Lstat(fi.Name); e.kind {
		case "file":
			out[fi.Name] = err == nil && holds(fi, e.content) &&
				st.ModTime().UnixNano() == fi.ModifiedNs && fsys.ChangeTime(st) == seen
		case "link":
			out[fi.Name] = fi.Type == pb.FileType_SYMLINK && fi.SymlinkTarget == e.content
		case "dir":
			out[fi.Name] = fi.Type == pb.FileType_DIRECTORY
		}
		return nil
	})
	return out
}

// afterRollBack notes what is gone with the present of a device that is back
// to an earlier day, where its files were those of present.
func (c *Cluster) afterRollBack(n *Node, present map[string]string) {
	if n.untrusted {
		return
	}
	n.writeOff()
	n.excuse()
	n.forget()
	c.forgetReturns(n)
	for name, data := range userFiles(n.mfs) {
		if present[name] != data {
			c.gone[data] = true // the others may know that it had left this name
		}
	}
}

// writeOff notes the contents that the disk of n does not have any more.
func (n *Node) writeOff() {
	settled := n.settled()
	for data := range n.custody {
		if settled[data] {
			continue
		}
		delete(n.custody, data)
		if !n.c.inSomeFolder(data) {
			n.c.gone[data] = true
		}
	}
	for _, name := range n.conflicts {
		if _, err := n.mfs.Lstat(name); err != nil {
			n.c.removed[name] = true
		}
	}
}

// holds reports whether fi is a file with this content.
func holds(fi *pb.FileInfo, data string) bool {
	if fi == nil || fi.Deleted || fi.Type != pb.FileType_FILE || fi.Size != int64(len(data)) {
		return false
	}
	chunks := slices.Collect(slices.Chunk([]byte(data), index.BlockSize))
	return slices.EqualFunc(fi.Blocks, chunks, func(b *pb.BlockInfo, chunk []byte) bool {
		sum := sha256.Sum256(chunk)
		return bytes.Equal(b.Hash, sum[:])
	})
}

// hadLeft reports whether fi lists a content among those that its file had
// before.
func hadLeft(fi *pb.FileInfo, data string) bool {
	digest := digestOf(data)
	return slices.ContainsFunc(fi.Ancestors, func(a []byte) bool { return bytes.Equal(a, digest) })
}

func digestOf(data string) []byte {
	was := &pb.FileInfo{Size: int64(len(data))}
	for chunk := range slices.Chunk([]byte(data), index.BlockSize) {
		sum := sha256.Sum256(chunk)
		was.Blocks = append(was.Blocks, &pb.BlockInfo{Size: uint32(len(chunk)), Hash: sum[:]})
	}
	return engine.ContentDigest(was)
}

func truncate(s string) string {
	if len(s) > 40 {
		return s[:40]
	}
	return s
}
