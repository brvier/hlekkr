package index

import (
	"database/sql"
	"encoding/binary"
	"errors"
	"time"
)

// What is deleted for good after a while (the trash of a folder, the blocks a
// vault has no more use for) has no other copy, and the clock of a computer
// can be wrong by years: a board without a battery starts in the past, and one
// day dated next year would be enough to delete everything at once.
//
// A database therefore counts on a clock of its own. Each clean-up moves it
// forward by the time since the previous one, a day at most and never back,
// and what it finds for the first time is dated by it, not by the computer.
// A wrong date is then worth a day at most. So is a month during which the
// device was off: things are kept for someone who will miss them, and he does
// not find out meanwhile. A device that runs an hour a day counts every day.

const (
	clockStep = int64(24 * time.Hour / time.Second)
	// clockGrace is left to what an earlier version dated by the clock of the
	// computer, whatever its age.
	clockGrace = 7 * clockStep
)

// Clock is the clock of a database at the time of a clean-up.
type Clock struct {
	Now  int64 // in seconds
	wall int64 // the clock of the computer
	// first: the database has no clock yet, an earlier version made it.
	first bool
}

// NewClock is the clock of a new database.
func NewClock(opts Options) Clock { return clockAt(opts.now()) }

func clockAt(now time.Time) Clock { return Clock{Now: now.Unix(), wall: now.Unix()} }

// Bytes is what a database keeps of its clock, in its table meta.
func (c Clock) Bytes() []byte {
	return binary.BigEndian.AppendUint64(binary.BigEndian.AppendUint64(nil, uint64(c.Now)), uint64(c.wall))
}

// ReadClock returns the clock of a database for a clean-up that takes place
// now. Save records it.
func ReadClock(q querier, now time.Time) (Clock, error) {
	c := clockAt(now)
	var b []byte
	err := q.QueryRow(`SELECT value FROM meta WHERE key='clock'`).Scan(&b)
	if errors.Is(err, sql.ErrNoRows) {
		c.first = true
		return c, nil
	}
	if err != nil {
		return c, err
	}
	if len(b) != 16 {
		return c, errors.New("index: corrupt clock")
	}
	last, wall := int64(binary.BigEndian.Uint64(b)), int64(binary.BigEndian.Uint64(b[8:]))
	c.Now = last + min(max(c.wall-wall, 0), clockStep)
	return c, nil
}

// Clock returns what the clock of the index shows, in seconds. It does not move
// it: only a clean-up does (Expired).
func (d *DB) Clock(now time.Time) (int64, error) {
	c, err := ReadClock(d.db, now)
	return c.Now, err
}

// Save records the clock.
func (c Clock) Save(tx *sql.Tx) error {
	_, err := tx.Exec(`INSERT INTO meta(key, value) VALUES ('clock',?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, c.Bytes())
	return err
}

// Found returns the earliest and the latest date that something kept for so
// long can have when a clean-up finds it for the first time. It is now, unless
// an earlier version dated it: that date is then as good as the clock of the
// computer is at this very moment.
func (c Clock) Found(kept time.Duration) (earliest, latest int64) {
	if !c.first {
		return c.Now, c.Now
	}
	return c.Now - max(int64(kept/time.Second)-clockGrace, 0), c.Now
}
