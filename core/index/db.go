package index

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"sync"

	_ "github.com/ncruces/go-sqlite3/driver"
	"google.golang.org/protobuf/proto"

	"hlekkr/core/identity"
	"hlekkr/core/protocol/pb"
)

// BlockSize is the fixed block size (SPEC.md §7).
const BlockSize = 1 << 20

const schemaVersion = 1

const schema = `
CREATE TABLE IF NOT EXISTS meta (key TEXT PRIMARY KEY, value BLOB NOT NULL);
CREATE TABLE IF NOT EXISTS local (
	name TEXT PRIMARY KEY,
	sequence INTEGER NOT NULL UNIQUE,
	fi BLOB NOT NULL,
	ctime INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE IF NOT EXISTS remote (
	device BLOB NOT NULL,
	name TEXT NOT NULL,
	fi BLOB NOT NULL,
	PRIMARY KEY (device, name)
);
CREATE INDEX IF NOT EXISTS remote_name ON remote(name);
CREATE TABLE IF NOT EXISTS remote_state (
	device BLOB PRIMARY KEY,
	index_id BLOB NOT NULL,
	max_sequence INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS blockmap (
	hash BLOB NOT NULL,
	name TEXT NOT NULL,
	idx INTEGER NOT NULL,
	PRIMARY KEY (hash, name, idx)
);
CREATE INDEX IF NOT EXISTS blockmap_name ON blockmap(name);
CREATE TABLE IF NOT EXISTS dirty (name TEXT PRIMARY KEY);
CREATE TABLE IF NOT EXISTS need (
	name TEXT PRIMARY KEY,
	deletion INTEGER NOT NULL,
	bytes INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS sealed (
	device BLOB NOT NULL,
	name TEXT NOT NULL,
	key_id BLOB NOT NULL,
	version BLOB NOT NULL,
	blocks BLOB NOT NULL,
	PRIMARY KEY (device, name)
);
CREATE TABLE IF NOT EXISTS sealed_floor (
	device BLOB NOT NULL,
	name TEXT NOT NULL,
	version BLOB NOT NULL,
	PRIMARY KEY (device, name)
);
CREATE TABLE IF NOT EXISTS vault_blocks (
	key_id BLOB NOT NULL,
	hash BLOB NOT NULL,
	id BLOB NOT NULL,
	PRIMARY KEY (key_id, hash)
);
CREATE INDEX IF NOT EXISTS vault_blocks_id ON vault_blocks(id);
`

// Options tune durability. The daemon uses the defaults; the simulator
// trades durability of the database for speed (process crashes only).
type Options struct {
	// Synchronous is the SQLite synchronous pragma: FULL (default), NORMAL
	// or OFF.
	Synchronous string
}

// DB is the index of one folder.
type DB struct {
	db      *sql.DB
	mu      sync.Mutex // serializes write transactions and protects seq
	indexID []byte
	seq     uint64
}

// Open opens or creates the database at path.
func Open(path string, opts Options) (*DB, error) {
	sync := opts.Synchronous
	if sync == "" {
		sync = "FULL"
	}
	q := url.Values{}
	q.Add("_pragma", "journal_mode(WAL)")
	q.Add("_pragma", "synchronous("+sync+")")
	q.Add("_pragma", "busy_timeout(10000)")
	q.Add("_pragma", "foreign_keys(ON)")
	sqldb, err := sql.Open("sqlite3", "file:"+path+"?"+q.Encode())
	if err != nil {
		return nil, err
	}
	// One connection: every access is serialized, which keeps the sequence
	// counter and the need bookkeeping consistent without extra locking.
	sqldb.SetMaxOpenConns(1)
	if _, err := sqldb.Exec(schema); err != nil {
		sqldb.Close()
		return nil, fmt.Errorf("index schema: %w", err)
	}
	d := &DB{db: sqldb}
	if err := d.addColumns(); err != nil {
		sqldb.Close()
		return nil, fmt.Errorf("index schema: %w", err)
	}
	if err := d.loadMeta(); err != nil {
		sqldb.Close()
		return nil, err
	}
	return d, nil
}

// addColumns gives a database made by an earlier version the columns added
// since. They are local and have a default: the schema version stays, and
// an earlier version still opens the database.
func (d *DB) addColumns() error {
	var n int
	if err := d.db.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('local') WHERE name='ctime'`).Scan(&n); err != nil {
		return err
	}
	if n > 0 {
		return nil
	}
	_, err := d.db.Exec(`ALTER TABLE local ADD COLUMN ctime INTEGER NOT NULL DEFAULT 0`)
	return err
}

func (d *DB) loadMeta() error {
	var v []byte
	err := d.db.QueryRow(`SELECT value FROM meta WHERE key='schema'`).Scan(&v)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		id := make([]byte, 8)
		if _, err := rand.Read(id); err != nil {
			return err
		}
		if _, err := d.db.Exec(`INSERT INTO meta(key,value) VALUES ('schema',?),('index_id',?)`,
			[]byte{schemaVersion}, id); err != nil {
			return err
		}
	case err != nil:
		return err
	case len(v) != 1 || v[0] != schemaVersion:
		return fmt.Errorf("index: unsupported schema version %v", v)
	}
	if err := d.db.QueryRow(`SELECT value FROM meta WHERE key='index_id'`).Scan(&d.indexID); err != nil {
		return err
	}
	var seq sql.NullInt64
	if err := d.db.QueryRow(`SELECT MAX(sequence) FROM local`).Scan(&seq); err != nil {
		return err
	}
	d.seq = uint64(seq.Int64)
	return nil
}

// Close closes the database.
func (d *DB) Close() error { return d.db.Close() }

// IndexID identifies this incarnation of the local index: peers that saw a
// different ID must resend everything.
func (d *DB) IndexID() []byte { return bytes.Clone(d.indexID) }

// Sequence returns the highest local sequence number.
func (d *DB) Sequence() uint64 {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.seq
}

func marshal(fi *pb.FileInfo) []byte {
	b, err := proto.MarshalOptions{Deterministic: true}.Marshal(fi)
	if err != nil {
		panic(fmt.Sprintf("index: marshal FileInfo: %v", err)) // only on programming errors
	}
	return b
}

func unmarshal(b []byte) (*pb.FileInfo, error) {
	fi := &pb.FileInfo{}
	if err := proto.Unmarshal(b, fi); err != nil {
		return nil, fmt.Errorf("index: corrupt entry: %w", err)
	}
	return fi, nil
}

// Local returns the local entry for name, or nil.
func (d *DB) Local(name string) (*pb.FileInfo, error) {
	var b []byte
	err := d.db.QueryRow(`SELECT fi FROM local WHERE name=?`, name).Scan(&b)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return unmarshal(b)
}

// LocalCtime returns the local entry for name, or nil, and the change time
// its file had when it was indexed (PutLocalCtime; 0: not known).
func (d *DB) LocalCtime(name string) (*pb.FileInfo, int64, error) {
	var b []byte
	var ctime int64
	err := d.db.QueryRow(`SELECT fi, ctime FROM local WHERE name=?`, name).Scan(&b, &ctime)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, 0, nil
	}
	if err != nil {
		return nil, 0, err
	}
	fi, err := unmarshal(b)
	return fi, ctime, err
}

// localPage is how many local entries an iteration reads at once: what it
// holds in memory, whatever the size of the index (docs/DECISIONS.md D65).
const localPage = 1000

// LocalEntry is a local entry and the change time its file had when it was
// indexed (0: not known).
type LocalEntry struct {
	Info  *pb.FileInfo
	Ctime int64
}

// LocalAfter returns up to limit local entries whose name is after the given
// one, in the order of the names (as bytes, the order of Go strings).
func (d *DB) LocalAfter(after string, limit int) ([]LocalEntry, error) {
	rows, err := d.db.Query(`SELECT fi, ctime FROM local WHERE name > ? ORDER BY name LIMIT ?`, after, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []LocalEntry
	for rows.Next() {
		var b []byte
		var e LocalEntry
		if err := rows.Scan(&b, &e.Ctime); err != nil {
			return nil, err
		}
		if e.Info, err = unmarshal(b); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// LocalAll calls fn for every local entry, ordered by name. The index is
// read a page at a time: an entry written meanwhile is met if its name comes
// after the page being read.
func (d *DB) LocalAll(fn func(*pb.FileInfo) error) error {
	return d.LocalAllCtime(func(fi *pb.FileInfo, _ int64) error { return fn(fi) })
}

// LocalAllCtime is LocalAll with the change time of each entry's file.
func (d *DB) LocalAllCtime(fn func(fi *pb.FileInfo, ctime int64) error) error {
	after := ""
	for {
		page, err := d.LocalAfter(after, localPage)
		if err != nil {
			return err
		}
		for _, e := range page {
			if err := fn(e.Info, e.Ctime); err != nil {
				return err
			}
		}
		if len(page) < localPage {
			return nil
		}
		after = page[len(page)-1].Info.Name
	}
}

// LocalSince returns up to limit local entries with sequence > seq, in
// sequence order.
func (d *DB) LocalSince(seq uint64, limit int) ([]*pb.FileInfo, error) {
	var out []*pb.FileInfo
	err := d.iterate(`SELECT fi FROM local WHERE sequence > ? ORDER BY sequence LIMIT ?`,
		[]any{int64(seq), limit}, func(fi *pb.FileInfo) error {
			out = append(out, fi)
			return nil
		})
	return out, err
}

func (d *DB) iterate(query string, args []any, fn func(*pb.FileInfo) error) error {
	rows, err := d.db.Query(query, args...)
	if err != nil {
		return err
	}
	var all []*pb.FileInfo
	for rows.Next() {
		var b []byte
		if err := rows.Scan(&b); err != nil {
			rows.Close()
			return err
		}
		fi, err := unmarshal(b)
		if err != nil {
			rows.Close()
			return err
		}
		all = append(all, fi)
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if err := rows.Err(); err != nil {
		return err
	}
	// Callbacks run after the rows are closed: with a single connection, a
	// callback touching the DB would otherwise deadlock.
	for _, fi := range all {
		if err := fn(fi); err != nil {
			return err
		}
	}
	return nil
}

// RemoteState returns what was received from dev: its index ID and the
// highest sequence number applied.
func (d *DB) RemoteState(dev identity.DeviceID) (indexID []byte, maxSeq uint64, err error) {
	var seq int64
	err = d.db.QueryRow(`SELECT index_id, max_sequence FROM remote_state WHERE device=?`, dev[:]).Scan(&indexID, &seq)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, 0, nil
	}
	return indexID, uint64(seq), err
}

// Remote returns the entry announced by dev for name, or nil.
func (d *DB) Remote(dev identity.DeviceID, name string) (*pb.FileInfo, error) {
	var b []byte
	err := d.db.QueryRow(`SELECT fi FROM remote WHERE device=? AND name=?`, dev[:], name).Scan(&b)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return unmarshal(b)
}

// RemoteEntry is one device's entry for a file.
type RemoteEntry struct {
	Device identity.DeviceID
	File   *pb.FileInfo
}

// LocalRemotes is a local entry with every remote entry of the same name.
type LocalRemotes struct {
	Local   *pb.FileInfo
	Remotes []RemoteEntry
}

// LocalPage returns up to limit local entries with a name after `after`, in
// name order, each with the remote entries of the same name. Deleted local
// entries are included: the caller filters.
func (d *DB) LocalPage(after string, limit int) ([]LocalRemotes, error) {
	rows, err := d.db.Query(`SELECT l.name, l.fi, r.device, r.fi
		FROM (SELECT name, fi FROM local WHERE name > ? ORDER BY name LIMIT ?) l
		LEFT JOIN remote r ON r.name = l.name
		ORDER BY l.name, r.device`, after, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []LocalRemotes
	last := ""
	for rows.Next() {
		var name string
		var lb, dev, rb []byte
		if err := rows.Scan(&name, &lb, &dev, &rb); err != nil {
			return nil, err
		}
		if len(out) == 0 || name != last {
			fi, err := unmarshal(lb)
			if err != nil {
				return nil, err
			}
			out = append(out, LocalRemotes{Local: fi})
			last = name
		}
		if dev == nil {
			continue
		}
		id, err := identity.DeviceIDFromBytes(dev)
		if err != nil {
			return nil, err
		}
		fi, err := unmarshal(rb)
		if err != nil {
			return nil, err
		}
		e := &out[len(out)-1]
		e.Remotes = append(e.Remotes, RemoteEntry{Device: id, File: fi})
	}
	return out, rows.Err()
}

// Remotes returns every remote entry for name, ordered by device.
func (d *DB) Remotes(name string) ([]RemoteEntry, error) {
	return scanRemotes(d.db.Query(`SELECT device, fi FROM remote WHERE name=? ORDER BY device`, name))
}

// Remotes reads the remote entries for name inside the transaction.
func (t *Tx) Remotes(name string) ([]RemoteEntry, error) {
	return scanRemotes(t.tx.Query(`SELECT device, fi FROM remote WHERE name=? ORDER BY device`, name))
}

func scanRemotes(rows *sql.Rows, err error) ([]RemoteEntry, error) {
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []RemoteEntry
	for rows.Next() {
		var dev, b []byte
		if err := rows.Scan(&dev, &b); err != nil {
			return nil, err
		}
		id, err := identity.DeviceIDFromBytes(dev)
		if err != nil {
			return nil, err
		}
		fi, err := unmarshal(b)
		if err != nil {
			return nil, err
		}
		out = append(out, RemoteEntry{Device: id, File: fi})
	}
	return out, rows.Err()
}

// NeededEntry is a needed name with its local entry (nil if none) and the
// remote entries of the devices asked for.
type NeededEntry struct {
	Name    string
	Local   *pb.FileInfo
	Remotes []RemoteEntry
}

// NeededFrom returns, in one query, the needed names for which one of
// devices has an entry, with these entries.
func (d *DB) NeededFrom(devices []identity.DeviceID) ([]NeededEntry, error) {
	if len(devices) == 0 {
		return nil, nil
	}
	args := make([]any, len(devices))
	for i, dev := range devices {
		args[i] = dev[:]
	}
	q := `SELECT n.name, l.fi, r.device, r.fi FROM need n
		JOIN remote r ON r.name = n.name
		LEFT JOIN local l ON l.name = n.name
		WHERE r.device IN (?` + strings.Repeat(",?", len(devices)-1) + `)
		ORDER BY n.name, r.device`
	rows, err := d.db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []NeededEntry
	for rows.Next() {
		var name string
		var lb, dev, rb []byte
		if err := rows.Scan(&name, &lb, &dev, &rb); err != nil {
			return nil, err
		}
		if len(out) == 0 || out[len(out)-1].Name != name {
			e := NeededEntry{Name: name}
			if lb != nil {
				if e.Local, err = unmarshal(lb); err != nil {
					return nil, err
				}
			}
			out = append(out, e)
		}
		id, err := identity.DeviceIDFromBytes(dev)
		if err != nil {
			return nil, err
		}
		fi, err := unmarshal(rb)
		if err != nil {
			return nil, err
		}
		last := &out[len(out)-1]
		last.Remotes = append(last.Remotes, RemoteEntry{Device: id, File: fi})
	}
	return out, rows.Err()
}

// RemoteDevices lists devices with a stored remote state.
func (d *DB) RemoteDevices() ([]identity.DeviceID, error) {
	rows, err := d.db.Query(`SELECT device FROM remote_state ORDER BY device`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []identity.DeviceID
	for rows.Next() {
		var b []byte
		if err := rows.Scan(&b); err != nil {
			return nil, err
		}
		id, err := identity.DeviceIDFromBytes(b)
		if err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// RemoteCount returns how many entries dev announced (including deleted).
func (d *DB) RemoteCount(dev identity.DeviceID) (int, error) {
	var n int
	err := d.db.QueryRow(`SELECT COUNT(*) FROM remote WHERE device=?`, dev[:]).Scan(&n)
	return n, err
}

// BlockLocation is a local copy of a block.
type BlockLocation struct {
	Name  string
	Index int
}

// BlockLocations lists local files containing a block with this hash.
func (d *DB) BlockLocations(hash []byte) ([]BlockLocation, error) {
	rows, err := d.db.Query(`SELECT name, idx FROM blockmap WHERE hash=? LIMIT 8`, hash)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []BlockLocation
	for rows.Next() {
		var l BlockLocation
		if err := rows.Scan(&l.Name, &l.Index); err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	return out, rows.Err()
}

// Need is a name the engine decided requires action.
type Need struct {
	Name     string
	Deletion bool
	Bytes    int64
}

// Needs lists the names requiring action, ordered by name.
func (d *DB) Needs() ([]Need, error) {
	rows, err := d.db.Query(`SELECT name, deletion, bytes FROM need ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Need
	for rows.Next() {
		var n Need
		if err := rows.Scan(&n.Name, &n.Deletion, &n.Bytes); err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

// NeedTotals counts the needed items without listing them.
func (d *DB) NeedTotals() (files, deletions int, bytes int64, err error) {
	rows, err := d.db.Query(`SELECT deletion, COUNT(*), COALESCE(SUM(bytes), 0) FROM need GROUP BY deletion`)
	if err != nil {
		return 0, 0, 0, err
	}
	defer rows.Close()
	for rows.Next() {
		var del bool
		var n int
		var b int64
		if err := rows.Scan(&del, &n, &b); err != nil {
			return 0, 0, 0, err
		}
		if del {
			deletions = n
		} else {
			files, bytes = n, b
		}
	}
	return files, deletions, bytes, rows.Err()
}

// HasNeeds reports whether anything is needed.
func (d *DB) HasNeeds() (bool, error) {
	var has bool
	err := d.db.QueryRow(`SELECT EXISTS(SELECT 1 FROM need)`).Scan(&has)
	return has, err
}

// DirtyNames returns names whose need status must be recomputed.
func (d *DB) DirtyNames(limit int) ([]string, error) {
	rows, err := d.db.Query(`SELECT name FROM dirty LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

// Counts summarizes the local index.
type Counts struct {
	Files, Directories, Symlinks, Deleted int
	Bytes                                 int64
}

// LocalCounts computes a summary of the local index.
func (d *DB) LocalCounts() (Counts, error) {
	var c Counts
	err := d.LocalAll(func(fi *pb.FileInfo) error {
		switch {
		case fi.Deleted:
			c.Deleted++
		case fi.Type == pb.FileType_DIRECTORY:
			c.Directories++
		case fi.Type == pb.FileType_SYMLINK:
			c.Symlinks++
		default:
			c.Files++
			c.Bytes += fi.Size
		}
		return nil
	})
	return c, err
}

// Tx is a write transaction.
type Tx struct {
	d   *DB
	tx  *sql.Tx
	seq uint64
}

// Update runs fn in a write transaction. The local sequence counter only
// advances if the transaction commits.
func (d *DB) Update(fn func(*Tx) error) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	sqltx, err := d.db.BeginTx(context.Background(), nil)
	if err != nil {
		return err
	}
	committed := false
	defer func() {
		if !committed {
			sqltx.Rollback() // also on panic (simulated crash)
		}
	}()
	tx := &Tx{d: d, tx: sqltx, seq: d.seq}
	if err := fn(tx); err != nil {
		return err
	}
	if err := sqltx.Commit(); err != nil {
		return err
	}
	committed = true
	d.seq = tx.seq
	return nil
}

func (t *Tx) markDirty(name string) error {
	_, err := t.tx.Exec(`INSERT OR IGNORE INTO dirty(name) VALUES (?)`, name)
	return err
}

// Local reads a local entry inside the transaction.
func (t *Tx) Local(name string) (*pb.FileInfo, error) {
	var b []byte
	err := t.tx.QueryRow(`SELECT fi FROM local WHERE name=?`, name).Scan(&b)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return unmarshal(b)
}

// PutLocal stores a local entry, assigning it the next sequence number
// (written into fi.Sequence).
func (t *Tx) PutLocal(fi *pb.FileInfo) error { return t.PutLocalCtime(fi, 0) }

// PutLocalCtime is PutLocal for an entry whose file was seen with this
// change time (fsys.ChangeTime; 0: not known). It stays on this device: a
// scan reads a file of unchanged size and date again when it has moved.
func (t *Tx) PutLocalCtime(fi *pb.FileInfo, ctime int64) error {
	t.seq++
	fi.Sequence = t.seq
	if _, err := t.tx.Exec(`INSERT INTO local(name, sequence, fi, ctime) VALUES (?,?,?,?)
		ON CONFLICT(name) DO UPDATE SET sequence=excluded.sequence, fi=excluded.fi, ctime=excluded.ctime`,
		fi.Name, int64(fi.Sequence), marshal(fi), ctime); err != nil {
		return err
	}
	if _, err := t.tx.Exec(`DELETE FROM blockmap WHERE name=?`, fi.Name); err != nil {
		return err
	}
	if !fi.Deleted && fi.Type == pb.FileType_FILE && !fi.Invalid {
		for i, b := range fi.Blocks {
			if _, err := t.tx.Exec(`INSERT OR IGNORE INTO blockmap(hash, name, idx) VALUES (?,?,?)`,
				b.Hash, fi.Name, i); err != nil {
				return err
			}
		}
	}
	return t.markDirty(fi.Name)
}

// SetCtime records the change time of the file of an entry that is
// otherwise unchanged: nothing is announced, no need is computed again.
func (t *Tx) SetCtime(name string, ctime int64) error {
	_, err := t.tx.Exec(`UPDATE local SET ctime=? WHERE name=?`, ctime, name)
	return err
}

// RemoveLocalBlocks drops the block locations of a local file whose content
// on disk no longer matches the index (it must not be used as a source).
func (t *Tx) RemoveLocalBlocks(name string) error {
	_, err := t.tx.Exec(`DELETE FROM blockmap WHERE name=?`, name)
	return err
}

// PutRemote stores entries announced by dev, and records the highest
// sequence applied. If indexID differs from the stored one, every entry of
// dev is dropped first (the device reset its index).
func (t *Tx) PutRemote(dev identity.DeviceID, indexID []byte, files []*pb.FileInfo) error {
	var storedID []byte
	var maxSeq int64
	err := t.tx.QueryRow(`SELECT index_id, max_sequence FROM remote_state WHERE device=?`, dev[:]).Scan(&storedID, &maxSeq)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if err == nil && !bytes.Equal(storedID, indexID) {
		if err := t.ResetRemote(dev); err != nil {
			return err
		}
		maxSeq = 0
	}
	for _, fi := range files {
		if _, err := t.tx.Exec(`INSERT INTO remote(device, name, fi) VALUES (?,?,?)
			ON CONFLICT(device, name) DO UPDATE SET fi=excluded.fi`, dev[:], fi.Name, marshal(fi)); err != nil {
			return err
		}
		if err := t.markDirty(fi.Name); err != nil {
			return err
		}
		maxSeq = max(maxSeq, int64(fi.Sequence))
	}
	_, err = t.tx.Exec(`INSERT INTO remote_state(device, index_id, max_sequence) VALUES (?,?,?)
		ON CONFLICT(device) DO UPDATE SET index_id=excluded.index_id, max_sequence=excluded.max_sequence`,
		dev[:], indexID, maxSeq)
	return err
}

// DropRemote forgets everything about dev (device removed).
func (t *Tx) DropRemote(dev identity.DeviceID) error {
	if err := t.ResetRemote(dev); err != nil {
		return err
	}
	if _, err := t.tx.Exec(`DELETE FROM sealed WHERE device=?`, dev[:]); err != nil {
		return err
	}
	_, err := t.tx.Exec(`DELETE FROM sealed_floor WHERE device=?`, dev[:])
	return err
}

// ResetRemote forgets the entries announced by dev, which reset its index.
// The sealed references of an untrusted node stay: a node that comes back
// with a new index and an older entry is still caught (docs/CRYPTO.md §6.4).
func (t *Tx) ResetRemote(dev identity.DeviceID) error {
	if _, err := t.tx.Exec(`INSERT OR IGNORE INTO dirty(name) SELECT name FROM remote WHERE device=?`, dev[:]); err != nil {
		return err
	}
	if _, err := t.tx.Exec(`DELETE FROM remote WHERE device=?`, dev[:]); err != nil {
		return err
	}
	_, err := t.tx.Exec(`DELETE FROM remote_state WHERE device=?`, dev[:])
	return err
}

// SetNeed records (need != nil) or clears the need status of a name, and
// removes it from the dirty set.
func (t *Tx) SetNeed(name string, need *Need) error {
	if _, err := t.tx.Exec(`DELETE FROM dirty WHERE name=?`, name); err != nil {
		return err
	}
	if need == nil {
		_, err := t.tx.Exec(`DELETE FROM need WHERE name=?`, name)
		return err
	}
	_, err := t.tx.Exec(`INSERT INTO need(name, deletion, bytes) VALUES (?,?,?)
		ON CONFLICT(name) DO UPDATE SET deletion=excluded.deletion, bytes=excluded.bytes`,
		name, need.Deletion, need.Bytes)
	return err
}

// MarkDirty forces a recomputation of the need status of name.
func (t *Tx) MarkDirty(name string) error { return t.markDirty(name) }

// ---------------------------------------------------------------- vault

// SealedRef is what a trusted device keeps about an entry read from an
// untrusted node, apart from the entry itself (docs/CRYPTO.md §6.4): the key
// that sealed it, its version, and the encrypted ID of each block. It
// outlives the entry when the node resets its index.
type SealedRef struct {
	Name    string
	KeyID   []byte
	Version *pb.Vector
	Blocks  [][]byte
	// Floor is the join of the versions of every entry retained from the
	// node for this name: nothing strictly earlier is accepted again.
	Floor *pb.Vector
}

func packIDs(ids [][]byte) []byte {
	out := make([]byte, 0, 32*len(ids))
	for _, id := range ids {
		out = append(out, id...)
	}
	return out
}

func unpackIDs(b []byte) [][]byte {
	var out [][]byte
	for len(b) >= 32 {
		out = append(out, bytes.Clone(b[:32]))
		b = b[32:]
	}
	return out
}

// PutSealedRefs records the sealed references of entries stored from dev in
// the same transaction.
func (t *Tx) PutSealedRefs(dev identity.DeviceID, refs []SealedRef) error {
	for _, r := range refs {
		if _, err := t.tx.Exec(`INSERT INTO sealed(device, name, key_id, version, blocks) VALUES (?,?,?,?,?)
			ON CONFLICT(device, name) DO UPDATE SET key_id=excluded.key_id, version=excluded.version, blocks=excluded.blocks`,
			dev[:], r.Name, r.KeyID, marshalVector(r.Version), packIDs(r.Blocks)); err != nil {
			return err
		}
		floor := r.Floor
		if floor == nil {
			floor = r.Version
		}
		if _, err := t.tx.Exec(`INSERT INTO sealed_floor(device, name, version) VALUES (?,?,?)
			ON CONFLICT(device, name) DO UPDATE SET version=excluded.version`, dev[:], r.Name, marshalVector(floor)); err != nil {
			return err
		}
	}
	return nil
}

func marshalVector(v *pb.Vector) []byte {
	b, _ := proto.MarshalOptions{Deterministic: true}.Marshal(Normalize(Clone(v)))
	return b
}

func scanRef(name string, key, vb, blocks []byte) SealedRef {
	v := &pb.Vector{}
	proto.Unmarshal(vb, v)
	return SealedRef{Name: name, KeyID: key, Version: v, Blocks: unpackIDs(blocks)}
}

// SealedRef returns the sealed reference of the last entry dev presented for
// name, or nil. After dev reset its index the entry itself may be gone.
func (d *DB) SealedRef(dev identity.DeviceID, name string) (*SealedRef, error) {
	var key, vb, blocks, fb []byte
	err := d.db.QueryRow(`SELECT s.key_id, s.version, s.blocks, f.version FROM sealed s
		LEFT JOIN sealed_floor f ON f.device=s.device AND f.name=s.name
		WHERE s.device=? AND s.name=?`, dev[:], name).Scan(&key, &vb, &blocks, &fb)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	r := scanRef(name, key, vb, blocks)
	// A reference recorded before the join was kept: its version stands in.
	r.Floor = r.Version
	if fb != nil {
		r.Floor = &pb.Vector{}
		proto.Unmarshal(fb, r.Floor)
	}
	return &r, nil
}

// SealedRefs returns the sealed reference of every entry dev holds now, by
// name: those it presented since it last reset its index.
func (d *DB) SealedRefs(dev identity.DeviceID) (map[string]SealedRef, error) {
	rows, err := d.db.Query(`SELECT s.name, s.key_id, s.version, s.blocks FROM sealed s
		JOIN remote r ON r.device=s.device AND r.name=s.name WHERE s.device=?`, dev[:])
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]SealedRef{}
	for rows.Next() {
		var name string
		var key, vb, blocks []byte
		if err := rows.Scan(&name, &key, &vb, &blocks); err != nil {
			return nil, err
		}
		out[name] = scanRef(name, key, vb, blocks)
	}
	return out, rows.Err()
}

// VaultBlock maps a plaintext block hash to its encrypted ID under a key.
type VaultBlock struct {
	KeyID, Hash, ID []byte
}

// VaultBlockID returns the encrypted ID of a block under a key, if known.
func (d *DB) VaultBlockID(keyID, hash []byte) ([]byte, error) {
	var id []byte
	err := d.db.QueryRow(`SELECT id FROM vault_blocks WHERE key_id=? AND hash=?`, keyID, hash).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return id, err
}

// VaultBlockByID returns the key and plaintext hash of an encrypted block
// made here, or nil.
func (d *DB) VaultBlockByID(id []byte) (*VaultBlock, error) {
	vb := &VaultBlock{ID: bytes.Clone(id)}
	err := d.db.QueryRow(`SELECT key_id, hash FROM vault_blocks WHERE id=? LIMIT 1`, id).Scan(&vb.KeyID, &vb.Hash)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return vb, nil
}

// PutVaultBlocks records encrypted block IDs, in one transaction.
func (d *DB) PutVaultBlocks(blocks []VaultBlock) error {
	if len(blocks) == 0 {
		return nil
	}
	return d.Update(func(t *Tx) error {
		for _, b := range blocks {
			if _, err := t.tx.Exec(`INSERT OR IGNORE INTO vault_blocks(key_id, hash, id) VALUES (?,?,?)`, b.KeyID, b.Hash, b.ID); err != nil {
				return err
			}
		}
		return nil
	})
}

// Meta returns a value stored with SetMeta, or nil.
func (d *DB) Meta(key string) ([]byte, error) {
	var v []byte
	err := d.db.QueryRow(`SELECT value FROM meta WHERE key=?`, "x:"+key).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return v, err
}

// SetMeta stores a small value under key.
func (d *DB) SetMeta(key string, value []byte) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	_, err := d.db.Exec(`INSERT INTO meta(key, value) VALUES (?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, "x:"+key, value)
	return err
}
