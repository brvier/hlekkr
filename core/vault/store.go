package vault

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"path"
	"sync"
	"sync/atomic"
	"time"

	_ "github.com/ncruces/go-sqlite3/driver"
	"google.golang.org/protobuf/proto"

	"hlekkr/core/fsys"
	"hlekkr/core/identity"
	"hlekkr/core/index"
	"hlekkr/core/protocol/pb"
)

// Store is what an untrusted node keeps for one folder (docs/CRYPTO.md
// §6.5): one sealed entry per opaque file ID, the entries announced by each
// trusted device, and the encrypted blocks, one file per block ID. Nothing
// in it is readable without the folder keys.
type Store struct {
	folder  string
	db      *sql.DB
	fs      fsys.FS
	mu      sync.Mutex // serializes write transactions
	numbers atomic.Pointer[index.Numbers]
	// files is held to write a block, or to name blocks and record them, and
	// exclusively to forget blocks and delete their files: a block stored
	// again meanwhile would be recorded without its file.
	files  sync.RWMutex
	staged atomic.Int64 // blocks in tmp that a batch is to record
	// purging is held for a whole purge: a device that lost its session in
	// the middle asks again.
	purging sync.Mutex
	changes atomic.Uint64 // counts the write transactions
}

const storeSchemaVersion = 1

const storeSchema = `
CREATE TABLE IF NOT EXISTS meta (key TEXT PRIMARY KEY, value BLOB NOT NULL);
CREATE TABLE IF NOT EXISTS entries (
	file_id BLOB PRIMARY KEY,
	sequence INTEGER NOT NULL UNIQUE,
	key_id BLOB NOT NULL,
	generation INTEGER NOT NULL,
	version BLOB NOT NULL,
	deleted INTEGER NOT NULL,
	envelope BLOB NOT NULL,
	sealed BLOB NOT NULL
);
CREATE TABLE IF NOT EXISTS remote (
	device BLOB NOT NULL,
	file_id BLOB NOT NULL,
	key_id BLOB NOT NULL,
	generation INTEGER NOT NULL,
	version BLOB NOT NULL,
	envelope BLOB NOT NULL,
	sealed BLOB NOT NULL,
	PRIMARY KEY (device, file_id)
);
CREATE INDEX IF NOT EXISTS remote_file ON remote(file_id);
CREATE TABLE IF NOT EXISTS remote_state (
	device BLOB PRIMARY KEY,
	index_id BLOB NOT NULL,
	max_sequence INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS need (file_id BLOB PRIMARY KEY, bytes INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS blocks (id BLOB PRIMARY KEY, size INTEGER NOT NULL, unref_at INTEGER);
CREATE TABLE IF NOT EXISTS refs (
	id BLOB NOT NULL,
	file_id BLOB NOT NULL,
	PRIMARY KEY (id, file_id)
);
CREATE INDEX IF NOT EXISTS refs_file ON refs(file_id);
CREATE TABLE IF NOT EXISTS retired (key_id BLOB PRIMARY KEY);
CREATE TABLE IF NOT EXISTS damaged (id BLOB PRIMARY KEY, size INTEGER NOT NULL);
-- The blocks forgotten whose files may still be on the disk.
CREATE TABLE IF NOT EXISTS doomed (id BLOB PRIMARY KEY);
`

// OpenStore opens or creates the store of folder: its database at dbPath and
// its blocks in blocks.
func OpenStore(folder, dbPath string, blocks fsys.FS, opts index.Options) (*Store, error) {
	syncMode := opts.Synchronous
	if syncMode == "" {
		syncMode = "FULL"
	}
	q := url.Values{}
	q.Add("_pragma", "journal_mode(WAL)")
	q.Add("_pragma", "synchronous("+syncMode+")")
	q.Add("_pragma", "fullfsync(ON)") // as index.Open
	q.Add("_pragma", "checkpoint_fullfsync(ON)")
	q.Add("_pragma", "busy_timeout(10000)")
	sqldb, err := sql.Open("sqlite3", index.FileURI(dbPath)+"?"+q.Encode())
	if err != nil {
		return nil, err
	}
	sqldb.SetMaxOpenConns(1)
	if _, err := sqldb.Exec(storeSchema + index.NumbersSchema); err != nil {
		sqldb.Close()
		return nil, fmt.Errorf("vault schema: %w", err)
	}
	s := &Store{folder: folder, db: sqldb, fs: blocks}
	if err := s.loadMeta(opts); err != nil {
		sqldb.Close()
		return nil, err
	}
	for _, d := range []string{"blocks", "tmp"} {
		if err := blocks.MkdirAll(d, 0o700); err != nil {
			sqldb.Close()
			return nil, err
		}
	}
	return s, nil
}

func (s *Store) loadMeta(opts index.Options) error {
	var v []byte
	err := s.db.QueryRow(`SELECT value FROM meta WHERE key='schema'`).Scan(&v)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		id := make([]byte, 8)
		if _, err := rand.Read(id); err != nil {
			return err
		}
		if _, err := s.db.Exec(`INSERT INTO meta(key,value) VALUES ('schema',?),('index_id',?),('floor',?),('clock',?)`,
			[]byte{storeSchemaVersion}, id, []byte{0, 0, 0, 0}, index.NewClock(opts).Bytes()); err != nil {
			return err
		}
	case err != nil:
		return err
	case len(v) != 1 || v[0] != storeSchemaVersion:
		return fmt.Errorf("vault: unsupported schema version %v", v)
	}
	return s.loadNumbers(opts)
}

// loadNumbers reads the index ID and the last sequence number given to an
// entry. It is kept apart from the entries: a purge may remove the latest
// ones, and a number given twice would go unnoticed by the devices that
// already have it.
func (s *Store) loadNumbers(opts index.Options) error {
	var id []byte
	if err := s.db.QueryRow(`SELECT value FROM meta WHERE key='index_id'`).Scan(&id); err != nil {
		return err
	}
	var highest sql.NullInt64
	if err := s.db.QueryRow(`SELECT MAX(sequence) FROM entries`).Scan(&highest); err != nil {
		return err
	}
	last := uint64(highest.Int64)
	var b []byte
	err := s.db.QueryRow(`SELECT value FROM meta WHERE key='sequence'`).Scan(&b)
	if err == nil && len(b) == 8 {
		last = max(last, binary.BigEndian.Uint64(b))
	}
	n := index.NewNumbers(id, last, opts)
	s.numbers.Store(&n)
	if err == nil && len(b) == 8 {
		return nil
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	// A store of an earlier version. After a purge its highest entry says
	// nothing of the numbers already given: a new index has everything read
	// again.
	var purged bool
	if err := s.db.QueryRow(`SELECT EXISTS(SELECT 1 FROM retired)`).Scan(&purged); err != nil {
		return err
	}
	return s.number(func(tx *sql.Tx, n *index.Numbers) error {
		if purged {
			if err := n.Renew(tx); err != nil {
				return err
			}
		}
		return putSequence(tx, last)
	})
}

func putSequence(tx *sql.Tx, seq uint64) error {
	_, err := tx.Exec(`INSERT INTO meta(key, value) VALUES ('sequence',?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`,
		binary.BigEndian.AppendUint64(nil, seq))
	return err
}

// Close closes the database.
func (s *Store) Close() error { return s.db.Close() }

// Folder is the folder this store keeps.
func (s *Store) Folder() string { return s.folder }

// IndexID identifies this store's index (as index.DB.IndexID).
func (s *Store) IndexID() []byte { return bytes.Clone(s.numbers.Load().ID) }

// RemoteDevices lists the devices of which something is stored.
func (s *Store) RemoteDevices() ([]identity.DeviceID, error) {
	rows, err := s.db.Query(`SELECT device FROM remote_state ORDER BY device`)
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

// Sequence is the last sequence number given to an entry.
func (s *Store) Sequence() uint64 { return s.numbers.Load().Last }

// Lost reports whether a device that received this index up to a number shows
// that the store went back in time (as index.DB.Lost).
func (s *Store) Lost(received uint64) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := *s.numbers.Load()
	lost, err := n.Lost(s.db, received)
	s.numbers.Store(&n)
	return lost, err
}

// Renew makes a new index of a store that went back in time, once Lost has
// told so: with a new ID, the trusted devices ask for all of it.
func (s *Store) Renew() (renewed bool, err error) {
	err = s.number(func(tx *sql.Tx, n *index.Numbers) error {
		if renewed = n.WentBack(); !renewed {
			return nil
		}
		return n.Renew(tx)
	})
	return renewed && err == nil, err
}

// LastEntry is the highest sequence number among the entries kept now: a
// device that read up to it has read them all.
func (s *Store) LastEntry() (uint64, error) {
	var seq sql.NullInt64
	err := s.db.QueryRow(`SELECT MAX(sequence) FROM entries`).Scan(&seq)
	return uint64(seq.Int64), err
}

func vectorBytes(v *pb.Vector) []byte {
	b, _ := marshal(index.Normalize(index.Clone(v)))
	return b
}

func parseVector(b []byte) *pb.Vector {
	v := &pb.Vector{}
	proto.Unmarshal(b, v)
	return v
}

// pageBytes bounds a page of entries in bytes when it has more than one: the
// entry of a file grows with its size.
const pageBytes = 1 << 20

// LocalSince returns up to limit entries with a sequence above seq, in
// sequence order, as they are sent to trusted devices; fewer when they are
// large: only an empty page is the end.
func (s *Store) LocalSince(seq uint64, limit int) ([]*pb.SealedFile, error) {
	rows, err := s.db.Query(`SELECT sequence, envelope, sealed FROM entries WHERE sequence > ? ORDER BY sequence LIMIT ?`, int64(seq), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*pb.SealedFile
	size := 0
	for rows.Next() {
		var q int64
		sf := &pb.SealedFile{}
		if err := rows.Scan(&q, &sf.Envelope, &sf.Sealed); err != nil {
			return nil, err
		}
		if size += len(sf.Envelope) + len(sf.Sealed); len(out) > 0 && size > pageBytes {
			return out, nil
		}
		sf.Sequence = uint64(q)
		out = append(out, sf)
	}
	return out, rows.Err()
}

// Entry returns the kept entry of a file ID, or nil.
func (s *Store) Entry(fileID []byte) (*pb.SealedFile, error) {
	sf := &pb.SealedFile{}
	var q int64
	err := s.db.QueryRow(`SELECT sequence, envelope, sealed FROM entries WHERE file_id=?`, fileID).Scan(&q, &sf.Envelope, &sf.Sealed)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	sf.Sequence = uint64(q)
	return sf, err
}

// RemoteState returns what was received from dev (as index.DB.RemoteState).
func (s *Store) RemoteState(dev identity.DeviceID) (indexID []byte, maxSeq uint64, err error) {
	var q int64
	err = s.db.QueryRow(`SELECT index_id, max_sequence FROM remote_state WHERE device=?`, dev[:]).Scan(&indexID, &q)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, 0, nil
	}
	return indexID, uint64(q), err
}

func (s *Store) update(fn func(tx *sql.Tx) error) error {
	return s.number(func(tx *sql.Tx, _ *index.Numbers) error { return fn(tx) })
}

// number is update for a transaction that gives sequence numbers: what it
// does with them is kept when it commits.
func (s *Store) number(fn func(tx *sql.Tx, n *index.Numbers) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.BeginTx(context.Background(), nil)
	if err != nil {
		return err
	}
	committed := false
	defer func() {
		if !committed {
			tx.Rollback()
		}
	}()
	numbers := *s.numbers.Load()
	if err := fn(tx, &numbers); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	committed = true
	s.numbers.Store(&numbers)
	s.changes.Add(1)
	return nil
}

func floorOf(tx *sql.Tx) (uint32, error) {
	var b []byte
	if err := tx.QueryRow(`SELECT value FROM meta WHERE key='floor'`).Scan(&b); err != nil {
		return 0, err
	}
	if len(b) != 4 {
		return 0, nil
	}
	return uint32(b[0])<<24 | uint32(b[1])<<16 | uint32(b[2])<<8 | uint32(b[3]), nil
}

func isRetired(tx *sql.Tx, keyID []byte) (bool, error) {
	var n int
	err := tx.QueryRow(`SELECT COUNT(*) FROM retired WHERE key_id=?`, keyID).Scan(&n)
	return n > 0, err
}

// Rejected is an entry a node refused, with the reason.
type Rejected struct {
	Sequence uint64
	Reason   string
}

// refusedKey says why an entry sealed with this key is not accepted, empty
// when it is: a key retired by a purge, or a generation below the floor that
// the purges of an earlier version set.
func refusedKey(tx *sql.Tx, env *pb.Envelope) (string, error) {
	retired, err := isRetired(tx, env.KeyId)
	if err != nil {
		return "", err
	}
	floor, err := floorOf(tx)
	if err != nil {
		return "", err
	}
	if retired || env.Generation < floor {
		return errRetiredKey.Error(), nil
	}
	return "", nil
}

// PutRemote stores entries announced by trusted device dev and records how
// far its index was received. An entry with an invalid envelope or a retired
// key is refused (and reported). What it announced of a file that it withdraws
// is forgotten, and not waited for any more; the entry the node keeps stays.
// prev is the sequence number the update follows, nil from a device that does
// not say; missed reports that an earlier update never came (as
// index.Tx.PutRemote).
func (s *Store) PutRemote(dev identity.DeviceID, indexID []byte, prev *uint64, files []*pb.SealedFile, withdrawn ...*pb.WithdrawnFile) (rejected []Rejected, missed bool, err error) {
	err = s.update(func(tx *sql.Tx) error {
		rejected = nil
		var storedID []byte
		var maxSeq int64
		err := tx.QueryRow(`SELECT index_id, max_sequence FROM remote_state WHERE device=?`, dev[:]).Scan(&storedID, &maxSeq)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if err == nil && !bytes.Equal(storedID, indexID) {
			if err := dropRemote(tx, dev); err != nil {
				return err
			}
			maxSeq = 0
		}
		last := maxSeq
		for _, sf := range files {
			last = max(last, int64(sf.Sequence))
			env, err := ParseEnvelope(s.folder, sf)
			if err != nil {
				rejected = append(rejected, Rejected{sf.Sequence, err.Error()})
				continue
			}
			reason, err := refusedKey(tx, env)
			if err != nil {
				return err
			}
			if reason != "" {
				rejected = append(rejected, Rejected{sf.Sequence, reason})
				continue
			}
			if _, err := tx.Exec(`INSERT INTO remote(device, file_id, key_id, generation, version, envelope, sealed)
				VALUES (?,?,?,?,?,?,?) ON CONFLICT(device, file_id) DO UPDATE SET key_id=excluded.key_id,
				generation=excluded.generation, version=excluded.version, envelope=excluded.envelope, sealed=excluded.sealed`,
				dev[:], env.FileId, env.KeyId, env.Generation, vectorBytes(env.Version), sf.Envelope, sf.Sealed); err != nil {
				return err
			}
			if err := refreshNeed(tx, env.FileId); err != nil {
				return err
			}
		}
		for _, w := range withdrawn {
			last = max(last, int64(w.Sequence))
			if _, err := tx.Exec(`DELETE FROM remote WHERE device=? AND file_id=?`, dev[:], w.FileId); err != nil {
				return err
			}
			if err := refreshNeed(tx, w.FileId); err != nil {
				return err
			}
		}
		if missed = prev != nil && int64(*prev) > maxSeq; !missed {
			maxSeq = last
		}
		_, err = tx.Exec(`INSERT INTO remote_state(device, index_id, max_sequence) VALUES (?,?,?)
			ON CONFLICT(device) DO UPDATE SET index_id=excluded.index_id, max_sequence=excluded.max_sequence`,
			dev[:], indexID, maxSeq)
		return err
	})
	return rejected, missed, err
}

func dropRemote(tx *sql.Tx, dev identity.DeviceID) error {
	ids, err := fileIDs(tx, `SELECT file_id FROM remote WHERE device=?`, dev[:])
	if err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM remote WHERE device=?`, dev[:]); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM remote_state WHERE device=?`, dev[:]); err != nil {
		return err
	}
	for _, id := range ids {
		if err := refreshNeed(tx, id); err != nil {
			return err
		}
	}
	return nil
}

// DropRemote forgets what dev announced.
func (s *Store) DropRemote(dev identity.DeviceID) error {
	return s.update(func(tx *sql.Tx) error { return dropRemote(tx, dev) })
}

func fileIDs(tx *sql.Tx, query string, args ...any) ([][]byte, error) {
	rows, err := tx.Query(query, args...)
	if err != nil {
		return nil, err
	}
	return blobs(rows)
}

// blobs reads the single column of rows, and closes them.
func blobs(rows *sql.Rows) ([][]byte, error) {
	defer rows.Close()
	var out [][]byte
	for rows.Next() {
		var b []byte
		if err := rows.Scan(&b); err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

func localVersion(q interface {
	QueryRow(string, ...any) *sql.Row
}, fileID []byte) (*pb.Vector, error) {
	var vb []byte
	err := q.QueryRow(`SELECT version FROM entries WHERE file_id=?`, fileID).Scan(&vb)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return parseVector(vb), nil
}

// newer reports whether a remote version must replace the kept one: the
// node only ever moves to a version that strictly dominates (§6.5).
func newer(remote, local *pb.Vector) bool {
	return local == nil || index.Compare(remote, local) == index.Greater
}

// refreshNeed recomputes whether a file ID needs a remote entry.
func refreshNeed(tx *sql.Tx, fileID []byte) error {
	local, err := localVersion(tx, fileID)
	if err != nil {
		return err
	}
	rows, err := tx.Query(`SELECT version, envelope FROM remote WHERE file_id=?`, fileID)
	if err != nil {
		return err
	}
	var needBytes int64 = -1
	for rows.Next() {
		var vb, eb []byte
		if err := rows.Scan(&vb, &eb); err != nil {
			rows.Close()
			return err
		}
		if !newer(parseVector(vb), local) {
			continue
		}
		env := &pb.Envelope{}
		proto.Unmarshal(eb, env)
		var n int64
		for _, b := range env.Blocks {
			n += int64(b.Size)
		}
		needBytes = max(needBytes, n)
	}
	if err := cmp.Or(rows.Err(), rows.Close()); err != nil {
		return err // an entry not read may be the one needed
	}
	if needBytes < 0 {
		_, err = tx.Exec(`DELETE FROM need WHERE file_id=?`, fileID)
		return err
	}
	_, err = tx.Exec(`INSERT INTO need(file_id, bytes) VALUES (?,?) ON CONFLICT(file_id) DO UPDATE SET bytes=excluded.bytes`,
		fileID, needBytes)
	return err
}

// Candidate is a remote entry newer than the kept one.
type Candidate struct {
	Device   identity.DeviceID
	File     *pb.SealedFile
	Envelope *pb.Envelope
}

// Need is a file ID with the remote entries that could replace its entry,
// the preferred one first.
type Need struct {
	FileID     []byte
	Candidates []Candidate
}

// Needs lists up to limit file IDs needing an entry, in file ID order,
// starting after the given file ID.
func (s *Store) Needs(after []byte, limit int) ([]Need, error) {
	if after == nil {
		after = []byte{} // compared with NULL, nothing would match
	}
	ids, err := func() ([][]byte, error) {
		rows, err := s.db.Query(`SELECT file_id FROM need WHERE file_id > ? ORDER BY file_id LIMIT ?`, after, limit)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		var out [][]byte
		for rows.Next() {
			var b []byte
			if err := rows.Scan(&b); err != nil {
				return nil, err
			}
			out = append(out, b)
		}
		return out, rows.Err()
	}()
	if err != nil {
		return nil, err
	}
	var out []Need
	for _, id := range ids {
		local, err := localVersion(s.db, id)
		if err != nil {
			return nil, err
		}
		cands, err := s.candidates(id, local)
		if err != nil {
			return nil, err
		}
		if len(cands) > 0 {
			out = append(out, Need{FileID: id, Candidates: cands})
		}
	}
	return out, nil
}

func (s *Store) candidates(fileID []byte, local *pb.Vector) ([]Candidate, error) {
	rows, err := s.db.Query(`SELECT device, version, envelope, sealed FROM remote WHERE file_id=? ORDER BY device`, fileID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var all []Candidate
	var versions []*pb.Vector
	for rows.Next() {
		var dev, vb []byte
		sf := &pb.SealedFile{}
		if err := rows.Scan(&dev, &vb, &sf.Envelope, &sf.Sealed); err != nil {
			return nil, err
		}
		v := parseVector(vb)
		if !newer(v, local) {
			continue
		}
		id, err := identity.DeviceIDFromBytes(dev)
		if err != nil {
			return nil, err
		}
		env := &pb.Envelope{}
		if err := proto.Unmarshal(sf.Envelope, env); err != nil {
			continue
		}
		all = append(all, Candidate{Device: id, File: sf, Envelope: env})
		versions = append(versions, v)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	// Maximal versions first: the node moves to the most recent entry it
	// can, and stays put between concurrent ones (first by device order).
	var maximal, rest []Candidate
	for i, c := range all {
		dominated := false
		for j := range all {
			if i != j && index.Compare(versions[j], versions[i]) == index.Greater {
				dominated = true
				break
			}
		}
		if dominated {
			rest = append(rest, c)
		} else {
			maximal = append(maximal, c)
		}
	}
	return append(maximal, rest...), nil
}

func blockPath(id []byte) string {
	h := hex.EncodeToString(id)
	return path.Join("blocks", h[:2], h)
}

// HasBlock reports whether a block is stored and, as far as can be told
// without reading it, intact. One whose file is gone or cut short is recorded
// as damaged, as by ReadBlock.
func (s *Store) HasBlock(id []byte) (bool, error) {
	size, ok, err := recordedBlock(s.db, id)
	if err != nil || !ok {
		return false, err
	}
	if ok, err := s.hasFile(id, size); err != nil || ok {
		return ok, err
	}
	_, err = s.markDamaged(id, size)
	return false, err
}

// recordedBlock returns the size of a block that is recorded, and not as
// damaged.
func recordedBlock(q interface {
	QueryRow(string, ...any) *sql.Row
}, id []byte) (size int, ok bool, err error) {
	err = q.QueryRow(`SELECT size FROM blocks WHERE id=?1 AND NOT EXISTS (SELECT 1 FROM damaged WHERE id=?1)`, id).Scan(&size)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false, nil
	}
	return size, err == nil, err
}

// hasFile reports whether the file of a block is on the disk, with its size.
func (s *Store) hasFile(id []byte, size int) (bool, error) {
	st, err := s.fs.Lstat(blockPath(id))
	if fsys.IsNotExist(err) {
		return false, nil
	}
	return err == nil && st.Mode().IsRegular() && st.Size() == int64(size), err
}

// ReadBlock returns a stored block, checked against its ID. One that is gone
// or altered is recorded as damaged: Damaged lists it until it is stored
// again.
func (s *Store) ReadBlock(id []byte) ([]byte, error) {
	var size int
	err := s.db.QueryRow(`SELECT size FROM blocks WHERE id=?`, id).Scan(&size)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, errBlockMissing
	}
	if err != nil {
		return nil, err
	}
	data, err := s.readBlockFile(id)
	switch {
	case err == nil && (isBlock(data, id) || !verifyStoredBlocks):
		return data, nil
	case err != nil && !errors.Is(err, fs.ErrNotExist):
		return nil, err // the disk does not answer: this says nothing of the block
	}
	if damaged, err := s.markDamaged(id, size); err != nil {
		return nil, err
	} else if !damaged {
		return nil, errBlockMissing
	}
	return nil, ErrCorruptBlock
}

func isBlock(data, id []byte) bool {
	sum := sha256.Sum256(data)
	return bytes.Equal(sum[:], id)
}

func (s *Store) readBlockFile(id []byte) ([]byte, error) {
	f, err := s.fs.Open(blockPath(id))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(io.LimitReader(f, MaxBlockSize+1))
}

// markDamaged records a block as damaged, unless it was forgotten or stored
// again since it was read.
func (s *Store) markDamaged(id []byte, size int) (bool, error) {
	s.files.Lock()
	defer s.files.Unlock()
	if data, err := s.readBlockFile(id); err == nil && isBlock(data, id) {
		return false, nil
	}
	var damaged bool
	err := s.update(func(tx *sql.Tx) error {
		if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM blocks WHERE id=?)`, id).Scan(&damaged); err != nil || !damaged {
			return err
		}
		_, err := tx.Exec(`INSERT OR IGNORE INTO damaged(id, size) VALUES (?,?)`, id, size)
		return err
	})
	return damaged, err
}

// BlockRef is an encrypted block and its size.
type BlockRef struct {
	ID   []byte
	Size uint32
}

// Damaged lists the blocks an entry needs and the disk lost or altered.
func (s *Store) Damaged() ([]BlockRef, error) {
	rows, err := s.db.Query(`SELECT id, size FROM damaged WHERE EXISTS (SELECT 1 FROM refs WHERE refs.id=damaged.id) ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []BlockRef
	for rows.Next() {
		var b BlockRef
		if err := rows.Scan(&b.ID, &b.Size); err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

// verifyStoredBlocks is false only in the malicious node built for the
// acceptance tests (build tag malicious_node): it then serves whatever its
// disk holds, and the trusted devices must catch it.
var verifyStoredBlocks = true

var errBlockMissing = errors.New("block not stored here")

// ErrCorruptBlock: a stored block is gone or no longer matches its ID (disk
// fault, or an edit by hand). It is never served.
var ErrCorruptBlock = errors.New("stored block is corrupt")

// ErrStorage: the node's own disk refuses a block (full, read-only).
var ErrStorage = errors.New("cannot store")

var (
	errNotNewer   = errors.New("entry is not newer than the kept one")
	errRetiredKey = errors.New("sealed with a retired folder key")
)

// PurgeRefused is why a purge request was refused: nothing was deleted.
type PurgeRefused string

func (r PurgeRefused) Error() string { return "purge refused: " + string(r) }

// Purge forgets the entries sealed with the keys a trusted device names, and
// their blocks; those keys are retired (docs/CRYPTO.md §6.6). Only that
// device could check that each of these entries exists under its current
// key; what can be checked without the keys is, and one doubt is enough to
// refuse it all (PurgeRefused). It returns the number of entries removed.
func (s *Store) Purge(p *pb.VaultPurge) (int, error) {
	s.purging.Lock()
	defer s.purging.Unlock()
	var forget [][]byte
	if err := s.update(func(tx *sql.Tx) (err error) {
		forget, err = s.purgeable(tx, p)
		return err
	}); err != nil || len(forget) == 0 {
		return 0, err
	}
	if ok, err := s.checkBlocks(p.KeepKeyId); err != nil {
		return 0, err
	} else if !ok {
		return 0, PurgeRefused("the disk lost blocks of the entries to keep")
	}
	removed := 0
	err := s.update(func(tx *sql.Tx) error {
		removed = 0
		forget, err := s.purgeable(tx, p) // entries may have come meanwhile
		if err != nil {
			return err
		}
		for _, key := range forget {
			n, err := purgeKey(tx, key)
			if err != nil {
				return err
			}
			removed += n
		}
		// Every block without a use goes: nothing says which key they were
		// encrypted with, and the ones of a retired key must not stay
		// readable.
		return forgetBlocks(tx, "")
	})
	if err != nil {
		return 0, err
	}
	// What the disk does not delete now is tried again by GC.
	s.deleteForgotten()
	return removed, nil
}

// checkBlocks looks for the file of each block of the entries sealed with a
// key, and records as damaged the ones the disk lost.
func (s *Store) checkBlocks(key []byte) (all bool, err error) {
	all = true
	for after := []byte{}; ; {
		// In the order of the blocks, whatever the statistics say: each page
		// starts where the last one ended.
		rows, err := s.db.Query(`SELECT DISTINCT b.id FROM blocks b CROSS JOIN refs r ON r.id=b.id CROSS JOIN entries e ON e.file_id=r.file_id
			WHERE b.id > ? AND e.key_id=? ORDER BY b.id LIMIT 1000`, after, key)
		if err != nil {
			return false, err
		}
		ids, err := blobs(rows)
		if err != nil || len(ids) == 0 {
			return all, err
		}
		for _, id := range ids {
			ok, err := s.HasBlock(id)
			if err != nil {
				return false, err
			}
			all = all && ok
			after = id
		}
	}
}

// purgeable checks a purge request and returns the keys to forget, the ones
// already retired left out.
func (s *Store) purgeable(tx *sql.Tx, p *pb.VaultPurge) ([][]byte, error) {
	switch {
	case len(p.KeepKeyId) != KeyIDSize || p.Generation == 0:
		return nil, PurgeRefused("no key to keep")
	case len(p.ForgetKeyIds) == 0:
		return nil, PurgeRefused("the device does not say which keys to forget")
	case !bytes.Equal(p.IndexId, s.IndexID()):
		return nil, PurgeRefused("the device read another index")
	case p.MaxSequence > s.Sequence():
		return nil, PurgeRefused("the device read entries this store no longer has")
	}
	if retired, err := isRetired(tx, p.KeepKeyId); err != nil {
		return nil, err
	} else if retired {
		return nil, PurgeRefused("the key to keep is retired")
	}
	keep, err := keyUse(tx, p.KeepKeyId)
	if err != nil {
		return nil, err
	}
	if keep.entries == 0 || keep.generation != p.Generation {
		return nil, PurgeRefused("no entry is sealed with the key to keep")
	}
	var forget [][]byte
	for _, id := range p.ForgetKeyIds {
		if len(id) != KeyIDSize || bytes.Equal(id, p.KeepKeyId) {
			return nil, PurgeRefused("invalid key to forget")
		}
		if retired, err := isRetired(tx, id); err != nil {
			return nil, err
		} else if retired {
			continue // a request sent twice
		}
		use, err := keyUse(tx, id)
		if err != nil {
			return nil, err
		}
		switch {
		case use.generation > p.Generation:
			return nil, PurgeRefused("a key to forget is more recent than the key to keep")
		case use.last > p.MaxSequence:
			return nil, PurgeRefused("a key to forget sealed an entry the device has not read")
		case use.entries > keep.entries:
			// Each path under the old key has its own entry under the new
			// one: there cannot be fewer of them.
			return nil, PurgeRefused("the key to keep seals fewer entries than a key to forget")
		}
		forget = append(forget, id)
	}
	return forget, nil
}

// usage is what a key seals in the store.
type usage struct {
	entries    int
	generation uint32 // the highest one
	last       uint64 // the highest sequence number
}

func keyUse(tx *sql.Tx, id []byte) (usage, error) {
	var u usage
	var gen, last sql.NullInt64
	err := tx.QueryRow(`SELECT COUNT(*), MAX(generation), MAX(sequence) FROM entries WHERE key_id=?`, id).Scan(&u.entries, &gen, &last)
	u.generation, u.last = uint32(gen.Int64), uint64(last.Int64)
	return u, err
}

// purgeKey retires a key and removes its entries, adopted or not.
func purgeKey(tx *sql.Tx, key []byte) (removed int, err error) {
	ids, err := fileIDs(tx, `SELECT file_id FROM entries WHERE key_id=?1 UNION SELECT file_id FROM remote WHERE key_id=?1`, key)
	if err != nil {
		return 0, err
	}
	if _, err := tx.Exec(`DELETE FROM refs WHERE file_id IN (SELECT file_id FROM entries WHERE key_id=?)`, key); err != nil {
		return 0, err
	}
	res, err := tx.Exec(`DELETE FROM entries WHERE key_id=?`, key)
	if err != nil {
		return 0, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, err
	}
	if _, err := tx.Exec(`DELETE FROM remote WHERE key_id=?`, key); err != nil {
		return 0, err
	}
	if _, err := tx.Exec(`INSERT OR IGNORE INTO retired(key_id) VALUES (?)`, key); err != nil {
		return 0, err
	}
	for _, id := range ids {
		if err := refreshNeed(tx, id); err != nil {
			return 0, err
		}
	}
	return int(n), nil
}

// forgetBlocks forgets the blocks that no entry uses, and among them only
// those that meet a condition, if there is one. Those already fetched for an
// entry not adopted yet are in use. Their files are left to deleteForgotten:
// a node that stops before the end does not lose track of them.
func forgetBlocks(tx *sql.Tx, condition string, args ...any) error {
	// Those stored again since: from here on, a block both recorded and
	// doomed is one to forget now.
	if _, err := tx.Exec(`DELETE FROM doomed WHERE EXISTS (SELECT 1 FROM blocks WHERE blocks.id=doomed.id)`); err != nil {
		return err
	}
	res, err := tx.Exec(`INSERT INTO doomed(id) SELECT id FROM blocks
		WHERE NOT EXISTS (SELECT 1 FROM refs WHERE refs.id=blocks.id)`+condition, args...)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return err
	}
	spare, err := tx.Prepare(`DELETE FROM doomed WHERE id=?1 AND EXISTS (SELECT 1 FROM blocks WHERE id=?1)`)
	if err != nil {
		return err
	}
	defer spare.Close()
	rows, err := tx.Query(`SELECT envelope FROM remote WHERE file_id IN (SELECT file_id FROM need)`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var b sql.RawBytes
		env := &pb.Envelope{}
		if err := rows.Scan(&b); err != nil {
			return err
		}
		if err := proto.Unmarshal(b, env); err != nil {
			return err
		}
		for _, b := range env.Blocks {
			if _, err := spare.Exec(b.Id); err != nil {
				return err
			}
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM blocks WHERE id IN (SELECT id FROM doomed)`); err != nil {
		return err
	}
	_, err = tx.Exec(`DELETE FROM damaged WHERE id IN (SELECT id FROM doomed)`)
	return err
}

// deleteForgotten deletes the files of the blocks that were forgotten, and
// returns how many it had to.
func (s *Store) deleteForgotten() (deleted int, err error) {
	for after := []byte{}; ; {
		n, last, batchErr := s.deleteSome(after)
		deleted, err = deleted+n, cmp.Or(err, batchErr)
		if last == nil {
			return deleted, err
		}
		after = last
	}
}

// deleteSome is deleteForgotten for a batch of blocks after an ID, in their
// order: they share a few directories. A file that cannot be deleted does not
// keep the others. last is nil when there was none left.
func (s *Store) deleteSome(after []byte) (deleted int, last []byte, failed error) {
	s.files.Lock()
	defer s.files.Unlock()
	rows, err := s.db.Query(`SELECT id FROM doomed WHERE id > ? AND NOT EXISTS (SELECT 1 FROM blocks WHERE blocks.id=doomed.id)
		ORDER BY id LIMIT 1000`, after)
	if err != nil {
		return 0, nil, err
	}
	ids, err := blobs(rows)
	if err != nil || len(ids) == 0 {
		return 0, nil, err
	}
	var gone [][]byte
	dirs := map[string]bool{}
	for _, id := range ids {
		if err := s.fs.Remove(blockPath(id)); err != nil && !fsys.IsNotExist(err) {
			failed = cmp.Or(failed, err)
			continue
		}
		dirs[path.Dir(blockPath(id))] = true
		gone = append(gone, id)
	}
	for dir := range dirs {
		if err := s.fs.SyncDir(dir); err != nil && !fsys.IsNotExist(err) {
			return 0, nil, err
		}
	}
	err = s.update(func(tx *sql.Tx) error {
		for _, id := range gone {
			if _, err := tx.Exec(`DELETE FROM doomed WHERE id=?`, id); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return 0, nil, err
	}
	return len(gone), ids[len(ids)-1], failed
}

// HoldsKey reports whether an entry sealed with this key is stored: a
// recovery sheet that covers the key still opens something here
// (docs/CRYPTO.md §6.7).
func (s *Store) HoldsKey(keyID []byte) (bool, error) {
	var one int
	err := s.db.QueryRow(`SELECT 1 FROM entries WHERE key_id=? LIMIT 1`, keyID).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

// OnlyFrom reports whether dev is the only device that announces entries sealed
// with this key.
func (s *Store) OnlyFrom(dev identity.DeviceID, keyID []byte) (bool, error) {
	var its, others bool
	err := s.db.QueryRow(`SELECT EXISTS (SELECT 1 FROM remote WHERE key_id=?1 AND device=?2), EXISTS (SELECT 1 FROM remote WHERE key_id=?1 AND device<>?2)`,
		keyID, dev[:]).Scan(&its, &others)
	return its && !others, err
}

// Retired lists the retired key IDs.
func (s *Store) Retired() ([][]byte, error) {
	rows, err := s.db.Query(`SELECT key_id FROM retired ORDER BY key_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out [][]byte
	for rows.Next() {
		var b []byte
		if err := rows.Scan(&b); err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

// storeClock is part of the date in blocks.unref_at of a block that a collection
// has found unused: the rest is the time it was then by the clock of the store
// (index.Clock). A smaller number is the clock of the computer when the block
// was stored or lost its last use, which may be wrong: it only says that no
// collection has seen the block unused since. An earlier version, which reads
// all of them as such dates, deletes none of those.
const storeClock = 1 << 40

// GC deletes the blocks no entry has referenced for retention, the files that
// a purge or an earlier GC left behind, and stale temporary files. It returns
// the number of blocks deleted.
func (s *Store) GC(now time.Time, retention time.Duration) (int, error) {
	err := s.update(func(tx *sql.Tx) error {
		clock, err := index.ReadClock(tx, now)
		if err != nil {
			return err
		}
		if err := clock.Save(tx); err != nil {
			return err
		}
		earliest, latest := clock.Found(retention)
		if _, err := tx.Exec(`UPDATE blocks SET unref_at = ?1 + min(max(coalesce(unref_at, ?3), ?2), ?3)
			WHERE coalesce(unref_at, 0) < ?1 AND NOT EXISTS (SELECT 1 FROM refs WHERE refs.id=blocks.id)`,
			storeClock, earliest, latest); err != nil {
			return err
		}
		return forgetBlocks(tx, ` AND unref_at <= ?`, storeClock+clock.Now-int64(retention/time.Second))
	})
	if err != nil {
		return 0, err
	}
	n, err := s.deleteForgotten()
	s.sweepTemporary()
	return n, err
}

// sweepTemporary deletes the temporary files that a stop left behind: nothing
// is being written while files is held.
func (s *Store) sweepTemporary() {
	s.files.Lock()
	defer s.files.Unlock()
	entries, err := s.fs.ReadDir("tmp")
	if err != nil || s.staged.Load() > 0 {
		return // the next collection tries again
	}
	for _, e := range entries {
		s.fs.Remove(path.Join("tmp", e.Name()))
	}
}

// Counts summarizes a store. Damaged: blocks in use that the disk lost or
// altered.
type Counts struct {
	Entries, Deleted, Blocks, Needed, Damaged int
	Bytes, NeededBytes                        int64
}

// HasNeeds reports whether an entry is needed.
func (s *Store) HasNeeds() (bool, error) {
	var has bool
	err := s.db.QueryRow(`SELECT EXISTS(SELECT 1 FROM need)`).Scan(&has)
	return has, err
}

// Counts computes a summary.
func (s *Store) Counts() (Counts, error) {
	var c Counts
	var del sql.NullInt64
	if err := s.db.QueryRow(`SELECT COUNT(*), SUM(deleted) FROM entries`).Scan(&c.Entries, &del); err != nil {
		return c, err
	}
	c.Deleted = int(del.Int64)
	var bytesSum sql.NullInt64
	if err := s.db.QueryRow(`SELECT COUNT(*), SUM(size) FROM blocks`).Scan(&c.Blocks, &bytesSum); err != nil {
		return c, err
	}
	c.Bytes = bytesSum.Int64
	var needBytes sql.NullInt64
	if err := s.db.QueryRow(`SELECT COUNT(*), SUM(bytes) FROM need`).Scan(&c.Needed, &needBytes); err != nil {
		return c, err
	}
	c.NeededBytes = needBytes.Int64
	err := s.db.QueryRow(`SELECT COUNT(*) FROM damaged WHERE EXISTS (SELECT 1 FROM refs WHERE refs.id=damaged.id)`).Scan(&c.Damaged)
	return c, err
}
