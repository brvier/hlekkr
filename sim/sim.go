package sim

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"math/rand/v2"
	"path"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"time"

	"hlekkr/core/brand"
	"hlekkr/core/engine"
	"hlekkr/core/fsys"
	"hlekkr/core/identity"
	"hlekkr/core/index"
	"hlekkr/core/model"
	"hlekkr/core/protocol/pb"
	"hlekkr/core/vault"
)

// Node is one simulated device.
type Node struct {
	c         *Cluster
	idx       int
	name      string
	id        identity.DeviceID
	mfs       *fsys.MemFS
	gfs       *GuardFS
	dbPath    string
	db        *index.DB
	eng       *engine.Folder
	model     *model.Model
	conflicts []string
	errors    []string

	// An untrusted node keeps a vault instead of a folder (sim/vault.go).
	untrusted bool
	vfs       *fsys.MemFS
	store     *vault.Store
	vf        *vault.Folder
	// tampered counts the tampering this trusted device detected.
	tampered int
}

type link struct {
	a, b int
	up   bool
	// forbidden links never come up (devices that only meet through the
	// untrusted node).
	forbidden bool
	conns     [2]*conn         // conns[0] is a's end (talks to b), conns[1] is b's end
	queue     [2][]*pb.Message // queue[0]: a -> b, queue[1]: b -> a
}

type conn struct {
	c      *Cluster
	l      *link
	dir    int // 0: owned by a, 1: owned by b
	closed bool
}

func (k *conn) from() *Node {
	if k.dir == 0 {
		return k.c.nodes[k.l.a]
	}
	return k.c.nodes[k.l.b]
}

func (k *conn) to() *Node {
	if k.dir == 0 {
		return k.c.nodes[k.l.b]
	}
	return k.c.nodes[k.l.a]
}

func (k *conn) DeviceID() identity.DeviceID { return k.to().id }
func (k *conn) RemoteAddr() string          { return "sim:" + k.to().name }

var errClosed = errors.New("connection closed")

func (k *conn) Send(m *pb.Message) error {
	if k.closed {
		return errClosed
	}
	k.l.queue[k.dir] = append(k.l.queue[k.dir], m)
	return nil
}

func (k *conn) RequestBlock(_ context.Context, req *pb.BlockRequest) (*pb.BlockResponse, error) {
	if k.closed {
		return nil, errClosed
	}
	resp := k.to().model.HandleBlockRequest(k.from().id, req)
	if k.c.mode == MaliciousVault && k.to().untrusted {
		resp = k.c.tamperBlock(k.from(), resp)
	}
	if k.from().untrusted {
		k.c.leakCheck(resp)
	}
	return resp, nil
}

func (k *conn) Close(reason string) { k.c.disconnect(k.l) }

// Cluster is a simulated group of devices sharing one folder.
type Cluster struct {
	seed     uint64
	rng      *rand.Rand
	clock    time.Time
	dir      string
	nodes    []*Node
	links    []*link
	contents map[string]bool // every content ever written by a user
	counter  int
	trace    []string
	// Watch, when set, logs every change of that name's local index entry.
	Watch     string
	watchLast map[int]string

	// twins are the files every trusted device started with (Options.Twins);
	// changed counts, per twin and per device, the user's changes to it.
	twins   map[string]bool
	changed map[string]map[int]int

	mode VaultMode
	key  *vault.Key
	malice
}

// Options configure a scenario.
type Options struct {
	Nodes int
	Steps int
	Dir   string // temporary directory for databases
	// Vault adds an untrusted node (SPEC.md §14).
	Vault VaultMode
	// Twins starts every trusted device with that many identical files,
	// already indexed: a folder another tool had copied before it was
	// shared, where no device knows that the others hold the same
	// (docs/DECISIONS.md D62).
	Twins int
}

func (c *Cluster) now() time.Time { return c.clock }

func (c *Cluster) logf(format string, args ...any) {
	c.trace = append(c.trace, fmt.Sprintf("[%s] ", c.clock.Format("15:04:05.0"))+fmt.Sprintf(format, args...))
}

// NewCluster builds the devices of a scenario.
func NewCluster(seed uint64, opts Options) (*Cluster, error) {
	c := &Cluster{
		seed:     seed,
		rng:      rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15)),
		clock:    time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC),
		dir:      opts.Dir,
		contents: map[string]bool{},
	}
	c.mode = opts.Vault
	total := opts.Nodes
	if c.mode != NoVault {
		total++
		key, err := vault.NewKey("shared", 1, bytes.Repeat([]byte{byte(seed)}, vault.KeySize))
		if err != nil {
			return nil, err
		}
		c.key = key
		c.malice.init()
	}
	for i := range total {
		n := &Node{c: c, idx: i, name: fmt.Sprintf("n%d", i)}
		if i >= opts.Nodes {
			n.name, n.untrusted = "v", true
			n.vfs = fsys.NewMemFS(n.name, c.now)
		}
		n.id = identity.ComputeID([]byte(fmt.Sprintf("sim-%d-%s", seed, n.name)), nil)
		n.mfs = fsys.NewMemFS(n.name, c.now)
		n.dbPath = filepath.Join(opts.Dir, n.name+".db")
		c.nodes = append(c.nodes, n)
	}
	if opts.Twins > 0 {
		c.twins, c.changed = map[string]bool{}, map[string]map[int]int{}
	}
	for i := range opts.Twins {
		name := path.Join(c.pick(simDirs), c.pick(simFiles))
		c.counter++
		data := []byte(fmt.Sprintf("seed %d twin %d\n", seed, c.counter))
		// Each its own date, the same on every device: a scan tells a
		// file from another by its size and its date.
		mtime := c.clock.Add(-time.Duration(opts.Twins-i) * time.Minute)
		for _, n := range c.trusted() {
			if n.mfs.WriteFile(name, data, mtime) == nil {
				c.twins[name], c.contents[string(data)] = true, true
			}
		}
	}
	for _, n := range c.nodes {
		if err := n.start(); err != nil {
			return nil, err
		}
		// As a daemon does when a folder is added: before any exchange.
		if c.twins != nil && !n.untrusted {
			if _, err := n.scan(); err != nil {
				return nil, err
			}
		}
	}
	for i := range c.nodes {
		for j := i + 1; j < len(c.nodes); j++ {
			l := &link{a: i, b: j}
			// Relay: trusted devices never meet, only through the node.
			l.forbidden = c.mode == RelayVault && !c.nodes[i].untrusted && !c.nodes[j].untrusted
			c.links = append(c.links, l)
			c.connect(l)
		}
	}
	return c, nil
}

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

func (n *Node) folderConfig() engine.Config {
	return engine.Config{
		ID:                  "shared",
		Label:               "Shared",
		Type:                engine.SendReceive,
		SyncPermissions:     true,
		MassDeleteMax:       1 << 30, // the guard is unit-tested; here it would only stall
		MassDeleteRatio:     2,
		MaxBlockParallelism: 1,
	}
}

func (n *Node) start() error {
	if n.untrusted {
		return n.startVault()
	}
	db, err := index.Open(n.dbPath, index.Options{Synchronous: "OFF"})
	if err != nil {
		return err
	}
	n.db = db
	n.gfs = &GuardFS{FS: n.mfs}
	var m *model.Model
	m = model.New(n.id, n.name, n.c.now, model.Hooks{
		Async:   func(fn func()) { fn() },
		Keyring: n.c.keyring,
		Event: func(e model.Event) {
			if e.Type == "vault-tampered" {
				n.tampered++
				n.c.logf("%s: tampering detected: %s", n.name, e.Message)
			}
		},
	}, nil)
	var others []identity.DeviceID
	for _, o := range n.c.nodes {
		if o != n {
			trust := model.Trusted
			if o.untrusted {
				trust = model.Untrusted
			}
			m.SetDevice(model.Device{ID: o.id, Name: o.name, Trust: trust})
			others = append(others, o.id)
		}
	}
	cfg := n.folderConfig()
	n.eng = engine.New(cfg, n.gfs, db, n.id, n.c.now, func(e engine.Event) {
		switch e.Type {
		case engine.EventConflict:
			n.conflicts = append(n.conflicts, e.Name)
			n.c.logf("%s: conflict copy %s", n.name, e.Name)
		case engine.EventFileError:
			n.c.logf("%s: file error %s: %s", n.name, e.Name, e.Message)
		}
		m.EngineEvent(e)
	})
	if err := n.eng.Init(); err != nil {
		return err
	}
	m.AddFolder(model.FolderSpec{Engine: cfg, Devices: others}, n.eng)
	n.model = m
	return nil
}

func (c *Cluster) connect(l *link) {
	if l.up || l.forbidden {
		return
	}
	l.up = true
	l.conns = [2]*conn{{c: c, l: l, dir: 0}, {c: c, l: l, dir: 1}}
	l.queue = [2][]*pb.Message{}
	c.nodes[l.a].model.OnConnected(l.conns[0])
	c.nodes[l.b].model.OnConnected(l.conns[1])
}

func (c *Cluster) disconnect(l *link) {
	if !l.up {
		return
	}
	l.up = false
	l.conns[0].closed, l.conns[1].closed = true, true
	l.queue = [2][]*pb.Message{}
	c.nodes[l.a].model.OnDisconnected(l.conns[0], errClosed)
	c.nodes[l.b].model.OnDisconnected(l.conns[1], errClosed)
}

// deliver hands up to n queued messages of one direction to the receiver.
func (c *Cluster) deliver(l *link, dir, n int) (int, error) {
	done := 0
	for done < n && l.up && len(l.queue[dir]) > 0 {
		msg := l.queue[dir][0]
		l.queue[dir] = l.queue[dir][1:]
		recv := l.conns[1-dir]
		if c.mode == MaliciousVault && recv.to().untrusted {
			msg = c.tamperMessage(recv.from(), msg)
		}
		if recv.from().untrusted {
			c.leakCheck(msg)
		}
		if err := recv.from().model.OnMessage(recv, msg); err != nil {
			return done, fmt.Errorf("%s handling %T: %w", recv.from().name, msg.Body, err)
		}
		done++
	}
	return done, nil
}

func (c *Cluster) deliverAll() (int, error) {
	total := 0
	for {
		moved := 0
		for _, l := range c.links {
			for dir := range 2 {
				n, err := c.deliver(l, dir, 1<<30)
				if err != nil {
					return total, err
				}
				moved += n
			}
		}
		total += moved
		if moved == 0 {
			return total, nil
		}
	}
}

// restart simulates a crash: unsynced data is lost, the process state is
// rebuilt from what is on disk.
func (c *Cluster) restart(n *Node) error {
	var wasUp []*link
	for _, l := range c.links {
		if (l.a == n.idx || l.b == n.idx) && l.up {
			wasUp = append(wasUp, l)
			c.disconnect(l)
		}
	}
	n.mfs.Crash()
	if n.untrusted {
		n.vfs.Crash()
		n.store.Close()
	} else {
		n.db.Close()
	}
	if err := n.start(); err != nil {
		return err
	}
	for _, l := range wasUp {
		c.connect(l)
	}
	return nil
}

func (n *Node) scan() (engine.ScanStats, error) {
	if n.untrusted {
		return engine.ScanStats{}, nil // a node never scans
	}
	return n.eng.Scan(context.Background())
}

// pull runs a pull, optionally crashing after crashAfter filesystem
// mutations. It reports whether a crash happened.
func (n *Node) pull(crashAfter int) (st engine.PullStats, crashed bool, err error) {
	fs := n.mfs
	if n.untrusted {
		fs = n.vfs
	}
	if crashAfter > 0 {
		fs.CrashAfter(crashAfter)
		defer fs.CrashAfter(0)
	}
	defer func() {
		if r := recover(); r != nil {
			if r == fsys.ErrCrash {
				crashed = true
				return
			}
			panic(r)
		}
	}()
	if n.untrusted {
		vs, err := n.vf.Pull(context.Background(), n.model)
		return engine.PullStats{Applied: vs.Applied, Deferred: vs.Deferred, Failed: vs.Failed}, false, err
	}
	st, err = n.eng.Pull(context.Background(), n.model)
	n.model.CheckPurges("shared")
	return st, false, err
}

// ---------------------------------------------------------------- user

var (
	simDirs  = []string{"", "a", "b", "a/c"}
	simFiles = []string{"f1.txt", "f2.txt", "f3.dat", "notes"}
)

func (c *Cluster) pick(list []string) string { return list[c.rng.IntN(len(list))] }

func (c *Cluster) newContent(n *Node) []byte {
	c.counter++
	tag := fmt.Sprintf("seed %d node %s write %d\n", c.seed, n.name, c.counter)
	var data []byte
	switch r := c.rng.IntN(100); {
	case r < 3: // multi-block file
		size := index.BlockSize + 1 + c.rng.IntN(64<<10)
		data = bytes.Repeat([]byte(tag), size/len(tag)+1)[:size]
	case r < 6: // empty file
		data = []byte{}
	default:
		data = []byte(tag)
	}
	c.contents[string(data)] = true
	return data
}

// userFiles lists the user's own entries (no reserved dir, no conflict copy).
func (n *Node) userEntries() (files, dirs, links []string) {
	snap := n.mfs.Snapshot(brand.ReservedDir)
	for name, e := range snap {
		if engine.IsConflictName(name) {
			continue
		}
		switch {
		case e.Dir:
			dirs = append(dirs, name)
		case e.Symlink:
			links = append(links, name)
		default:
			files = append(files, name)
		}
	}
	sort.Strings(files)
	sort.Strings(dirs)
	sort.Strings(links)
	return
}

func (c *Cluster) userOp(n *Node) {
	if c.twins != nil {
		before := n.mfs.Snapshot(brand.ReservedDir)
		defer func() {
			after := n.mfs.Snapshot(brand.ReservedDir)
			for name := range c.twins {
				if !reflect.DeepEqual(before[name], after[name]) {
					if c.changed[name] == nil {
						c.changed[name] = map[int]int{}
					}
					c.changed[name][n.idx]++
				}
			}
		}()
	}
	files, dirs, links := n.userEntries()
	m := n.mfs
	switch r := c.rng.IntN(100); {
	case r < 45: // create or overwrite a file
		name := path.Join(c.pick(simDirs), c.pick(simFiles))
		if st, err := m.Lstat(name); err == nil && !st.Mode().IsRegular() {
			return
		}
		data := c.newContent(n)
		if err := m.WriteFile(name, data, c.clock); err != nil {
			return // a parent is a file: fine, nothing happens
		}
		c.logf("%s: write %s (%d bytes)", n.name, name, len(data))
	case r < 60 && len(files) > 0: // delete a file
		name := c.pick(files)
		m.UserDo(func() error { return m.Remove(name) })
		c.logf("%s: delete %s", n.name, name)
	case r < 72 && len(files) > 0: // rename a file
		from := c.pick(files)
		to := path.Join(c.pick(simDirs), c.pick(simFiles)+".r")
		if _, err := m.Lstat(to); err == nil {
			return
		}
		m.UserDo(func() error {
			if d := path.Dir(to); d != "." {
				if err := m.MkdirAll(d, 0o755); err != nil {
					return err
				}
			}
			return m.Rename(from, to)
		})
		c.logf("%s: rename %s -> %s", n.name, from, to)
	case r < 78: // mkdir
		d := c.pick(simDirs)
		if d == "" {
			d = "e"
		}
		m.UserDo(func() error { return m.MkdirAll(d, 0o755) })
		c.logf("%s: mkdir %s", n.name, d)
	case r < 84 && len(dirs) > 0: // remove a whole directory tree
		d := c.pick(dirs)
		m.UserDo(func() error {
			for name := range m.Snapshot(brand.ReservedDir) {
				if strings.HasPrefix(name, d+"/") && !engine.IsConflictName(name) {
					if st, err := m.Lstat(name); err == nil && !st.IsDir() {
						m.Remove(name)
					}
				}
			}
			removeEmptyDirs(m, d)
			return nil
		})
		c.logf("%s: rm -r %s", n.name, d)
	case r < 89: // symlink
		name := path.Join(c.pick(simDirs), "link")
		if _, err := m.Lstat(name); err == nil {
			return
		}
		c.counter++
		target := fmt.Sprintf("target-%d", c.counter)
		m.UserDo(func() error {
			if d := path.Dir(name); d != "." {
				if err := m.MkdirAll(d, 0o755); err != nil {
					return err
				}
			}
			return m.Symlink(target, name)
		})
		c.logf("%s: symlink %s -> %s", n.name, name, target)
	case r < 92 && len(links) > 0:
		name := c.pick(links)
		m.UserDo(func() error { return m.Remove(name) })
		c.logf("%s: delete symlink %s", n.name, name)
	case r < 100 && len(files) > 0: // chmod
		name := c.pick(files)
		mode := fs.FileMode(0o644)
		if c.rng.IntN(2) == 0 {
			mode = 0o755
		}
		c.clock = c.clock.Add(time.Second)
		m.UserDo(func() error {
			if err := m.Chmod(name, mode); err != nil {
				return err
			}
			return m.Chtimes(name, c.clock)
		})
		c.logf("%s: chmod %s %o", n.name, name, mode)
	}
}

// removeEmptyDirs removes d and its subdirectories if they contain only
// directories (conflict copies and other files are left in place).
func removeEmptyDirs(m *fsys.MemFS, d string) {
	entries, err := m.ReadDir(d)
	if err != nil {
		return
	}
	for _, e := range entries {
		if e.IsDir() {
			removeEmptyDirs(m, d+"/"+e.Name())
		}
	}
	m.Remove(d) // fails if not empty, which is fine
}

// ---------------------------------------------------------------- scenario

func (c *Cluster) watchStep() {
	if c.Watch == "" {
		return
	}
	if c.watchLast == nil {
		c.watchLast = map[int]string{}
	}
	for _, n := range c.trusted() {
		fi, _ := n.db.Local(c.Watch)
		cur := "<none>"
		if fi != nil {
			cur = fmt.Sprintf("del=%v size=%d mtime=%d by=%s ver=%v", fi.Deleted, fi.Size, fi.ModifiedNs, identity.ShortString(fi.ModifiedBy), fi.Version)
		}
		if c.watchLast[n.idx] != cur {
			c.watchLast[n.idx] = cur
			c.logf("    WATCH %s %s: %s", n.name, c.Watch, cur)
		}
	}
}

// Run executes a random scenario and then heals everything.
func (c *Cluster) Run(steps int) error {
	defer c.watchStep()
	for i := 0; i < steps; i++ {
		c.watchStep()
		c.clock = c.clock.Add(time.Duration(200+c.rng.IntN(2800)) * time.Millisecond)
		n := c.nodes[c.rng.IntN(len(c.nodes))]
		switch r := c.rng.IntN(100); {
		case r < 35:
			if !n.untrusted {
				c.userOp(n)
			}
		case r < 50:
			st, err := n.scan()
			if err != nil {
				return fmt.Errorf("%s scan: %w", n.name, err)
			}
			c.logf("%s: scan %+v", n.name, st)
		case r < 68:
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
			st, crashed, err := n.pull(crashAfter)
			if err != nil && !errors.Is(err, engine.ErrRootMissing) {
				return fmt.Errorf("%s pull: %w", n.name, err)
			}
			if crashed {
				c.logf("%s: CRASH during pull (after %d fs ops)", n.name, crashAfter)
				if err := c.restart(n); err != nil {
					return err
				}
			} else {
				c.logf("%s: pull %+v", n.name, st)
			}
		case r < 93:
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
			if err := c.restart(n); err != nil {
				return err
			}
		default:
			// time passes
		}
	}
	return c.heal()
}

func (c *Cluster) heal() error {
	c.logf("=== heal ===")
	for _, l := range c.links {
		c.connect(l)
	}
	quiet := 0
	for round := 0; round < 80; round++ {
		c.clock = c.clock.Add(time.Second)
		activity := 0
		for _, n := range c.nodes {
			st, err := n.scan()
			if err != nil {
				return fmt.Errorf("%s scan: %w", n.name, err)
			}
			activity += st.Changed + st.Deleted + st.Busy
		}
		k, err := c.deliverAll()
		if err != nil {
			return err
		}
		activity += k
		for _, n := range c.nodes {
			st, _, err := n.pull(0)
			if err != nil {
				return fmt.Errorf("%s pull: %w", n.name, err)
			}
			activity += st.Applied + st.Deferred + st.Failed
		}
		k, err = c.deliverAll()
		if err != nil {
			return err
		}
		activity += k
		if activity == 0 {
			quiet++
			if quiet >= 2 {
				return nil
			}
		} else {
			quiet = 0
		}
	}
	return errors.New("no quiescence after 80 healing rounds")
}

// ---------------------------------------------------------------- checks

type liveEntry struct {
	kind    string
	content string
	mode    fs.FileMode
}

func (n *Node) live() map[string]liveEntry {
	out := map[string]liveEntry{}
	for name, e := range n.mfs.Snapshot(brand.ReservedDir) {
		switch {
		case e.Dir:
			out[name] = liveEntry{kind: "dir"}
		case e.Symlink:
			out[name] = liveEntry{kind: "link", content: e.Target}
		default:
			out[name] = liveEntry{kind: "file", content: string(e.Data), mode: e.Mode.Perm()}
		}
	}
	return out
}

// Check verifies the invariants after healing.
func (c *Cluster) Check() error {
	var problems []string
	add := func(format string, args ...any) { problems = append(problems, fmt.Sprintf(format, args...)) }

	ref := c.nodes[0].live()
	if c.mode != NoVault {
		c.checkVault(add)
		for _, n := range c.trusted() {
			if want := c.injected[n.idx]; n.tampered != want {
				add("%s detected %d tamperings, %d were made", n.name, n.tampered, want)
			}
		}
	}
	for _, n := range c.trusted() {
		for _, v := range n.gfs.Violations() {
			add("%s: unsafe filesystem operation: %s", n.name, v)
		}
		tree := n.live()
		for name, e := range tree {
			if e.kind == "file" && !c.contents[e.content] {
				add("%s: %s has content never written by a user (%q...)", n.name, name, truncate(e.content))
			}
		}
		if n != c.nodes[0] {
			for name, e := range ref {
				if o, ok := tree[name]; !ok {
					add("%s lacks %s (present on %s)", n.name, name, c.nodes[0].name)
				} else if o.kind != e.kind || o.content != e.content {
					add("%s: %s differs from %s", n.name, name, c.nodes[0].name)
				} else if o.kind == "file" && o.mode != e.mode {
					add("%s: %s mode %o differs from %s (%o)", n.name, name, o.mode, c.nodes[0].name, e.mode)
				}
			}
			for name := range tree {
				if _, ok := ref[name]; !ok {
					add("%s has extra %s", n.name, name)
				}
			}
		}
		// A twin that one device alone changed has no conflict copy: every
		// other version of it is what these changes were made from. Past
		// the number of states an entry lists, an earlier one may come
		// back as a conflict.
		for name := range tree {
			origin, isCopy := engine.ConflictOrigin(name)
			if by := c.changed[origin]; isCopy && c.twins[origin] && len(by) <= 1 {
				few := true
				for _, k := range by {
					few = k < engine.MaxAncestors
				}
				if few {
					add("%s: conflict copy %s of a twin changed by %d device", n.name, name, len(by))
				}
			}
		}
		for _, cname := range n.conflicts {
			for _, o := range c.trusted() {
				if _, err := o.mfs.Lstat(cname); err != nil {
					add("conflict copy %s (made by %s) missing on %s", cname, n.name, o.name)
				}
			}
		}
		needs, err := n.db.Needs()
		if err != nil {
			return err
		}
		if len(needs) > 0 {
			add("%s still needs %d items, first %s", n.name, len(needs), needs[0].Name)
		}
		st, err := n.eng.Status()
		if err != nil {
			return err
		}
		if st.State == engine.StateError || len(st.Errors) > 0 {
			add("%s: folder state %s, errors %v", n.name, st.State, st.Errors)
		}
	}
	if len(problems) > 0 {
		slices.Sort(problems)
		if len(problems) > 20 {
			problems = append(problems[:20], fmt.Sprintf("... and %d more", len(problems)-20))
		}
		return errors.New(strings.Join(problems, "\n"))
	}
	return nil
}

func truncate(s string) string {
	if len(s) > 40 {
		return s[:40]
	}
	return s
}

// Trace returns the operation log, for debugging a failing seed.
func (c *Cluster) Trace() []string { return c.trace }

// Close releases the databases.
func (c *Cluster) Close() {
	for _, n := range c.nodes {
		if n.db != nil {
			n.db.Close()
		}
		if n.store != nil {
			n.store.Close()
		}
	}
}

// Summary describes what a scenario did.
func (c *Cluster) Summary() string {
	ops := map[string]int{}
	for _, line := range c.trace {
		f := strings.Fields(line)
		if len(f) >= 3 {
			ops[strings.TrimSuffix(f[2], ":")]++
		}
		if strings.Contains(line, "CRASH") {
			ops["CRASH"]++
		}
		if strings.Contains(line, "conflict copy") {
			ops["conflict"]++
		}
	}
	files := 0
	for _, e := range c.nodes[0].live() {
		if e.kind == "file" {
			files++
		}
	}
	out := fmt.Sprintf("trace lines %d, live files %d, contents %d, ops %v", len(c.trace), files, len(c.contents), ops)
	if c.mode != NoVault {
		attacks, detected := c.Attacks()
		out += fmt.Sprintf(", vault %s: %d attacks, %d detected", c.mode, attacks, detected)
	}
	return out
}

// Attacks returns the tamperings the malicious node injected towards
// trusted devices, and those the trusted devices reported.
func (c *Cluster) Attacks() (injected, detected int) {
	for _, n := range c.trusted() {
		injected += c.injected[n.idx]
		detected += n.tampered
	}
	return injected, detected
}
