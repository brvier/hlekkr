package sim

import (
	"context"
	"errors"
	"fmt"
	"iter"
	"maps"
	"time"

	"hlekkr/core/engine"
	"hlekkr/core/fsys"
)

// task is a scan or a pull under way. With MidScan and MidPull it is a
// coroutine: it may give way at a disk operation or at a block request, the
// scenario goes on, and a later step resumes it.
type task struct {
	n      *Node
	what   string // "scan" or "pull"
	next   func() (struct{}, bool)
	stop   func()
	yield  func(struct{}) bool
	cancel context.CancelFunc
	// crashAfter is how many operations of the disk it does before a crash
	// strikes, 0 for none; cutAt counts down to the change of the user's
	// files that a power cut prevents (receive).
	crashAfter, cutAt int
	// steady tasks go to their end with nothing in the middle; breaks is how
	// many times the others gave way, at the file of the user under way and
	// disturbed the last one where something happened.
	steady        bool
	breaks        int
	at, disturbed string
	last          string // what the user left in that one
	// What a scan starts from: the last number of the index, and what the
	// user had removed (Node.unseen).
	since  uint64
	unseen map[string]string
	news   int  // Node.news when it began
	acts   int  // Node.acts when it began
	calm   bool // it began in the calm

	scanned engine.ScanStats
	pulled  engine.PullStats
	rescan  bool // the folder asks for another scan
	crashed bool
	err     error
}

// maxBreaks bounds how many times a task gives way, so that it ends.
const maxBreaks = 3

func (n *Node) newTask(what string, crashAfter int) *task {
	ctx, cancel := context.WithCancel(context.Background())
	t := &task{n: n, what: what, cancel: cancel, crashAfter: crashAfter, news: n.news, acts: n.acts, calm: n.c.calm}
	if what == "scan" {
		t.since, t.unseen = n.db.Sequence(), maps.Clone(n.unseen)
	}
	t.next, t.stop = iter.Pull(func(yield func(struct{}) bool) {
		t.yield = yield
		defer cancel()
		defer func() {
			if r := recover(); r == fsys.ErrCrash {
				t.crashed = true
			} else if r != nil {
				panic(r)
			}
		}()
		if !n.untrusted {
			// The daemon looks at the root again before anything else.
			if t.err = n.eng.Init(); t.err != nil {
				return
			}
		}
		if what == "scan" {
			t.scanned, t.err = n.eng.Scan(ctx)
			return
		}
		if crashAfter > 0 {
			n.mfs.CrashAfter(crashAfter)
			defer n.mfs.CrashAfter(0)
		}
		t.pulled, t.err = n.pull(ctx)
	})
	return t
}

// work starts a scan or a pull of n, or resumes the one that gave way.
func (c *Cluster) work(n *Node, what string, crashAfter int) error {
	if n.away {
		return nil
	}
	if n.task == nil {
		n.task = n.newTask(what, crashAfter)
	}
	return c.resume(n)
}

func (c *Cluster) resume(n *Node) error {
	t := n.task
	c.running = t
	_, more := t.next()
	c.running = nil
	if more {
		return nil
	}
	n.task = nil
	switch {
	case t.crashed:
		c.logf("%s: CRASH during %s", n.name, t.what)
		n.takenUnseen(t.last)
		return c.crash(n)
	case t.err != nil && !c.tolerated(t.err, t.calm) && !errors.Is(t.err, context.Canceled):
		return fmt.Errorf("%s %s: %w", n.name, t.what, t.err)
	case c.calm && t.scanned == (engine.ScanStats{}) && t.pulled == (engine.PullStats{}):
		// nothing left to do
	case t.what == "scan":
		c.logf("%s: scan %+v%s", n.name, t.scanned, because(t.err))
	default:
		c.logf("%s: pull %+v%s", n.name, t.pulled, because(t.err))
	}
	for len(n.later) > 0 {
		fn := n.later[0]
		n.later = n.later[1:]
		fn()
	}
	c.checkCustody(n)
	if n.untrusted {
		return nil
	}
	t.rescan = n.eng.RescanNeeded()
	n.remember()
	if t.err == nil {
		n.seen = t.news
	}
	if t.what == "pull" {
		n.halfway(t.acts != n.acts)
	} else {
		c.checkDeletions(n, t.since)
		if t.err == nil && !t.rescan && t.acts == n.acts && !c.traits.Has(Faults) { // it has seen everything
			for data := range t.unseen {
				delete(n.unseen, data)
			}
			for name := range n.emptied {
				if _, err := n.mfs.Lstat(name); err == nil {
					delete(n.emptied, name)
				}
			}
		}
	}
	return nil
}

func because(err error) string {
	if err == nil {
		return ""
	}
	return " (" + err.Error() + ")"
}

// endTask lets the task of n go to its end.
func (c *Cluster) endTask(n *Node) error {
	for n.task != nil {
		n.task.steady = true
		if err := c.resume(n); err != nil {
			return err
		}
	}
	return nil
}

// receive has n put in place what the others have just written: that is when
// its user, or a power cut, disturbs the most. With cutAt, the power fails
// right before that change of its files.
func (n *Node) receive(cutAt int) error {
	c := n.c
	if n.untrusted || n.away || n.task != nil {
		return nil
	}
	for _, o := range c.trusted() {
		if o == n {
			continue
		}
		if files, _, _ := o.userEntries(); len(files) > 0 {
			c.userWrite(o, c.pick(files))
		}
		if err := c.work(o, "scan", 0); err != nil {
			return err
		}
	}
	if _, err := c.deliverAll(); err != nil {
		return err
	}
	n.task = n.newTask("pull", 0)
	n.task.cutAt = cutAt
	return c.resume(n)
}

// finish runs a scan or a pull of n to its end.
func (c *Cluster) finish(n *Node, what string) (*task, error) {
	if err := c.endTask(n); err != nil {
		return nil, err
	}
	t := n.newTask(what, 0)
	n.task = t
	return t, c.endTask(n)
}

// abandon ends the task of n without finishing it: its process is gone, and
// does nothing more on the disk.
func (n *Node) abandon() {
	if t := n.task; t != nil {
		n.disk.off = true
		t.stop()
		n.disk.off = false
		n.task = nil
	}
	n.later = nil
}

// Chances, in percent, that something happens in the middle of a scan or of a
// pull: before a disk operation, more often before one that changes a file of
// the user, who may be writing it at that very moment, and while waiting for a
// block.
const (
	duringScan   = 6
	duringPull   = 4
	duringChange = 20
	duringBlock  = 25
)

// meanwhile lets something happen in the task under way, if it is one of n:
// name is what it is working on, "" when it is only among its own files. It
// stays on a file, its conflict copy included, for so short a time that nothing
// happens there twice. The user acts, more often than not on that very file, or
// the rest of the scenario goes on.
func (n *Node) meanwhile(name string, percent int) {
	c, t := n.c, n.c.running
	if t == nil || t.n != n {
		return
	}
	if origin, ok := engine.ConflictOrigin(name); ok {
		t.at = origin
	} else if name != "" {
		t.at = name
	}
	if t.steady || t.disturbed == t.at || c.rng.IntN(100) >= percent {
		return
	}
	t.disturbed = t.at
	time.Sleep(time.Duration(100+c.rng.IntN(1500)) * time.Millisecond)
	if c.traits.Has(Unplug) && c.rng.IntN(8) == 0 {
		// As long as nothing is recorded, what the task leaves in the directory
		// under the disk would pass for the content of the folder.
		if !n.untrusted && n.db.Sequence() != 0 {
			n.plug()
		}
		return
	}
	if c.rng.IntN(3) == 0 && t.breaks < maxBreaks {
		t.breaks++
		c.logf("%s: (in the middle of a %s, at %s)", n.name, t.what, name)
		if !t.yield(struct{}{}) {
			panic(fsys.ErrCrash)
		}
		return
	}
	if n.untrusted {
		return // nobody works there
	}
	c.logf("%s: (during a %s, at %s)", n.name, t.what, name)
	if c.rng.IntN(2) == 0 && c.isForFiles(name) {
		c.userWrite(n, name)
	} else {
		c.userOp(n)
	}
	data, _ := n.mfs.ReadFile(t.at)
	t.last = string(data)
	if c.rng.IntN(4) == 0 {
		n.eng.Interrupt() // the watcher saw it
	}
}

// awaitBlock is called while n waits for a block of a file.
func (n *Node) awaitBlock(name string) {
	if n.c.traits.Has(MidPull) {
		n.meanwhile(name, duringBlock)
	}
}
