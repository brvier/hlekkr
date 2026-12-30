package vault

import (
	"cmp"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"os"
	"path"
	"slices"
	"time"

	"hlekkr/core/index"
	"hlekkr/core/protocol/pb"
)

// A batch is recorded once it has this many entries or blocks, or this many
// bytes, or when this long has passed since the last one.
const (
	batchItems = 100
	batchBytes = 32 << 20
	batchTime  = 2 * time.Second
)

// fewDirs is how many directories are synced one at a time. For more, syncing
// the whole filesystem costs less, where that can be done.
const fewDirs = 15

// batch gathers the blocks and the entries that a pull receives, to record
// them together: a disk takes as long to write the name of one small file, or
// one line of the database, as those of a hundred. Until then they are as if
// they had not come: a node that stops asks for them again.
type batch struct {
	store    *Store
	blocks   []stagedBlock   // in tmp, their content on the disk
	has      map[string]bool // their IDs
	entries  []Candidate     // whose blocks are in the store or in the batch
	size     int64           // of the blocks
	recorded time.Time       // the last time
	stored   int             // how many blocks were recorded in all
}

// stagedBlock is a block received for an entry, or, without one, to replace a
// damaged block.
type stagedBlock struct {
	BlockRef
	entry *pb.Envelope
}

func newBatch(s *Store, now time.Time) *batch {
	return &batch{store: s, has: map[string]bool{}, recorded: now}
}

// due tells whether it is time to record what was received.
func (b *batch) due(now time.Time) bool {
	return max(len(b.blocks), len(b.entries)) >= batchItems || b.size >= batchBytes || now.Sub(b.recorded) >= batchTime
}

// hasBlock is Store.HasBlock, for the blocks of the batch too.
func (b *batch) hasBlock(id []byte) (bool, error) {
	if b.has[string(id)] {
		return true, nil
	}
	return b.store.HasBlock(id)
}

// putBlock adds an encrypted block after checking that it matches its ID. A
// failure of the storage itself is an ErrStorage.
func (b *batch) putBlock(id, data []byte, entry *pb.Envelope) error {
	if !isBlock(data, id) || len(data) > MaxBlockSize {
		return errors.New("encrypted block does not match its ID")
	}
	if b.has[string(id)] {
		return nil
	}
	if err := b.store.stage(id, data); err != nil {
		return fmt.Errorf("%w: %w", ErrStorage, err)
	}
	b.blocks = append(b.blocks, stagedBlock{BlockRef{ID: id, Size: uint32(len(data))}, entry})
	b.has[string(id)] = true
	b.size += int64(len(data))
	return nil
}

// record makes the blocks and the entries of the batch part of the store, and
// empties it. It returns how many entries were adopted, and why the others
// were not: an ErrStorage is the doing of the disk.
func (b *batch) record(now time.Time) (adopted int, err error) {
	s, blocks, entries := b.store, b.blocks, b.entries
	b.blocks, b.has, b.entries, b.size, b.recorded = nil, map[string]bool{}, nil, 0, now
	if len(blocks)+len(entries) == 0 {
		return 0, nil
	}
	s.files.RLock()
	defer s.files.RUnlock()
	placed, refused := s.place(blocks)
	if len(placed) < len(blocks) {
		for _, l := range blocks { // those that were placed have no such file
			s.fs.Remove(stagedPath(l.ID)) // on a full disk, the others count
		}
	}
	s.staged.Add(-int64(len(blocks)))
	if refused != nil {
		refused = fmt.Errorf("%w: %w", ErrStorage, refused)
	}
	var stored int
	var left error
	err = s.number(func(tx *sql.Tx, n *index.Numbers) error {
		adopted, stored, left = 0, 0, nil
		for _, l := range placed {
			if ok, err := l.wanted(tx); err != nil {
				return err
			} else if !ok {
				continue // the purge that has just come deletes its file
			}
			if err := recordBlock(tx, l.BlockRef, now); err != nil {
				return err
			}
			stored++
		}
		for _, c := range entries {
			switch err := adopt(tx, n, c.File, c.Envelope, now); {
			case err == nil:
				adopted++
			case errors.Is(err, errNotNewer) || errors.Is(err, errRetiredKey) || errors.Is(err, errBlockMissing):
				left = err
			default:
				return err
			}
		}
		return nil
	})
	if err != nil {
		return 0, fmt.Errorf("%w: %w", ErrStorage, err)
	}
	b.stored += stored
	return adopted, cmp.Or(refused, left)
}

// wanted tells whether the store still takes a block: a purge may have come
// since it was asked for, and what a retired key opens does not stay.
func (l stagedBlock) wanted(tx *sql.Tx) (ok bool, err error) {
	if l.entry == nil {
		err = tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM blocks WHERE id=?)`, l.ID).Scan(&ok)
		return ok, err
	}
	reason, err := refusedKey(tx, l.entry)
	return reason == "", err
}

func stagedPath(id []byte) string { return path.Join("tmp", hex.EncodeToString(id)) }

// stage writes a block under a temporary name, its content on the disk.
func (s *Store) stage(id, data []byte) (err error) {
	s.files.RLock()
	defer s.files.RUnlock()
	tmp := stagedPath(id)
	f, err := s.fs.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			s.fs.Remove(tmp) // on a full disk, what was written of it counts
		}
	}()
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
	s.staged.Add(1)
	return nil
}

// place gives staged blocks their names and makes these durable. It returns
// the blocks that have one: those the store still takes, up to the first that
// the disk refuses. A node that stops between here and recordBlock leaves files
// that nobody may ask for again: noted first, they are deleted as those of
// forgotten blocks are.
func (s *Store) place(blocks []stagedBlock) (placed []stagedBlock, err error) {
	if len(blocks) == 0 {
		return nil, nil
	}
	var wanted []stagedBlock
	err = s.update(func(tx *sql.Tx) error {
		wanted = nil
		for _, l := range blocks {
			if ok, err := l.wanted(tx); err != nil {
				return err
			} else if !ok {
				continue
			}
			if _, err := tx.Exec(`INSERT OR IGNORE INTO doomed(id) VALUES (?)`, l.ID); err != nil {
				return err
			}
			wanted = append(wanted, l)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	dirs := map[string]bool{}
	for _, l := range wanted {
		final := blockPath(l.ID)
		dir := path.Dir(final)
		if err = s.fs.MkdirAll(dir, 0o700); err != nil {
			break
		}
		if err = s.fs.Rename(stagedPath(l.ID), final); err != nil {
			break
		}
		dirs[dir] = true
		placed = append(placed, l)
	}
	if err := s.syncDirs(slices.Sorted(maps.Keys(dirs))); err != nil {
		return nil, err
	}
	return placed, err
}

// syncDirs makes durable the names in some directories of blocks, and theirs.
func (s *Store) syncDirs(dirs []string) error {
	// An error of the whole, which may come from anything else on the same
	// disk, says nothing of these.
	if len(dirs) > fewDirs && s.fs.SyncAll() == nil {
		return nil
	}
	for _, dir := range dirs {
		if err := s.fs.SyncFile(dir); err != nil {
			return err
		}
	}
	return s.fs.SyncDir("blocks") // for a Mac's disk, the end of all of them
}

// recordBlock makes a block whose file is durable one of the store.
func recordBlock(tx *sql.Tx, b BlockRef, now time.Time) error {
	if _, err := tx.Exec(`INSERT OR IGNORE INTO blocks(id, size, unref_at) VALUES (?,?,?)`, b.ID, b.Size, now.Unix()); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM damaged WHERE id=?`, b.ID); err != nil {
		return err
	}
	_, err := tx.Exec(`DELETE FROM doomed WHERE id=?`, b.ID)
	return err
}

// adopt makes a remote entry the kept entry of its file ID. Every block must
// be stored already, and its key still accepted: a purge may have come while
// the blocks were being fetched. An entry that is refused changes nothing.
func adopt(tx *sql.Tx, n *index.Numbers, sf *pb.SealedFile, env *pb.Envelope, now time.Time) error {
	local, err := localVersion(tx, env.FileId)
	if err != nil {
		return err
	}
	if !newer(env.Version, local) {
		return errNotNewer
	}
	if reason, err := refusedKey(tx, env); err != nil {
		return err
	} else if reason != "" {
		return errRetiredKey
	}
	for _, b := range env.Blocks {
		if _, ok, err := recordedBlock(tx, b.Id); err != nil {
			return err
		} else if !ok {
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
	seq, err := n.Next(tx)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(`INSERT INTO entries(file_id, sequence, key_id, generation, version, deleted, envelope, sealed)
		VALUES (?,?,?,?,?,?,?,?) ON CONFLICT(file_id) DO UPDATE SET sequence=excluded.sequence, key_id=excluded.key_id,
		generation=excluded.generation, version=excluded.version, deleted=excluded.deleted,
		envelope=excluded.envelope, sealed=excluded.sealed`,
		env.FileId, int64(seq), env.KeyId, env.Generation, vectorBytes(env.Version), env.Deleted, sf.Envelope, sf.Sealed); err != nil {
		return err
	}
	if err := putSequence(tx, seq); err != nil {
		return err
	}
	return refreshNeed(tx, env.FileId)
}
