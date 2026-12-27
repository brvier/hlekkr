package vault

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path"
	"sync"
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
	mu      sync.Mutex // serializes write transactions, protects seq
	indexID []byte
	seq     uint64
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
	q.Add("_pragma", "busy_timeout(10000)")
	sqldb, err := sql.Open("sqlite3", "file:"+dbPath+"?"+q.Encode())
	if err != nil {
		return nil, err
	}
	sqldb.SetMaxOpenConns(1)
	if _, err := sqldb.Exec(storeSchema); err != nil {
		sqldb.Close()
		return nil, fmt.Errorf("vault schema: %w", err)
	}
	s := &Store{folder: folder, db: sqldb, fs: blocks}
	if err := s.loadMeta(); err != nil {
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

func (s *Store) loadMeta() error {
	var v []byte
	err := s.db.QueryRow(`SELECT value FROM meta WHERE key='schema'`).Scan(&v)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		id := make([]byte, 8)
		if _, err := rand.Read(id); err != nil {
			return err
		}
		if _, err := s.db.Exec(`INSERT INTO meta(key,value) VALUES ('schema',?),('index_id',?),('floor',?)`,
			[]byte{storeSchemaVersion}, id, []byte{0, 0, 0, 0}); err != nil {
			return err
		}
	case err != nil:
		return err
	case len(v) != 1 || v[0] != storeSchemaVersion:
		return fmt.Errorf("vault: unsupported schema version %v", v)
	}
	if err := s.db.QueryRow(`SELECT value FROM meta WHERE key='index_id'`).Scan(&s.indexID); err != nil {
		return err
	}
	var seq sql.NullInt64
	if err := s.db.QueryRow(`SELECT MAX(sequence) FROM entries`).Scan(&seq); err != nil {
		return err
	}
	s.seq = uint64(seq.Int64)
	return nil
}

// Close closes the database.
func (s *Store) Close() error { return s.db.Close() }

// Folder is the folder this store keeps.
func (s *Store) Folder() string { return s.folder }

// IndexID identifies this store's index (as index.DB.IndexID).
func (s *Store) IndexID() []byte { return bytes.Clone(s.indexID) }

// Sequence is the highest local sequence number.
func (s *Store) Sequence() uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.seq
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

// LocalSince returns up to limit entries with a sequence above seq, in
// sequence order, as they are sent to trusted devices.
func (s *Store) LocalSince(seq uint64, limit int) ([]*pb.SealedFile, error) {
	rows, err := s.db.Query(`SELECT sequence, envelope, sealed FROM entries WHERE sequence > ? ORDER BY sequence LIMIT ?`, int64(seq), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*pb.SealedFile
	for rows.Next() {
		var q int64
		sf := &pb.SealedFile{}
		if err := rows.Scan(&q, &sf.Envelope, &sf.Sealed); err != nil {
			return nil, err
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
	if err := fn(tx); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	committed = true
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

// PutRemote stores entries announced by trusted device dev and records the
// highest sequence received. An entry with an invalid envelope, a retired
// key or a generation below the purge floor is refused (and reported).
func (s *Store) PutRemote(dev identity.DeviceID, indexID []byte, files []*pb.SealedFile) ([]Rejected, error) {
	var rejected []Rejected
	err := s.update(func(tx *sql.Tx) error {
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
		floor, err := floorOf(tx)
		if err != nil {
			return err
		}
		for _, sf := range files {
			maxSeq = max(maxSeq, int64(sf.Sequence))
			env, err := ParseEnvelope(s.folder, sf)
			if err != nil {
				rejected = append(rejected, Rejected{sf.Sequence, err.Error()})
				continue
			}
			retired, err := isRetired(tx, env.KeyId)
			if err != nil {
				return err
			}
			if retired || env.Generation < floor {
				rejected = append(rejected, Rejected{sf.Sequence, "sealed with a retired folder key"})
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
		_, err = tx.Exec(`INSERT INTO remote_state(device, index_id, max_sequence) VALUES (?,?,?)
			ON CONFLICT(device) DO UPDATE SET index_id=excluded.index_id, max_sequence=excluded.max_sequence`,
			dev[:], indexID, maxSeq)
		return err
	})
	return rejected, err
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
	if err := rows.Close(); err != nil {
		return err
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

// HasBlock reports whether a block is stored.
func (s *Store) HasBlock(id []byte) (bool, error) {
	var n int
	err := s.db.QueryRow(`SELECT COUNT(*) FROM blocks WHERE id=?`, id).Scan(&n)
	return n > 0, err
}

// PutBlock stores an encrypted block after checking it matches its ID. The
// block is durable before it is recorded.
func (s *Store) PutBlock(id, data []byte, now time.Time) error {
	if sum := sha256.Sum256(data); !bytes.Equal(sum[:], id) || len(data) > MaxBlockSize {
		return errors.New("encrypted block does not match its ID")
	}
	if ok, err := s.HasBlock(id); err != nil || ok {
		return err
	}
	final := blockPath(id)
	tmp := path.Join("tmp", hex.EncodeToString(id))
	f, err := s.fs.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := s.fs.MkdirAll(path.Dir(final), 0o700); err != nil {
		return err
	}
	if err := s.fs.Rename(tmp, final); err != nil {
		return err
	}
	if err := s.fs.SyncDir(path.Dir(final)); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err = s.db.Exec(`INSERT OR IGNORE INTO blocks(id, size, unref_at) VALUES (?,?,?)`, id, len(data), now.Unix())
	return err
}

// ReadBlock returns a stored block, checked against its ID.
func (s *Store) ReadBlock(id []byte) ([]byte, error) {
	if ok, err := s.HasBlock(id); err != nil || !ok {
		return nil, errBlockMissing
	}
	f, err := s.fs.Open(blockPath(id))
	if err != nil {
		return nil, errBlockMissing
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, MaxBlockSize+1))
	if err != nil {
		return nil, err
	}
	if sum := sha256.Sum256(data); verifyStoredBlocks && !bytes.Equal(sum[:], id) {
		return nil, ErrCorruptBlock
	}
	return data, nil
}

// verifyStoredBlocks is false only in the malicious node built for the
// acceptance tests (build tag malicious_node): it then serves whatever its
// disk holds, and the trusted devices must catch it.
var verifyStoredBlocks = true

var errBlockMissing = errors.New("block not stored here")

// ErrCorruptBlock: a stored block no longer matches its ID (disk fault, or
// an edit by hand). It is never served.
var ErrCorruptBlock = errors.New("stored block is corrupt")

// Commit makes a remote entry the kept entry of its file ID. Every block
// must be stored already.
func (s *Store) Commit(sf *pb.SealedFile, env *pb.Envelope, now time.Time) (uint64, error) {
	var seq uint64
	err := s.update(func(tx *sql.Tx) error {
		local, err := localVersion(tx, env.FileId)
		if err != nil {
			return err
		}
		if !newer(env.Version, local) {
			return errors.New("entry is not newer than the kept one")
		}
		for _, b := range env.Blocks {
			var n int
			if err := tx.QueryRow(`SELECT COUNT(*) FROM blocks WHERE id=?`, b.Id).Scan(&n); err != nil {
				return err
			}
			if n == 0 {
				return errBlockMissing
			}
		}
		old, err := fileIDs(tx, `SELECT id FROM refs WHERE file_id=?`, env.FileId)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(`DELETE FROM refs WHERE file_id=?`, env.FileId); err != nil {
			return err
		}
		for _, b := range env.Blocks {
			if _, err := tx.Exec(`INSERT OR IGNORE INTO refs(id, file_id) VALUES (?,?)`, b.Id, env.FileId); err != nil {
				return err
			}
			if _, err := tx.Exec(`UPDATE blocks SET unref_at=NULL WHERE id=?`, b.Id); err != nil {
				return err
			}
		}
		for _, id := range old {
			if _, err := tx.Exec(`UPDATE blocks SET unref_at=? WHERE id=? AND NOT EXISTS (SELECT 1 FROM refs WHERE refs.id=blocks.id)`,
				now.Unix(), id); err != nil {
				return err
			}
		}
		seq = s.seq + 1
		if _, err := tx.Exec(`INSERT INTO entries(file_id, sequence, key_id, generation, version, deleted, envelope, sealed)
			VALUES (?,?,?,?,?,?,?,?) ON CONFLICT(file_id) DO UPDATE SET sequence=excluded.sequence, key_id=excluded.key_id,
			generation=excluded.generation, version=excluded.version, deleted=excluded.deleted,
			envelope=excluded.envelope, sealed=excluded.sealed`,
			env.FileId, int64(seq), env.KeyId, env.Generation, vectorBytes(env.Version), env.Deleted, sf.Envelope, sf.Sealed); err != nil {
			return err
		}
		return refreshNeed(tx, env.FileId)
	})
	if err != nil {
		return 0, err
	}
	s.mu.Lock()
	s.seq = max(s.seq, seq)
	s.mu.Unlock()
	return seq, nil
}

// Purge forgets every entry sealed with another key than keep, of
// generation gen or below, and their blocks; those keys are retired and gen
// becomes the lowest accepted generation (docs/CRYPTO.md §6.6). It returns
// the number of entries removed.
func (s *Store) Purge(keep []byte, gen uint32) (int, error) {
	if len(keep) != KeyIDSize || gen == 0 {
		return 0, errors.New("invalid purge request")
	}
	var removed int
	var blocks [][]byte
	err := s.update(func(tx *sql.Tx) error {
		removed, blocks = 0, nil
		cond := `key_id != ? AND generation <= ?`
		keys, err := fileIDs(tx, `SELECT DISTINCT key_id FROM entries WHERE `+cond+
			` UNION SELECT DISTINCT key_id FROM remote WHERE `+cond, keep, gen, keep, gen)
		if err != nil {
			return err
		}
		for _, k := range keys {
			if _, err := tx.Exec(`INSERT OR IGNORE INTO retired(key_id) VALUES (?)`, k); err != nil {
				return err
			}
		}
		ids, err := fileIDs(tx, `SELECT file_id FROM entries WHERE `+cond, keep, gen)
		if err != nil {
			return err
		}
		remoteIDs, err := fileIDs(tx, `SELECT file_id FROM remote WHERE `+cond, keep, gen)
		if err != nil {
			return err
		}
		for _, id := range ids {
			if _, err := tx.Exec(`DELETE FROM refs WHERE file_id=?`, id); err != nil {
				return err
			}
		}
		res, err := tx.Exec(`DELETE FROM entries WHERE `+cond, keep, gen)
		if err != nil {
			return err
		}
		n, _ := res.RowsAffected()
		removed = int(n)
		if _, err := tx.Exec(`DELETE FROM remote WHERE `+cond, keep, gen); err != nil {
			return err
		}
		floor, err := floorOf(tx)
		if err != nil {
			return err
		}
		if gen > floor {
			fb := []byte{byte(gen >> 24), byte(gen >> 16), byte(gen >> 8), byte(gen)}
			if _, err := tx.Exec(`UPDATE meta SET value=? WHERE key='floor'`, fb); err != nil {
				return err
			}
		}
		for _, id := range append(ids, remoteIDs...) {
			if err := refreshNeed(tx, id); err != nil {
				return err
			}
		}
		// Blocks no entry references any more are readable with the
		// retired key: they go now, not after the retention.
		if blocks, err = fileIDs(tx, `SELECT id FROM blocks WHERE NOT EXISTS (SELECT 1 FROM refs WHERE refs.id=blocks.id)`); err != nil {
			return err
		}
		for _, b := range blocks {
			if _, err := tx.Exec(`DELETE FROM blocks WHERE id=?`, b); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	for _, b := range blocks {
		s.fs.Remove(blockPath(b))
	}
	return removed, nil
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

// GC deletes the blocks no entry has referenced for retention, and removes
// stale temporary files. It returns the number of blocks deleted.
func (s *Store) GC(now time.Time, retention time.Duration) (int, error) {
	var gone [][]byte
	err := s.update(func(tx *sql.Tx) error {
		if _, err := tx.Exec(`UPDATE blocks SET unref_at=? WHERE unref_at IS NULL AND NOT EXISTS (SELECT 1 FROM refs WHERE refs.id=blocks.id)`,
			now.Unix()); err != nil {
			return err
		}
		var err error
		gone, err = fileIDs(tx, `SELECT id FROM blocks WHERE unref_at IS NOT NULL AND unref_at < ?
			AND NOT EXISTS (SELECT 1 FROM refs WHERE refs.id=blocks.id)`, now.Add(-retention).Unix())
		if err != nil {
			return err
		}
		for _, b := range gone {
			if _, err := tx.Exec(`DELETE FROM blocks WHERE id=?`, b); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	for _, b := range gone {
		s.fs.Remove(blockPath(b))
	}
	if entries, err := s.fs.ReadDir("tmp"); err == nil {
		for _, e := range entries {
			if now.Sub(e.ModTime()) > time.Hour {
				s.fs.Remove(path.Join("tmp", e.Name()))
			}
		}
	}
	return len(gone), nil
}

// Counts summarizes a store.
type Counts struct {
	Entries, Deleted, Blocks, Needed int
	Bytes, NeededBytes               int64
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
	return c, nil
}
