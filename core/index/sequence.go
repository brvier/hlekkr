package index

import (
	"cmp"
	"crypto/rand"
	"database/sql"
	"errors"
	"slices"

	"hlekkr/core/identity"
	"hlekkr/core/protocol/pb"
)

// A device that received an index up to a number only asks for what comes
// after it: under one index ID, a number must never be given to two entries.
// A database can go back in time, though: a backup is put back, or a power
// cut takes away writes that were thought to be on the disk. The numbers
// given since would be given again, and what is written under them would
// never reach the devices that already have them.
//
// So the numbers of each run begin at the clock, after those of any earlier
// run, forgotten ones included. Those left out are recorded: a device that
// received one of them, or one that is still to come, shows that the
// database went back (docs/PROTOCOL.md).

// Numbers gives the sequence numbers of an index. It is a value: a
// transaction works on a copy, kept when it commits.
type Numbers struct {
	ID   []byte // of the index
	Last uint64 // the last number given
	// opened is the clock when the index was opened, in microseconds: more
	// than it can have given numbers since it began. first is the first
	// number given since it was opened, 0 when there is none.
	opened, first uint64
	// since is the first number given, or to give, after the database went
	// back in time, 0 while nothing shows that it did; oldest is the least
	// value that a counter of this device can have taken from then on.
	since, oldest uint64
	// renewed: the index got a new ID since it was opened.
	renewed bool
}

// NumbersSchema is the table of the numbers left out: those between after
// and next were never given.
const NumbersSchema = `CREATE TABLE IF NOT EXISTS left_out (after INTEGER PRIMARY KEY, next INTEGER NOT NULL);`

// NewNumbers continues after last, for an index opened now.
func NewNumbers(id []byte, last uint64, opts Options) Numbers {
	return Numbers{ID: id, Last: last, opened: uint64(max(opts.now().UnixMicro(), 0))}
}

// Next gives the next number.
func (n *Numbers) Next(tx *sql.Tx) (uint64, error) {
	next := n.Last + 1
	if n.first == 0 {
		if n.opened > next {
			next = n.opened
			if _, err := tx.Exec(`INSERT OR REPLACE INTO left_out(after, next) VALUES (?,?)`, int64(n.Last), int64(next)); err != nil {
				return 0, err
			}
		}
		n.first = next
	}
	n.Last = next
	return next, nil
}

// Renew gives the index a new ID, of which no device received anything yet.
func (n *Numbers) Renew(tx *sql.Tx) error {
	id := make([]byte, 8)
	if _, err := rand.Read(id); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM left_out`); err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE meta SET value=? WHERE key='index_id'`, id); err != nil {
		return err
	}
	n.ID, n.renewed, n.since = id, true, 0
	return nil
}

// querier is a database or a transaction.
type querier interface {
	QueryRow(query string, args ...any) *sql.Row
}

// Lost reports whether a device received a number that this index did not
// give, as far as it remembers: it went back in time. It then stays so, for
// Renew, whatever numbers are given meanwhile.
//
// Once per opening: a database only goes back while it is closed, and the
// word of a device is not enough to have everything sent again and again.
func (n *Numbers) Lost(q querier, received uint64) (bool, error) {
	switch {
	case n.renewed:
		return false, nil
	case n.since > 0:
		return true, nil
	case received > n.Last:
		// Nothing was given since, or the clock is late: nothing then tells
		// the counters given since from the others.
		n.since, n.oldest = cmp.Or(n.first, n.Last+1), 1
		return true, nil
	}
	var next int64
	err := q.QueryRow(`SELECT next FROM left_out WHERE after < ? ORDER BY after DESC LIMIT 1`, int64(received)).Scan(&next)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil || uint64(next) <= received {
		return false, err
	}
	// A counter given since then holds a later second.
	n.since, n.oldest = uint64(next), uint64(next)/1e6
	return true, nil
}

// WentBack reports whether a device showed that the database went back in
// time (Lost), and the index did not get a new ID since.
func (n Numbers) WentBack() bool { return n.since > 0 }

// Lost reports whether a device that received this index up to a number shows
// that the database went back in time (Renew).
func (d *DB) Lost(received uint64) (bool, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	n := *d.numbers.Load()
	lost, err := n.Lost(d.db, received)
	d.numbers.Store(&n)
	return lost, err
}

// Renew makes a new index of a database that went back in time, once Lost has
// told so: with a new ID, the other devices ask for all of it. It reports
// whether there was a reason to.
//
// The versions that this device, me, gave since then need more care. It has
// forgotten those it had given before: such a version would pass for a change
// made to what the others received meanwhile, and replace it without a
// conflict. It is therefore moved to the counter of the new index: concurrent
// with whatever was forgotten, both contents are kept.
func (d *DB) Renew(me identity.DeviceID) (renewed bool, err error) {
	err = d.Update(func(t *Tx) error {
		since, oldest, old := t.numbers.since, t.numbers.oldest, CounterID(me, t.numbers.ID)
		if renewed = t.numbers.WentBack(); !renewed {
			return nil
		}
		if err := t.numbers.Renew(t.tx.Tx); err != nil {
			return err
		}
		return t.recount(since, old, CounterID(me, t.numbers.ID), oldest)
	})
	return renewed && err == nil, err
}

// recount moves to another counter what the local entries numbered from since
// on hold under one, from a value on.
func (t *Tx) recount(since, from, to, oldest uint64) error {
	for {
		page, err := localPageOf(t.tx.Query(`SELECT fi FROM local WHERE sequence >= ? ORDER BY sequence LIMIT ?`, int64(since), localPage))
		if err != nil || len(page) == 0 {
			return err
		}
		for _, fi := range page {
			since = fi.Sequence + 1
			n := Get(fi.Version, from)
			if n < oldest || fi.Invalid {
				continue
			}
			fi.Version.Counters = slices.DeleteFunc(fi.Version.Counters, func(c *pb.Counter) bool { return c.Id == from })
			fi.Version.Counters = append(fi.Version.Counters, &pb.Counter{Id: to, Value: n})
			Normalize(fi.Version)
			b, err := marshal(fi)
			if err != nil {
				return err
			}
			if _, err := t.tx.Exec(`UPDATE local SET fi=? WHERE name=?`, b, fi.Name); err != nil {
				return err
			}
			if err := t.markDirty(fi.Name); err != nil {
				return err
			}
		}
	}
}
