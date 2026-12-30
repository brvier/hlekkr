package index

import "time"

// The deletions this device applied lately are counted from the entries they
// left: the time of each is recorded where a live file has its change time.
// An entry that is replaced, because its file is back, stops counting on its
// own.

// deletionsIndex finds them without reading the whole table. An earlier
// version keeps it up to date.
const deletionsIndex = `CREATE INDEX IF NOT EXISTS local_deletions ON local(ctime) WHERE ctime < -1`

// DeletedAt is what PutLocalCtime records, instead of a change time, with the
// entry of a file deleted at t.
func DeletedAt(t time.Time) int64 { return -t.UnixNano() }

// DeletionsSince counts the entries recorded with DeletedAt from t on. A time
// to come counts: the clock was wrong, then or now.
func (d *DB) DeletionsSince(t time.Time) (int, error) {
	var n int
	err := d.db.QueryRow(`SELECT COUNT(*) FROM local WHERE ctime < -1 AND ctime <= ?`, DeletedAt(t)).Scan(&n)
	return n, err
}

// ForgetDeletions counts none of them any more.
func (t *Tx) ForgetDeletions() error {
	_, err := t.tx.Exec(`UPDATE local SET ctime = 0 WHERE ctime < -1`)
	return err
}
