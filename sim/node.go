package sim

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"time"

	"hlekkr/core/engine"
	"hlekkr/core/fsys"
	"hlekkr/core/identity"
	"hlekkr/core/index"
	"hlekkr/core/model"
	"hlekkr/core/vault"
)

// Node is one simulated device.
type Node struct {
	c    *Cluster
	idx  int
	name string
	id   identity.DeviceID

	// The machine: its disk, what watches over it and what stands between it
	// and the engine, the error of its clock.
	mfs  *fsys.MemFS
	gfs  *GuardFS
	disk *diskFS
	// refused are the files whose content its disk has not taken.
	refused map[string]bool
	skew    time.Duration
	// plain storage keeps no permissions, folds one makes no difference
	// between upper and lower case.
	plain, folds bool
	// unplugged is the disk of the folder while it is away: mfs is then the
	// bare directory it is mounted on.
	unplugged *fsys.MemFS

	// Its daemon. A device away has left the folder, and works on its files
	// on its own.
	settings
	away   bool
	dbPath string
	db     *index.DB
	eng    *engine.Folder
	model  *model.Model
	task   *task
	later  []func() // what the model left to do on its own (async)
	// acts counts what its user did.
	acts int
	// news counts the messages it received, seen those that a whole scan or
	// pull came after.
	news, seen int
	// indexes counts the indexes it had: each has its own identity.
	indexes int

	// An untrusted node keeps a vault instead of a folder (vault.go).
	untrusted bool
	store     *vault.Store
	vf        *vault.Folder

	// What it had some day (settings.go): an index, with what that one had
	// known (past), or all of it. wentBack: it was put back to a snapshot.
	oldIndex    []byte
	oldPast     map[string][]string
	oldSnapshot *snapshot
	wentBack    bool

	// custody holds the contents that are on its disk and that its user did
	// not remove there, with the names they had; private and kept, those that
	// its user replaced and wrote where the settings keep it from the others;
	// unseen, those he removed there, until a scan sees it: by then the
	// settings may have changed (contents.go).
	custody, private, kept, unseen map[string]string
	// emptied are the names that its user emptied, or found empty and gave to
	// a directory or a link, until a scan finds something there again.
	emptied map[string]bool
	// past holds the contents that each name had in its index, one after the
	// other, empty when there was no file.
	past map[string][]string
	// modes are the names of the files whose permissions its index has known,
	// given those that its user gave others, which the index does not say.
	modes, given map[string]bool
	// renamed are the names that its user changed for others that differ only
	// by case (settleCase).
	renamed map[string]bool
	// conflicts are the copies it made.
	conflicts []string
	// tampered counts the tampering this trusted device detected.
	tampered int
	keyed
}

// addNode adds a machine to the group. Its disk is empty, its daemon does not
// run yet.
func (c *Cluster) addNode(name string) *Node {
	n := &Node{
		c: c, idx: len(c.nodes), name: name,
		id:      identity.ComputeID(fmt.Appendf(nil, "sim-%d-%s", c.seed, name), nil),
		dbPath:  filepath.Join(c.dir, name+".db"),
		custody: map[string]string{}, private: map[string]string{}, kept: map[string]string{},
		unseen: map[string]string{}, emptied: map[string]bool{}, past: map[string][]string{},
		modes: map[string]bool{}, given: map[string]bool{},
		renamed: map[string]bool{}, refused: map[string]bool{},
	}
	n.mfs = fsys.NewMemFS(name, n.now)
	n.gfs = &GuardFS{FS: n.mfs, touched: n.touched}
	c.nodes = append(c.nodes, n)
	return n
}

func (n *Node) now() time.Time { return n.c.now().Add(n.skew) }

func (n *Node) folderConfig() engine.Config {
	cfg := engine.Config{
		ID:                  "shared",
		Label:               "Shared",
		Type:                n.kind,
		Ignores:             slices.Clone(n.patterns),
		SyncPermissions:     !n.plain,
		MassDeleteMax:       1 << 30, // the guard would only stall the others
		MassDeleteRatio:     2,
		MaxBlockParallelism: 1, // blocks are asked from the scenario's goroutine
	}
	if n.c.traits.Has(Guard) {
		cfg.MassDeleteMax = 1
	}
	return cfg
}

// start runs the daemon of a device.
func (n *Node) start() error {
	n.disk = &diskFS{FS: n.gfs, n: n}
	hooks := model.Hooks{Async: n.async}
	if n.untrusted {
		n.disk.FS = n.mfs // it has nothing of a user
	} else {
		hooks.Keyring, hooks.KeysFor, hooks.FolderKeys = n.keyring, n.keysFor, n.receiveKeys
		hooks.Event = func(e model.Event) {
			if e.Type == "vault-tampered" {
				n.tampered += e.Count // one event for the checks failed in one message
				n.c.logf("%s: tampering detected: %s", n.name, e.Message)
			}
		}
	}
	n.model = model.New(n.id, n.name, n.now, hooks, nil)
	for _, o := range n.c.nodes {
		if o != n && n.knows(o) {
			trust := model.Trusted
			if o.untrusted {
				trust = model.Untrusted
			}
			n.model.SetDevice(model.Device{ID: o.id, Name: o.name, Trust: trust})
		}
	}
	if n.away {
		return nil
	}
	return n.openFolder()
}

// async does what the model of n leaves for later, once nothing is under way
// any more: in the daemon, it may wait for the end of the scan or of the pull.
func (n *Node) async(fn func()) {
	if n.task != nil {
		n.later = append(n.later, fn)
		return
	}
	fn()
}

// sharing lists the devices that n shares the folder with.
func (n *Node) sharing() []identity.DeviceID {
	var out []identity.DeviceID
	for _, o := range n.c.nodes {
		if o != n && n.knows(o) && !n.unshared[o.idx] {
			out = append(out, o.id)
		}
	}
	return out
}

// openFolder starts the folder, as the daemon does (openFolder of core/node).
func (n *Node) openFolder() error {
	if n.untrusted {
		return n.openVault()
	}
	var err error
	if n.db, err = n.openIndex(); err != nil {
		return err
	}
	cfg := n.folderConfig()
	n.eng = engine.New(cfg, n.disk, n.db, n.id, n.now, func(e engine.Event) {
		switch e.Type {
		case engine.EventConflict:
			n.conflicts = append(n.conflicts, e.Name)
			n.c.logf("%s: conflict copy %s", n.name, e.Name)
		case engine.EventFileError:
			n.c.logf("%s: file error %s: %s", n.name, e.Name, e.Message)
		}
		n.model.EngineEvent(e)
	})
	if err := n.insist(n.eng.Init); err != nil && !n.c.tolerated(err, n.c.calm) {
		return err
	}
	n.eng.SetSourceFilter(n.model.SourceFilter("shared"))
	n.eng.SetIndexPending(func() bool { return n.model.IndexPending("shared") })
	n.model.AddFolder(model.FolderSpec{Engine: cfg, Held: n.held, Limit: n.limit, Devices: n.sharing()}, n.eng)
	if err := n.eng.CleanReserved(); err != nil && !n.c.tolerated(err, n.c.calm) {
		return err
	}
	return nil
}

// insist opens the folder again when the disk has failed meanwhile.
func (n *Node) insist(open func() error) error {
	err := open()
	for try := 0; try < 20 && err != nil && n.unplugged == nil && n.c.traits.Has(Faults); try++ {
		err = open()
	}
	return err
}

// openIndex opens the index of a device.
func (n *Node) openIndex() (*index.DB, error) {
	opts := index.Options{Synchronous: "OFF", Now: n.now}
	_, missing := os.Stat(n.dbPath)
	db, err := index.Open(n.dbPath, opts)
	if err != nil || !errors.Is(missing, fs.ErrNotExist) {
		return db, err
	}
	if err := errors.Join(db.Close(), n.nameIndex()); err != nil {
		return nil, err
	}
	return index.Open(n.dbPath, opts)
}

// nameIndex gives a new index an identity that comes from the scenario. It
// is random otherwise, and the version counters are named after it: a seed
// would not give the same scenario twice.
func (n *Node) nameIndex() error {
	n.indexes++
	id := sha256.Sum256(fmt.Appendf(nil, "seed %d index %d of %s", n.c.seed, n.indexes, n.name))
	db, err := sql.Open("sqlite3", "file:"+n.dbPath)
	if err != nil {
		return err
	}
	_, err = db.Exec(`UPDATE meta SET value = ? WHERE key = 'index_id'`, id[:8])
	return errors.Join(err, db.Close())
}

// closeFolder stops the folder: what was under way is cancelled first.
func (n *Node) closeFolder() error {
	if n.task != nil {
		n.task.cancel()
		if err := n.c.endTask(n); err != nil {
			return err
		}
	}
	n.model.RemoveFolder("shared")
	n.close()
	return nil
}

// close closes the databases.
func (n *Node) close() {
	if n.db != nil {
		n.db.Close()
	}
	if n.store != nil {
		n.store.Close()
	}
}

// touched is told that the engine is about to change what is at a name. It
// says why it must not, "" if it may.
func (n *Node) touched(name string) string {
	t := n.c.running
	if t == nil || t.n != n || n.untrusted || reserved(name) {
		return ""
	}
	if t.cutAt > 0 {
		if t.cutAt--; t.cutAt == 0 {
			panic(fsys.ErrCrash)
		}
	}
	switch {
	case t.what == "scan":
		return "a scan changes nothing on the disk"
	case n.kind == engine.SendOnly:
		return "the folder only sends"
	case n.excluded(name):
		return "it is excluded"
	}
	return ""
}

// pull runs a pull, of the folder or of the vault.
func (n *Node) pull(ctx context.Context) (engine.PullStats, error) {
	if n.untrusted {
		st, err := n.vf.Pull(ctx, n.model)
		return engine.PullStats{Applied: st.Applied, Deferred: st.Deferred, Failed: st.Failed, Held: st.Held}, err
	}
	st, err := n.eng.Pull(ctx, n.model)
	n.model.CheckPurges("shared")
	return st, err
}

// cut takes a device off the network and returns the links that were up.
func (c *Cluster) cut(n *Node) []*link {
	var up []*link
	for _, l := range c.links {
		if (l.a == n.idx || l.b == n.idx) && l.up {
			up = append(up, l)
			c.disconnect(l)
		}
	}
	return up
}

// crash stops the machine of n at once and starts it again: what was under
// way never ends, and the disk loses what it had not received.
func (c *Cluster) crash(n *Node) error {
	up := c.cut(n)
	n.abandon()
	if n.unplugged == nil {
		c.fail(n)
	}
	n.close()
	return c.restart(n, up)
}

// restart runs the daemon of n again, with the connections it had.
func (c *Cluster) restart(n *Node, up []*link) error {
	if err := n.start(); err != nil {
		return err
	}
	for _, l := range up {
		c.connect(l)
	}
	return nil
}
