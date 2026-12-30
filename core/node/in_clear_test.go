package node

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"hlekkr/core/config"
	"hlekkr/core/pairing"
)

// inClear returns what n says of a folder that node has in clear, "" if it
// says nothing.
func inClear(n, node *tnode, folder string) string {
	for _, p := range problemsOf(n, "folder-in-clear") {
		if p.Folder == folder && p.Device == node.ID().String() {
			return p.Message
		}
	}
	return ""
}

// keptBy lists the nodes that n says a folder is kept by.
func keptBy(t *testing.T, n *tnode, folder string) (out []string) {
	t.Helper()
	st, err := n.Folder(folder)
	must(t, err)
	for _, vp := range st.Nodes {
		out = append(out, vp.Device.String())
	}
	return out
}

// adoptedTwice makes a device that had the folder "f" of another one as a
// trusted device, and that is an untrusted node since: it was removed, then
// adopted again.
func adoptedTwice(t *testing.T) (a, node *tnode) {
	t.Helper()
	a, node = newTestNode(t, "alpha"), newTestNode(t, "rented")
	must(t, a.AddFolder(config.Folder{ID: "f", Label: "Documents", Path: a.folder}))
	must(t, os.WriteFile(filepath.Join(a.folder, "one.txt"), []byte("one"), 0o644))
	must(t, a.Rescan("f"))
	_, err := useJoin(t, node, a, pairing.Grant{Folders: []string{"f"}}) // trusted, unless said otherwise
	must(t, err)
	waitFor(t, "the folder offered", 20*time.Second, func() bool { return offered(node, "f") })
	must(t, node.AddFolder(config.Folder{ID: "f", Path: node.folder}))
	waitFor(t, "the file on the node", 30*time.Second, func() bool { return readFile(filepath.Join(node.folder, "one.txt")) == "one" })
	must(t, a.RevokePeer(node.ID()))
	waitFor(t, "the revocation there", 20*time.Second, func() bool { return hasProblem(node, "self-revoked") })
	adoptNode(t, a, node, "f")
	return a, node
}

// TestFolderLeftInClearOnANode: a device adopted as trusted by mistake,
// removed, then adopted as an untrusted node still has its folder in clear,
// and nothing of it is exchanged. Both say so, with what to do, and the node
// counts neither among those that keep the folder nor on a recovery sheet.
// Once the folder is removed there, it is kept encrypted, in the same session.
func TestFolderLeftInClearOnANode(t *testing.T) {
	a, node := adoptedTwice(t)
	waitFor(t, "a problem on both sides", 20*time.Second, func() bool {
		return inClear(a, node, "f") != "" && inClear(node, node, "f") != ""
	})
	for _, n := range []*tnode{a, node} {
		if msg := inClear(n, node, "f"); !strings.Contains(msg, "emove the folder") {
			t.Errorf("%s does not say what to do: %s", n.Name(), msg)
		}
	}
	if got := keptBy(t, a, "f"); len(got) != 0 {
		t.Errorf("said to be kept by %v", got)
	}
	if sheet, err := a.CreateRecoverySheet(); err == nil {
		t.Errorf("a recovery sheet for %v, kept by %v", sheet.Folders, sheet.Nodes)
	}
	if p := problemOf(a, "no-recovery-sheet", "f"); p != "" {
		t.Errorf("a sheet is asked for: %s", p)
	}
	b, err := a.FolderBackup("f")
	if err != nil || b.Nowhere != 1 {
		t.Errorf("saved elsewhere: %+v, %v", b, err)
	}
	if x := a.Exchanged(); !x.Done {
		t.Errorf("something is said to be left to exchange: %+v", x)
	}

	sessions := connectedEvents(a)
	must(t, node.RemoveFolder("f"))
	waitFor(t, "the vault", 30*time.Second, func() bool { return vaultEntries(node) == 1 })
	if n := connectedEvents(a); n != sessions {
		t.Errorf("%d new sessions", n-sessions)
	}
	waitFor(t, "the end of the problem on both sides", 20*time.Second, func() bool {
		return inClear(a, node, "f") == "" && inClear(node, node, "f") == ""
	})
	if got := keptBy(t, a, "f"); !slices.Equal(got, []string{node.ID().String()}) {
		t.Errorf("kept by %v", got)
	}
	if readFile(filepath.Join(node.folder, "one.txt")) != "one" {
		t.Error("the files of the node are gone")
	}
	text := printSheet(t, a, node)
	a.Stop()
	d := newTestNode(t, "delta")
	res, err := d.Restore(text, filepath.Join(d.dir, "restored"))
	must(t, err)
	waitFor(t, "the restored file", 60*time.Second, func() bool {
		return readFile(filepath.Join(res.Folders["f"], "one.txt")) == "one"
	})
}

// TestNodeIsJudgedByWhatItSaidLast: a node that is away stays what it was,
// after a restart too: one that keeps the folder still does, one that has it
// in clear still does not. One that was never met raises no problem, and
// counts among those that keep the folder.
func TestNodeIsJudgedByWhatItSaidLast(t *testing.T) {
	a, node := adoptedTwice(t)
	keeper := newTestNode(t, "keeper")
	adoptNode(t, a, keeper, "f")
	waitFor(t, "the vault of the keeper", 30*time.Second, func() bool { return vaultEntries(keeper) == 1 })
	waitFor(t, "the problem", 20*time.Second, func() bool { return inClear(a, node, "f") != "" })
	keeper.Stop()
	node.Stop()
	a = startAgain(t, a)
	never := newTestNode(t, "never met")
	never.Stop()
	must(t, a.AddPeer(config.Peer{ID: never.ID().String(), Name: "never met", Trust: "untrusted"}))
	must(t, a.ShareFolder("f", never.ID()))

	want := []string{keeper.ID().String(), never.ID().String()}
	slices.Sort(want)
	got := keptBy(t, a, "f")
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Errorf("kept by %v, want %v", got, want)
	}
	if inClear(a, node, "f") == "" {
		t.Error("nothing is said any more of the node that has the folder in clear")
	}
	if n := len(problemsOf(a, "folder-in-clear")); n != 1 {
		t.Errorf("%d problems, want that of one node", n)
	}
	sheet, err := a.CreateRecoverySheet()
	must(t, err)
	slices.Sort(sheet.Nodes)
	if !slices.Equal(sheet.Nodes, want) {
		t.Errorf("nodes of the sheet %v, want %v", sheet.Nodes, want)
	}
}

// TestSheetAskedForAtOnce: a recovery sheet that is asked for as soon as a
// folder is shared with a node lists it, although the node answers at first
// that it does not have it. It no longer does once the node had the time to
// create its vault, and did not.
func TestSheetAskedForAtOnce(t *testing.T) {
	var ahead atomic.Int64
	a, node := newTestNodeWith(t, "alpha", aheadBy(&ahead)), newTestNode(t, "node")
	must(t, a.AddFolder(config.Folder{ID: "f", Path: a.folder}))
	node.Stop()
	c := node.Config()
	c.IgnoredFolders = []config.IgnoredFolder{{ID: "f"}} // it stays at its first answer
	must(t, c.Save(filepath.Join(node.dir, "config.toml")))
	node = startAgain(t, node)
	adoptNode(t, a, node, "f")
	waitFor(t, "the answer of the node", 20*time.Second, func() bool { return oneSided(a, node, "f") != "" })
	listed := func(when string) {
		t.Helper()
		if sheet, err := a.CreateRecoverySheet(); err != nil || !slices.Equal(sheet.Nodes, []string{node.ID().String()}) {
			t.Errorf("a sheet asked for %s: nodes %v, %v", when, sheet.Nodes, err)
		}
	}
	listed("at once")
	node.Stop()
	a = startAgain(t, a)
	listed("after a restart, the node away")
	ahead.Store(int64(2 * time.Minute))
	if sheet, err := a.CreateRecoverySheet(); err == nil {
		t.Errorf("a sheet for %v, kept by %v", sheet.Folders, sheet.Nodes)
	}
	if got := keptBy(t, a, "f"); len(got) != 0 {
		t.Errorf("said to be kept by %v", got)
	}
}

// oneSided returns what n says of a folder that nothing is exchanged of with
// a device, "" if it says nothing.
func oneSided(n, about *tnode, folder string) string {
	for _, p := range problemsOf(n, "share-one-sided") {
		if p.Folder == folder && p.Device == about.ID().String() {
			return p.Message
		}
	}
	return ""
}

// TestVaultLeftOnATrustedDevice: the other way round, an untrusted node that
// is removed, then adopted as a trusted device, only has its vault. Both sides
// say so. Once the vault is removed, the folder is offered, and synchronized
// as on any trusted device.
func TestVaultLeftOnATrustedDevice(t *testing.T) {
	a, c := newBackup(t, config.Folder{ID: "f", Label: "Documents"})
	must(t, a.RevokePeer(c.ID()))
	waitFor(t, "the revocation there", 20*time.Second, func() bool { return hasProblem(c, "self-revoked") })
	_, err := useJoin(t, c, a, pairing.Grant{Folders: []string{"f"}})
	must(t, err)
	awaitLink(t, a, c)
	waitFor(t, "a problem on both sides", 20*time.Second, func() bool {
		return strings.Contains(oneSided(a, c, "f"), "encrypted copy") && strings.Contains(oneSided(c, a, "f"), "encrypted copy")
	})
	if b, err := a.FolderBackup("f"); err != nil || b.Nowhere != 1 {
		t.Errorf("saved elsewhere: %+v, %v", b, err)
	}

	must(t, c.RemoveFolder("f"))
	waitFor(t, "the folder offered", 20*time.Second, func() bool { return offered(c, "f") })
	must(t, c.AddFolder(config.Folder{ID: "f", Path: c.folder}))
	waitFor(t, "the file", 30*time.Second, func() bool { return readFile(filepath.Join(c.folder, "f.txt")) == "content of f" })
	must(t, os.WriteFile(filepath.Join(c.folder, "back.txt"), []byte("from c"), 0o644))
	must(t, c.Rescan("f"))
	waitFor(t, "a file the other way", 30*time.Second, func() bool {
		return readFile(filepath.Join(a.dir, "folders", "f", "back.txt")) == "from c"
	})
	waitFor(t, "the end of the problems", 20*time.Second, func() bool {
		return oneSided(a, c, "f") == "" && oneSided(c, a, "f") == ""
	})
}
