package engine

import (
	"time"

	"hlekkr/core/protocol/pb"
)

type pbFile struct {
	name  string
	mtime time.Time
	by    uint64
}

func (p pbFile) info() *pb.FileInfo {
	return &pb.FileInfo{Name: p.name, ModifiedNs: p.mtime.UnixNano(), ModifiedBy: p.by}
}

// restart starts n's folder again with other settings, as the daemon does when
// its configuration has changed.
func (n *tnode) restart(change func(*Config)) {
	n.t.Helper()
	change(&n.cfg)
	n.db.Close()
	n.open()
	if err := n.f.Init(); err != nil {
		n.t.Fatal(err)
	}
}

func (n *tnode) entry(name string) *pb.FileInfo {
	n.t.Helper()
	fi, err := n.db.Local(name)
	if err != nil {
		n.t.Fatal(err)
	}
	return fi
}

func (n *tnode) needs() []string {
	n.t.Helper()
	list, err := n.db.Needs()
	if err != nil {
		n.t.Fatal(err)
	}
	out := []string{}
	for _, need := range list {
		out = append(out, need.Name)
	}
	return out
}

func (n *tnode) status() Status {
	n.t.Helper()
	n.f.sumMu.Lock()
	n.f.sum = nil // on a slow machine, what the last one read lasts for a while
	n.f.sumMu.Unlock()
	st, err := n.f.Status()
	if err != nil {
		n.t.Fatal(err)
	}
	return st
}

// remove deletes files as the user does.
func (n *tnode) remove(names ...string) {
	n.t.Helper()
	err := n.fs.UserDo(func() error {
		for _, name := range names {
			if err := n.fs.Remove(name); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		n.t.Fatal(err)
	}
}

// problems returns the messages of the file errors, by name.
func (n *tnode) problems() map[string]string {
	n.t.Helper()
	out := map[string]string{}
	for _, e := range n.fileErrors() {
		out[e.Name] = e.Message
	}
	return out
}
