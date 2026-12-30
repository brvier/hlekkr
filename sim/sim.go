// Package sim is the multi-node simulation bench (SPEC.md §12, phase 1):
// several devices share a folder; their users work in it, the network splits,
// machines crash in the middle of a download, settings change, and each seed
// adds a few less ordinary circumstances (traits.go). After healing, every
// device must hold the same files, and nothing a user wrote may be lost.
//
// A scenario runs in one goroutine and draws everything from its seed. Time
// is that of a testing/synctest bubble, in which it must run: only the
// scenario makes it pass.
package sim

import (
	"bytes"
	"errors"
	"fmt"
	"math/rand/v2"
	"path"
	"slices"
	"strings"
	"time"

	"hlekkr/core/engine"
	"hlekkr/core/vault"
)

// begin is when every scenario starts.
var begin = time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)

// Options configure a scenario.
type Options struct {
	Nodes  int
	Dir    string // temporary directory for databases
	Traits Traits
	// Vault adds an untrusted node (SPEC.md §14).
	Vault VaultMode
	// Twins starts every trusted device with that many identical files,
	// already indexed: a folder another tool had copied before it was
	// shared, where no device knows that the others hold the same
	// (docs/DECISIONS.md D62).
	Twins int
	// Keys gives each device keys of its own, that it renews and receives
	// (keys.go), next to an honest untrusted node.
	Keys *KeyOptions
}

// Cluster is a simulated group of devices sharing one folder.
type Cluster struct {
	seed   uint64
	rng    *rand.Rand
	dir    string
	traits Traits
	nodes  []*Node
	links  []*link
	// changes are what may happen besides the work on the files, habits what
	// the users do besides ordinary actions: both come from the traits.
	changes []func(*Node) error
	habits  []func(*Node)
	files   []string // the names that the users give to files

	// running is the scan or the pull being carried on by the current step.
	running *task
	// calm ends the disorder: nothing fails any more, and nobody acts in the
	// middle of a scan or of a pull.
	calm bool

	contents
	// problems are what went wrong on the way: the scenario stops there.
	problems problems

	mode VaultMode
	key  *vault.Key
	malice
	renewals

	tracing
}

// NewCluster builds the devices of a scenario.
func NewCluster(seed uint64, opts Options) (*Cluster, error) {
	c := &Cluster{
		seed:     seed,
		rng:      rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15)),
		dir:      opts.Dir,
		traits:   opts.Traits,
		mode:     opts.Vault,
		files:    simFiles,
		contents: newContents(),
	}
	if c.traits.Has(LongNames) {
		c.files = slices.Concat(simFiles, longNames)
	}
	time.Sleep(time.Until(begin))
	for _, t := range c.traits {
		if f := changes[t]; f != nil {
			c.changes = append(c.changes, f)
		}
		if f := habits[t]; f != nil {
			c.habits = append(c.habits, f)
		}
	}
	for i := range opts.Nodes {
		c.addNode(fmt.Sprintf("n%d", i))
	}
	if c.mode != NoVault {
		key, err := vault.NewKey("shared", 1, bytes.Repeat([]byte{byte(seed)}, vault.KeySize))
		if err != nil {
			return nil, err
		}
		c.key = key
		c.malice.init()
		c.addNode("v").untrusted = true
	}
	if opts.Keys != nil {
		c.renewals.init(c.key)
		for _, n := range c.trusted() {
			n.keys = []*vault.Key{c.key}
		}
	}
	c.equip()
	if err := c.start(opts); err != nil {
		c.Close()
		return nil, err
	}
	return c, nil
}

// start gives the devices the files they have from the beginning, runs their
// daemons and connects them.
func (c *Cluster) start(opts Options) error {
	if opts.Twins > 0 {
		c.twins, c.changed = map[string]bool{}, map[string]map[int]int{}
	}
	for range opts.Twins {
		name := path.Join(c.pick(simDirs), c.pick(c.files))
		c.counter++
		data := fmt.Sprintf("seed %d twin %d\n", c.seed, c.counter)
		// All of the same date, and most of the same size: one renamed
		// over another is told from it by its change time alone (D63).
		for _, n := range c.trusted() {
			done := c.track(n)
			if n.mfs.WriteFile(name, []byte(data), c.now()) == nil {
				c.twins[name] = true
			}
			done()
		}
	}
	clear(c.changed)
	for _, n := range c.nodes {
		if err := n.start(); err != nil {
			return err
		}
		// As a daemon does when a folder is added: before any exchange.
		if c.twins != nil && !n.untrusted {
			if _, err := c.finish(n, "scan"); err != nil {
				return err
			}
		}
	}
	for i := range c.nodes {
		for j := i + 1; j < len(c.nodes); j++ {
			l := &link{a: i, b: j}
			// Relay: trusted devices never meet, only through the node.
			l.forbidden = c.mode == RelayVault && !c.nodes[i].untrusted && !c.nodes[j].untrusted
			if opts.Keys != nil && !c.nodes[j].untrusted && c.rng.IntN(100) < opts.Keys.Apart {
				l.forbidden = true
			}
			c.links = append(c.links, l)
			c.connect(l)
		}
	}
	return nil
}

// now is the time of the scenario; a device may see another one (Skew).
func (c *Cluster) now() time.Time { return time.Now().Round(0).UTC() }

func (c *Cluster) pick(list []string) string { return list[c.rng.IntN(len(list))] }

// trusted lists the trusted devices.
func (c *Cluster) trusted() []*Node {
	var out []*Node
	for _, n := range c.nodes {
		if !n.untrusted {
			out = append(out, n)
		}
	}
	return out
}

// Run executes a random scenario, then lets the devices agree: first with the
// settings each has by then, and once more, if they hold something back, with
// a plain folder everywhere.
func (c *Cluster) Run(steps int) error {
	defer c.watch()
	for range steps {
		c.watch()
		if err := c.step(); err != nil {
			return err
		}
		if err := c.wrong(); err != nil {
			return err
		}
	}
	if err := c.reunite(); err != nil {
		return err
	}
	if err := c.heal(); err != nil {
		return err
	}
	if !c.restrained() {
		return nil
	}
	if err := c.checkRestrained(); err != nil {
		return fmt.Errorf("with the settings of each device:\n%w", err)
	}
	if err := c.liftSettings(); err != nil {
		return err
	}
	return c.heal()
}

// wrong returns what went wrong during the steps.
func (c *Cluster) wrong() error {
	for _, n := range c.trusted() {
		for _, v := range n.gfs.Violations() {
			c.problems.add("%s: unsafe filesystem operation: %s", n.name, v)
		}
	}
	return c.problems.err()
}

func (c *Cluster) step() error {
	time.Sleep(time.Duration(200+c.rng.IntN(2800)) * time.Millisecond)
	n := c.nodes[c.rng.IntN(len(c.nodes))]
	if n.lost {
		return nil
	}
	if len(c.changes) > 0 && c.rng.IntN(100) < 10 {
		return c.changes[c.rng.IntN(len(c.changes))](n)
	}
	switch r := c.rng.IntN(100); {
	case r < 35:
		if !n.untrusted {
			c.userOp(n)
		}
	case r < 50:
		if !n.untrusted {
			return c.work(n, "scan", 0)
		}
	case r < 68:
		if len(c.links) == 0 {
			return nil
		}
		l := c.links[c.rng.IntN(len(c.links))]
		dir := c.rng.IntN(2)
		k, err := c.deliver(l, dir, 1+c.rng.IntN(4))
		if err != nil {
			return err
		}
		if k > 0 {
			c.logf("deliver %d msg %s->%s", k, c.nodes[[]int{l.a, l.b}[dir]].name, c.nodes[[]int{l.b, l.a}[dir]].name)
		}
	case r < 86:
		crashAfter := 0
		if c.rng.IntN(8) == 0 {
			crashAfter = 1 + c.rng.IntN(12)
		}
		return c.work(n, "pull", crashAfter)
	case r < 93:
		if len(c.links) == 0 {
			return nil
		}
		l := c.links[c.rng.IntN(len(c.links))]
		if l.up {
			c.disconnect(l)
			c.logf("partition %s|%s", c.nodes[l.a].name, c.nodes[l.b].name)
		} else {
			c.connect(l)
			c.logf("heal %s|%s", c.nodes[l.a].name, c.nodes[l.b].name)
		}
	case r < 96:
		c.logf("%s: CRASH (idle)", n.name)
		return c.crash(n)
	default:
		// time passes
	}
	return nil
}

// reunite ends the disorder: what was under way finishes, every disk is back,
// every device is in the folder, on a network that lets it exchange.
func (c *Cluster) reunite() error {
	c.logf("=== heal ===")
	c.calm = true
	for _, n := range c.nodes {
		if n.unplugged != nil {
			n.plug()
		}
		if err := c.endTask(n); err != nil {
			return err
		}
		if n.away {
			if err := n.leaveOrJoin(); err != nil {
				return err
			}
		}
		if n.held {
			n.changeNetwork()
		}
	}
	for _, l := range c.links {
		c.connect(l)
	}
	return c.wrong()
}

const (
	// healRounds is how many times each device scans and pulls, at most,
	// before everything is quiet.
	healRounds = 80
	// retryTime is longer than any device waits before it tries again what
	// failed.
	retryTime = 15 * time.Minute
)

// heal lets the devices exchange until nothing moves any more, not even what
// failed once.
func (c *Cluster) heal() error {
	quiet, waited := 0, false
	var busy []string // what moved during the last round
	for range healRounds {
		time.Sleep(time.Second)
		busy = busy[:0]
		deliver := func() error {
			k, err := c.deliverAll()
			if k > 0 {
				busy = append(busy, fmt.Sprintf("%d messages", k))
			}
			return err
		}
		for _, n := range c.trusted() {
			n.settleCase()
			if err := n.saveAgain(); err != nil {
				return err
			}
			t, err := c.finish(n, "scan")
			if err != nil {
				return err
			}
			if st := t.scanned; st.Changed+st.Deleted+st.Busy > 0 || t.rescan {
				busy = append(busy, fmt.Sprintf("%s: scan %+v", n.name, st))
			}
		}
		if err := deliver(); err != nil {
			return err
		}
		for _, n := range c.nodes {
			t, err := c.finish(n, "pull")
			if err != nil {
				return err
			}
			if st := t.pulled; st.Applied+st.Deferred > 0 || t.rescan || st.Failed > 0 && (n.untrusted || n.fails()) {
				busy = append(busy, fmt.Sprintf("%s: pull %+v", n.name, st))
			}
			if n.confirm() {
				busy = append(busy, n.name+": deletions confirmed")
			}
		}
		if err := deliver(); err != nil {
			return err
		}
		if err := c.wrong(); err != nil {
			return err
		}
		switch quiet++; {
		case len(busy) > 0:
			quiet = 0
		case quiet == 2 && !waited:
			time.Sleep(retryTime)
			quiet, waited = 0, true
		case quiet == 2:
			return nil
		}
	}
	for _, n := range c.nodes {
		busy = append(busy, n.waits()...)
	}
	return fmt.Errorf("no quiescence after %d healing rounds:\n%s", healRounds, strings.Join(busy, "\n"))
}

// waits lists what a device still needs, and the errors it shows.
func (n *Node) waits() (out []string) {
	if n.untrusted {
		needs, _ := n.store.Needs(nil, 1<<20)
		for _, need := range needs {
			for _, from := range need.Candidates {
				if o, err := n.c.keyring("shared").Unseal(from.File); err == nil {
					out = append(out, fmt.Sprintf("%s waits for %s from %s", n.name, o.File.Name, from.Device.Short()))
				}
			}
		}
		return out
	}
	needs, _ := n.db.Needs()
	for _, need := range needs {
		out = append(out, fmt.Sprintf("%s waits for %s (a deletion: %v)", n.name, need.Name, need.Deletion))
	}
	if st, err := n.eng.Status(); err == nil {
		for _, e := range st.Errors {
			out = append(out, fmt.Sprintf("%s: %s: %s", n.name, e.Name, e.Message))
		}
	}
	return out
}

// Close releases the databases.
func (c *Cluster) Close() {
	for _, n := range c.nodes {
		n.abandon()
		n.close()
	}
}

// problems gathers what a check finds wrong.
type problems []string

func (p *problems) add(format string, args ...any) { *p = append(*p, fmt.Sprintf(format, args...)) }

// err is nil without a problem, and lists twenty of them at most.
func (p problems) err() error {
	if len(p) == 0 {
		return nil
	}
	list := slices.Compact(slices.Sorted(slices.Values(p)))
	if len(list) > 20 {
		list = append(list[:20], fmt.Sprintf("... and %d more", len(list)-20))
	}
	return errors.New(strings.Join(list, "\n"))
}

// tolerated reports whether something begun before the calm may end with this
// error: the disk was away, or failed.
func (c *Cluster) tolerated(err error, calm bool) bool {
	return !calm && (errors.Is(err, engine.ErrRootMissing) || c.traits.Has(Faults))
}
