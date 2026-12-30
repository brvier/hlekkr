package index

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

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
	max_sequence INTEGER NOT NULL,
	noted INTEGER NOT NULL DEFAULT -1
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
	bytes INTEGER NOT NULL,
	sources BLOB NOT NULL DEFAULT x''
);
CREATE TABLE IF NOT EXISTS unheld (name TEXT PRIMARY KEY, since INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS kept (name TEXT PRIMARY KEY, changed INTEGER NOT NULL, since INTEGER NOT NULL);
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
CREATE TABLE IF NOT EXISTS node_entries (
	device BLOB NOT NULL,
	file_id BLOB NOT NULL,
	key_id BLOB NOT NULL,
	generation INTEGER NOT NULL,
	state INTEGER NOT NULL,
	name TEXT NOT NULL,
	version BLOB NOT NULL,
	content BLOB NOT NULL,
	PRIMARY KEY (device, file_id)
);
CREATE INDEX IF NOT EXISTS node_entries_key ON node_entries(device, key_id, name);
CREATE INDEX IF NOT EXISTS node_entries_unread ON node_entries(device, key_id, generation) WHERE state=1; -- NodeUnknownKey
CREATE TABLE IF NOT EXISTS unsent (
	device BLOB NOT NULL,
	name TEXT NOT NULL,
	reason TEXT NOT NULL,
	since INTEGER NOT NULL,
	PRIMARY KEY (device, name)
);
`

// Options tune durability. The daemon uses the defaults; the simulator
// trades durability of the database for speed (process crashes only).
type Options struct {
	// Synchronous is the SQLite synchronous pragma: FULL (default), NORMAL
	// or OFF.
	Synchronous string
	// Now is the clock (default: time.Now).
	Now func() time.Time
}

func (o Options) now() time.Time {
	if o.Now == nil {
		return time.Now()
	}
	return o.Now()
}

// DB is the index of one folder.
type DB struct {
	db      *sql.DB
	mu      sync.Mutex // serializes write transactions
	numbers atomic.Pointer[Numbers]
}

// FileURI is how SQLite is told of the database at path. It reads a URI, where
// "?" and "#" end the path and "%" starts an escape: left as they are, they
// open another file, the same one for every folder.
func FileURI(path string) string {
	return "file:" + (&url.URL{Path: path}).EscapedPath()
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
	// On macOS, a plain fsync leaves the writes in the cache of the disk.
	q.Add("_pragma", "fullfsync(ON)")
	q.Add("_pragma", "checkpoint_fullfsync(ON)")
	q.Add("_pragma", "busy_timeout(10000)")
	q.Add("_pragma", "foreign_keys(ON)")
	sqldb, err := sql.Open("sqlite3", FileURI(path)+"?"+q.Encode())
	if err != nil {
		return nil, err
	}
	// One connection: every access is serialized, which keeps the sequence
	// counter and the need bookkeeping consistent without extra locking.
	sqldb.SetMaxOpenConns(1)
	if _, err := sqldb.Exec(schema + NumbersSchema); err != nil {
		sqldb.Close()
		return nil, fmt.Errorf("index schema: %w", err)
	}
	d := &DB{db: sqldb}
	if err := d.addColumns(); err != nil {
		sqldb.Close()
		return nil, fmt.Errorf("index schema: %w", err)
	}
	if err := d.loadMeta(opts); err != nil {
		sqldb.Close()
		return nil, err
	}
	return d, nil
}

// addColumns gives a database made by an earlier version the columns added
// since. They are local and have a default: the schema version stays, and
// an earlier version still opens the database.
func (d *DB) addColumns() error {
	for _, c := range []struct{ table, column, def string }{
		{"local", "ctime", "INTEGER NOT NULL DEFAULT 0"},
		// An earlier version leaves it as it is when it moves max_sequence:
		// they differ, and what it read counts as not noted (node.go).
		{"remote_state", "noted", "INTEGER NOT NULL DEFAULT -1"},
		{"need", "sources", "BLOB NOT NULL DEFAULT x''"},
	} {
		var n int
		if err := d.db.QueryRow(`SELECT COUNT(*) FROM pragma_table_info(?) WHERE name=?`, c.table, c.column).Scan(&n); err != nil {
			return err
		}
		if n > 0 {
			continue
		}
		if _, err := d.db.Exec("ALTER TABLE " + c.table + " ADD COLUMN " + c.column + " " + c.def); err != nil {
			return err
		}
	}
	// What an earlier version recorded as needed does not say from whom.
	if _, err := d.db.Exec(`INSERT OR IGNORE INTO dirty(name) SELECT name FROM need WHERE sources=x''`); err != nil {
		return err
	}
	_, err := d.db.Exec(deletionsIndex)
	return err
}

func (d *DB) loadMeta(opts Options) error {
	var v []byte
	err := d.db.QueryRow(`SELECT value FROM meta WHERE key='schema'`).Scan(&v)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		id := make([]byte, 8)
		if _, err := rand.Read(id); err != nil {
			return err
		}
		if _, err := d.db.Exec(`INSERT INTO meta(key,value) VALUES ('schema',?),('index_id',?),('clock',?)`,
			[]byte{schemaVersion}, id, NewClock(opts).Bytes()); err != nil {
			return err
		}
	case err != nil:
		return err
	case len(v) != 1 || v[0] != schemaVersion:
		return fmt.Errorf("index: unsupported schema version %v", v)
	}
	var id []byte
	if err := d.db.QueryRow(`SELECT value FROM meta WHERE key='index_id'`).Scan(&id); err != nil {
		return err
	}
	var seq sql.NullInt64
	if err := d.db.QueryRow(`SELECT MAX(sequence) FROM local`).Scan(&seq); err != nil {
		return err
	}
	n := NewNumbers(id, uint64(seq.Int64), opts)
	d.numbers.Store(&n)
	return nil
}

// Close closes the database.
func (d *DB) Close() error { return d.db.Close() }

// IndexID identifies this incarnation of the local index: peers that saw a
// different ID must resend everything.
func (d *DB) IndexID() []byte { return bytes.Clone(d.numbers.Load().ID) }

// Sequence returns the highest local sequence number.
func (d *DB) Sequence() uint64 { return d.numbers.Load().Last }

func marshal(fi *pb.FileInfo) ([]byte, error) {
	b, err := proto.MarshalOptions{Deterministic: true}.Marshal(fi)
	if err != nil {
		return nil, fmt.Errorf("index: entry %q: %w", fi.Name, err)
	}
	return b, nil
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
	return localCtime(d.db.QueryRow, name)
}

func localCtime(query func(string, ...any) *sql.Row, name string) (*pb.FileInfo, int64, error) {
	var b []byte
	var ctime int64
	err := query(`SELECT fi, ctime FROM local WHERE name=?`, name).Scan(&b, &ctime)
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

// pageBytes bounds a page in encoded bytes too, when it has more than one
// entry: that of a file carries one hash per MiB of it.
const pageBytes = 1 << 20

// LocalEntry is a local entry and the change time its file had when it was
// indexed (0: not known).
type LocalEntry struct {
	Info  *pb.FileInfo
	Ctime int64
}

// LocalAfter returns a page of up to limit local entries whose name is after
// the given one, in the order of the names (as bytes, the order of Go
// strings). A page may also be cut by its size: more tells whether entries
// may follow it.
func (d *DB) LocalAfter(after string, limit int) (page []LocalEntry, more bool, err error) {
	rows, err := d.db.Query(`SELECT fi, ctime FROM local WHERE name > ? ORDER BY name LIMIT ?`, after, limit)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	size := 0
	for rows.Next() {
		var b []byte
		var e LocalEntry
		if err := rows.Scan(&b, &e.Ctime); err != nil {
			return nil, false, err
		}
		if size += len(b); len(page) > 0 && size > pageBytes {
			return page, true, nil
		}
		if e.Info, err = unmarshal(b); err != nil {
			return nil, false, err
		}
		page = append(page, e)
	}
	return page, len(page) == limit, rows.Err()
}

// LocalAll calls fn for every local entry, ordered by name. The index is
// read a page at a time: an entry written meanwhile is met if its name comes
// after the page being read.
func (d *DB) LocalAll(fn func(*pb.FileInfo) error) error {
	return d.LocalAllCtime(func(fi *pb.FileInfo, _ int64) error { return fn(fi) })
}

// LocalAllCtime is LocalAll with the change time of each entry's file.
func (d *DB) LocalAllCtime(fn func(fi *pb.FileInfo, ctime int64) error) error {
	for after, more := "", true; more; {
		var page []LocalEntry
		var err error
		if page, more, err = d.LocalAfter(after, localPage); err != nil {
			return err
		}
		for _, e := range page {
			if err := fn(e.Info, e.Ctime); err != nil {
				return err
			}
			after = e.Info.Name
		}
	}
	return nil
}

// LocalSince returns up to limit local entries with sequence > seq, in
// sequence order, fewer when they are large: only an empty page is the end.
func (d *DB) LocalSince(seq uint64, limit int) ([]*pb.FileInfo, error) {
	return localPageOf(d.db.Query(`SELECT fi FROM local WHERE sequence > ? ORDER BY sequence LIMIT ?`, int64(seq), limit))
}

// localPageOf reads the entries of a query, up to the size of a page.
func localPageOf(rows *sql.Rows, err error) ([]*pb.FileInfo, error) {
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var page []*pb.FileInfo
	size := 0
	for rows.Next() {
		var b []byte
		if err := rows.Scan(&b); err != nil {
			return nil, err
		}
		if size += len(b); len(page) > 0 && size > pageBytes {
			return page, nil
		}
		fi, err := unmarshal(b)
		if err != nil {
			return nil, err
		}
		page = append(page, fi)
	}
	return page, rows.Err()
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
	return remoteOf(d.db, dev, name)
}

func remoteOf(q querier, dev identity.DeviceID, name string) (*pb.FileInfo, error) {
	var b []byte
	err := q.QueryRow(`SELECT fi FROM remote WHERE device=? AND name=?`, dev[:], name).Scan(&b)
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
	// Sealed: Device is an untrusted node, and File what it holds for the
	// others. LocalPage does not say it.
	Sealed bool
}

// LocalRemotes is a local entry with every remote entry of the same name.
type LocalRemotes struct {
	Local   *pb.FileInfo
	Remotes []RemoteEntry
}

// LocalPage returns a page of up to limit local entries with a name after
// `after`, in name order, each with the remote entries of the same name; more
// is that of LocalAfter. Deleted local entries are included: the caller
// filters.
func (d *DB) LocalPage(after string, limit int) (page []LocalRemotes, more bool, err error) {
	rows, err := d.db.Query(`SELECT l.name, l.fi, r.device, r.fi
		FROM (SELECT name, fi FROM local WHERE name > ? ORDER BY name LIMIT ?) l
		LEFT JOIN remote r ON r.name = l.name
		ORDER BY l.name, r.device`, after, limit)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	last := ""
	size := 0
	for rows.Next() {
		var name string
		var lb, dev, rb []byte
		if err := rows.Scan(&name, &lb, &dev, &rb); err != nil {
			return nil, false, err
		}
		if len(page) == 0 || name != last {
			if size += len(lb); len(page) > 0 && size > pageBytes {
				return page, true, nil
			}
			fi, err := unmarshal(lb)
			if err != nil {
				return nil, false, err
			}
			page = append(page, LocalRemotes{Local: fi})
			last = name
		}
		if dev == nil {
			continue
		}
		size += len(rb)
		id, err := identity.DeviceIDFromBytes(dev)
		if err != nil {
			return nil, false, err
		}
		fi, err := unmarshal(rb)
		if err != nil {
			return nil, false, err
		}
		e := &page[len(page)-1]
		e.Remotes = append(e.Remotes, RemoteEntry{Device: id, File: fi})
	}
	return page, len(page) == limit, rows.Err()
}

// Remotes returns every remote entry for name, ordered by device.
func (d *DB) Remotes(name string) ([]RemoteEntry, error) {
	return scanRemotes(d.db.Query(remotesOf, name))
}

// Remotes reads the remote entries for name inside the transaction.
func (t *Tx) Remotes(name string) ([]RemoteEntry, error) {
	return scanRemotes(t.tx.Query(remotesOf, name))
}

const remotesOf = `SELECT device, fi, EXISTS(SELECT 1 FROM sealed s WHERE s.device=r.device AND s.name=r.name)
	FROM remote r WHERE name=? ORDER BY device`

func scanRemotes(rows *sql.Rows, err error) ([]RemoteEntry, error) {
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []RemoteEntry
	for rows.Next() {
		var dev, b []byte
		var sealed bool
		if err := rows.Scan(&dev, &b, &sealed); err != nil {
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
		out = append(out, RemoteEntry{Device: id, File: fi, Sealed: sealed})
	}
	return out, rows.Err()
}

// RemoteDevices lists the devices of which something is stored that DropRemote
// forgets.
func (d *DB) RemoteDevices() ([]identity.DeviceID, error) {
	rows, err := d.db.Query(`SELECT device FROM remote_state UNION SELECT device FROM sealed ORDER BY device`)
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

// StartingWith lists by name the local files whose first block has one of
// these hashes, but those that something is needed for.
func (d *DB) StartingWith(hashes []string) (names []string, err error) {
	hashes = slices.Compact(slices.Sorted(slices.Values(hashes)))
	for some := range slices.Chunk(hashes, 500) {
		args := make([]any, len(some))
		for i, hash := range some {
			args[i] = []byte(hash)
		}
		found, err := scanNames(d.db.Query(`SELECT name FROM blockmap WHERE idx=0
			AND NOT EXISTS (SELECT 1 FROM need WHERE need.name=blockmap.name)
			AND hash IN (?`+strings.Repeat(",?", len(some)-1)+`)`, args...))
		if err != nil {
			return nil, err
		}
		names = append(names, found...)
	}
	slices.Sort(names)
	return names, nil
}

// Need is a name the engine decided requires action.
type Need struct {
	Name     string
	Deletion bool
	Bytes    int64
	Sources  Sources
}

// Sources are the devices with a version of a file that this one lacks: a part
// of the ID of each, that says which it is.
type Sources string

const sourceSize = 8

// SourcesOf returns devices as they are recorded with a need.
func SourcesOf(devices ...identity.DeviceID) Sources {
	var s []byte
	for _, dev := range devices {
		s = append(s, dev[:sourceSize]...)
	}
	return Sources(s)
}

// Has reports whether dev is one of them.
func (s Sources) Has(dev identity.DeviceID) bool {
	return strings.Contains(string(s), string(SourcesOf(dev)))
}

// Needs lists the names requiring action, ordered by name.
func (d *DB) Needs() ([]Need, error) {
	rows, err := d.db.Query(`SELECT name, deletion, bytes, sources FROM need ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Need
	same := map[Sources]Sources{} // most names have the same ones: one copy is enough
	for rows.Next() {
		var n Need
		var sources sql.RawBytes
		if err := rows.Scan(&n.Name, &n.Deletion, &n.Bytes, &sources); err != nil {
			return nil, err
		}
		var known bool
		if n.Sources, known = same[Sources(sources)]; !known {
			n.Sources = Sources(sources)
			same[n.Sources] = n.Sources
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

// DeletionsDue counts the deletions needed, names of aside excepted.
func (d *DB) DeletionsDue(aside map[string]bool) (int, error) {
	_, n, _, err := d.NeedTotals()
	for name := range aside {
		if err != nil || n == 0 {
			break
		}
		var is bool
		err = d.db.QueryRow(`SELECT EXISTS(SELECT 1 FROM need WHERE name=? AND deletion=1)`, name).Scan(&is)
		if is {
			n--
		}
	}
	return n, err
}

// NeedsFrom counts the needs of which dev is a source: those of up to limit
// bytes (0: any size), and the larger ones.
func (d *DB) NeedsFrom(dev identity.DeviceID, limit int64) (within, beyond int, err error) {
	if limit == 0 {
		limit = math.MaxInt64
	}
	err = d.db.QueryRow(`SELECT COUNT(*), COALESCE(SUM(bytes > ?), 0) FROM need WHERE instr(sources, ?) > 0`,
		limit, []byte(SourcesOf(dev))).Scan(&within, &beyond)
	return within - beyond, beyond, err
}

// HasNeeds reports whether anything is needed.
func (d *DB) HasNeeds() (bool, error) {
	var has bool
	err := d.db.QueryRow(`SELECT EXISTS(SELECT 1 FROM need)`).Scan(&has)
	return has, err
}

// DirtyNames returns names whose need status must be recomputed.
func (d *DB) DirtyNames(limit int) ([]string, error) {
	return scanNames(d.db.Query(`SELECT name FROM dirty LIMIT ?`, limit))
}

func scanNames(rows *sql.Rows, err error) ([]string, error) {
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		out = append(out, name)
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
	d       *DB
	tx      prepared
	numbers Numbers
}

// prepared is a transaction that prepares each statement once: it runs the
// same few for every entry, and preparing one takes longer than running it.
type prepared struct {
	*sql.Tx
	stmts map[string]*sql.Stmt // closed with the transaction
}

func (p prepared) stmt(query string) (*sql.Stmt, error) {
	if s := p.stmts[query]; s != nil {
		return s, nil
	}
	s, err := p.Prepare(query)
	if err == nil {
		p.stmts[query] = s
	}
	return s, err
}

func (p prepared) Exec(query string, args ...any) (sql.Result, error) {
	s, err := p.stmt(query)
	if err != nil {
		return nil, err
	}
	return s.Exec(args...)
}

func (p prepared) Query(query string, args ...any) (*sql.Rows, error) {
	s, err := p.stmt(query)
	if err != nil {
		return nil, err
	}
	return s.Query(args...)
}

func (p prepared) QueryRow(query string, args ...any) *sql.Row {
	s, err := p.stmt(query)
	if err != nil {
		return p.Tx.QueryRow(query, args...) // which says why
	}
	return s.QueryRow(args...)
}

// Update runs fn in a write transaction. The sequence numbers it gives are
// only used if the transaction commits.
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
	tx := &Tx{d: d, tx: prepared{sqltx, map[string]*sql.Stmt{}}, numbers: *d.numbers.Load()}
	if err := fn(tx); err != nil {
		return err
	}
	if err := sqltx.Commit(); err != nil {
		return err
	}
	committed = true
	d.numbers.Store(&tx.numbers)
	return nil
}

func (t *Tx) markDirty(name string) error {
	_, err := t.tx.Exec(`INSERT OR IGNORE INTO dirty(name) VALUES (?)`, name)
	return err
}

// Local reads a local entry inside the transaction.
func (t *Tx) Local(name string) (*pb.FileInfo, error) {
	fi, _, err := t.LocalCtime(name)
	return fi, err
}

// LocalCtime is DB.LocalCtime inside the transaction.
func (t *Tx) LocalCtime(name string) (*pb.FileInfo, int64, error) {
	return localCtime(t.tx.QueryRow, name)
}

// PutLocal stores a local entry, assigning it the next sequence number
// (written into fi.Sequence).
func (t *Tx) PutLocal(fi *pb.FileInfo) error { return t.PutLocalCtime(fi, 0) }

// PutLocalCtime is PutLocal for an entry whose file was seen with this
// change time (fsys.ChangeTime; 0: not known). It stays on this device: a
// scan reads a file of unchanged size and date again when it has moved.
func (t *Tx) PutLocalCtime(fi *pb.FileInfo, ctime int64) error {
	seq, err := t.numbers.Next(t.tx.Tx)
	if err != nil {
		return err
	}
	fi.Sequence = seq
	b, err := marshal(fi)
	if err != nil {
		return err
	}
	if _, err := t.tx.Exec(`INSERT INTO local(name, sequence, fi, ctime) VALUES (?,?,?,?)
		ON CONFLICT(name) DO UPDATE SET sequence=excluded.sequence, fi=excluded.fi, ctime=excluded.ctime`,
		fi.Name, int64(fi.Sequence), b, ctime); err != nil {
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

// Batch is a part of a device's index, as it was received.
type Batch struct {
	IndexID []byte
	// Prev is the sequence number of the last entry sent before this batch;
	// nil when the sender does not say (0.14.4 and before).
	Prev *uint64
	// Last is the highest sequence number of the batch, the entries left out
	// of Files included.
	Last  uint64
	Files []*pb.FileInfo
	// numbered: of two entries of the same name, the one with the higher
	// number is the later one. The word of an untrusted node is not enough
	// for that: what it sends is judged by its versions (docs/CRYPTO.md §6.4).
	numbered bool
}

// NewBatch makes the batch of entries sent by a trusted device.
func NewBatch(indexID []byte, prev *uint64, files []*pb.FileInfo) Batch {
	b := Batch{IndexID: indexID, Prev: prev, Files: files, numbered: true}
	for _, fi := range files {
		b.Last = max(b.Last, fi.Sequence)
	}
	return b
}

// PutRemote stores entries announced by dev, and records how far its index
// was received. If the index ID differs from the stored one, every entry of
// dev is dropped first (the device reset its index). It reports whether an
// earlier batch was missed: the entries are kept, but the index has to be
// sent again from what RemoteState still says.
func (t *Tx) PutRemote(dev identity.DeviceID, b Batch) (missed bool, err error) {
	var storedID []byte
	var maxSeq, noted int64
	err = t.tx.QueryRow(`SELECT index_id, max_sequence, noted FROM remote_state WHERE device=?`, dev[:]).Scan(&storedID, &maxSeq, &noted)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return false, err
	}
	if err == nil && !bytes.Equal(storedID, b.IndexID) {
		if err := t.ResetRemote(dev); err != nil {
			return false, err
		}
		maxSeq, noted = 0, 0
	}
	for _, fi := range b.Files {
		if b.numbered && int64(fi.Sequence) <= maxSeq {
			switch kept, err := remoteOf(t.tx, dev, fi.Name); {
			case err != nil:
				return false, err
			case kept.GetSequence() > fi.Sequence:
				continue
			}
		}
		fb, err := marshal(fi)
		if err != nil {
			return false, err
		}
		if _, err := t.tx.Exec(`INSERT INTO remote(device, name, fi) VALUES (?,?,?)
			ON CONFLICT(device, name) DO UPDATE SET fi=excluded.fi`, dev[:], fi.Name, fb); err != nil {
			return false, err
		}
		if err := t.markDirty(fi.Name); err != nil {
			return false, err
		}
	}
	// What was received up to here was noted (node.go) if it was so far, and
	// if this batch is known to follow it.
	complete := noted == maxSeq && b.Prev != nil
	if missed = b.Prev != nil && int64(*b.Prev) > maxSeq; !missed {
		maxSeq = max(maxSeq, int64(b.Last))
	}
	if noted = -1; complete {
		noted = maxSeq
	}
	_, err = t.tx.Exec(`INSERT INTO remote_state(device, index_id, max_sequence, noted) VALUES (?,?,?,?)
		ON CONFLICT(device) DO UPDATE SET index_id=excluded.index_id, max_sequence=excluded.max_sequence, noted=excluded.noted`,
		dev[:], b.IndexID, maxSeq, noted)
	return missed, err
}

// DropRemote forgets everything dev announced (device removed). What it was
// sent, and was not (Sent), stays: dev may remember it, and go on from there
// once the folder is shared with it again.
func (t *Tx) DropRemote(dev identity.DeviceID) error {
	if err := t.ResetRemote(dev); err != nil {
		return err
	}
	for _, table := range []string{"sealed", "sealed_floor"} {
		if _, err := t.tx.Exec(`DELETE FROM `+table+` WHERE device=?`, dev[:]); err != nil {
			return err
		}
	}
	for _, meta := range []string{retiredMeta(dev), purgedMeta(dev)} {
		if err := t.setMeta(meta, nil); err != nil {
			return err
		}
	}
	return nil
}

// ResetRemote forgets the entries announced by dev, which reset its index.
// The sealed references of an untrusted node and the keys it retired stay: a
// node that comes back with a new index and an older entry is still caught
// (docs/CRYPTO.md §6.4).
func (t *Tx) ResetRemote(dev identity.DeviceID) error {
	if _, err := t.tx.Exec(`INSERT OR IGNORE INTO dirty(name) SELECT name FROM remote WHERE device=?`, dev[:]); err != nil {
		return err
	}
	for _, table := range []string{"remote", "node_entries"} {
		if _, err := t.tx.Exec(`DELETE FROM `+table+` WHERE device=?`, dev[:]); err != nil {
			return err
		}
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
	_, err := t.tx.Exec(`INSERT INTO need(name, deletion, bytes, sources) VALUES (?,?,?,?)
		ON CONFLICT(name) DO UPDATE SET deletion=excluded.deletion, bytes=excluded.bytes, sources=excluded.sources`,
		name, need.Deletion, need.Bytes, append([]byte{}, need.Sources...))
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

// sealedPage is how many encrypted block IDs a clean-up looks at in one
// transaction: the index stays available (a variable for tests).
var sealedPage int64 = 10_000

// ForgetVaultBlocks forgets the encrypted IDs of the blocks that no local
// file has any more: this device could not give them to a node. It forgets
// those under the given keys too, which no node asks for (NodeMayHold).
func (d *DB) ForgetVaultBlocks(keys ...[]byte) (forgotten int, err error) {
	var last sql.NullInt64
	if err := d.db.QueryRow(`SELECT MAX(rowid) FROM vault_blocks`).Scan(&last); err != nil {
		return 0, err
	}
	args := []any{0, 0}
	for _, k := range keys {
		args = append(args, k)
	}
	useless := `key_id IN (` + strings.TrimSuffix(strings.Repeat("?,", len(keys)), ",") + `)
		OR NOT EXISTS (SELECT 1 FROM blockmap WHERE blockmap.hash = vault_blocks.hash)`
	for from := int64(0); from < last.Int64; from += sealedPage {
		args[0], args[1] = from, from+sealedPage
		if err := d.Update(func(t *Tx) error {
			res, err := t.tx.Exec(`DELETE FROM vault_blocks WHERE rowid > ? AND rowid <= ? AND (`+useless+`)`, args...)
			if err != nil {
				return err
			}
			n, err := res.RowsAffected()
			forgotten += int(n)
			return err
		}); err != nil {
			return forgotten, err
		}
	}
	return forgotten, nil
}

// Meta returns a value stored with SetMeta, or nil.
func (d *DB) Meta(key string) ([]byte, error) {
	var v []byte
	err := d.db.QueryRow(`SELECT value FROM meta WHERE key=?`, metaPrefix+key).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return v, err
}

// SetMeta stores a small value under key.
func (d *DB) SetMeta(key string, value []byte) error {
	return d.Update(func(t *Tx) error { return t.setMeta(key, value) })
}

// metaPrefix sets the values stored with SetMeta apart from those of the
// index itself.
const metaPrefix = "x:"

// setMeta stores a small value under key; nil forgets it.
func (t *Tx) setMeta(key string, value []byte) error {
	if value == nil {
		_, err := t.tx.Exec(`DELETE FROM meta WHERE key=?`, metaPrefix+key)
		return err
	}
	_, err := t.tx.Exec(`INSERT INTO meta(key, value) VALUES (?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, metaPrefix+key, value)
	return err
}
