package index

import (
	"database/sql"
	"errors"
	"time"
)

// A name that the other devices have deleted, and that this one has no entry
// for, waits here until the engine has looked for it on the disk. Since when
// is kept: what was put there later was made after the deletion.

// PutUnheld has name wait from now on, unless it already does.
func (t *Tx) PutUnheld(name string, now time.Time) error {
	_, err := t.tx.Exec(`INSERT OR IGNORE INTO unheld(name, since) VALUES (?,?)`, name, now.UnixNano())
	return err
}

// ForgetUnheld ends the wait of name.
func (t *Tx) ForgetUnheld(name string) error {
	_, err := t.tx.Exec(`DELETE FROM unheld WHERE name=?`, name)
	return err
}

// Unheld returns the names that wait after one and up to another, in the order
// of the names, with their local entry (nil if there is one no more) and the
// remote ones.
func (t *Tx) Unheld(after, last string) ([]NeededEntry, error) {
	return scanNeeded(t.tx.Query(`SELECT u.name, l.fi, r.device, r.fi,
			EXISTS(SELECT 1 FROM sealed s WHERE s.device=r.device AND s.name=r.name)
		FROM unheld u LEFT JOIN remote r ON r.name = u.name LEFT JOIN local l ON l.name = u.name
		WHERE u.name > ? AND u.name <= ? ORDER BY u.name, r.device`, after, last))
}

// UnheldSince returns when the deletion of a name that waits became known, 0
// for a name that does not wait.
func (d *DB) UnheldSince(name string) (int64, error) {
	var since int64
	err := d.db.QueryRow(`SELECT since FROM unheld WHERE name=?`, name).Scan(&since)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return since, err
}

// UnheldNames returns up to limit names that wait, after the given one, in the
// order of the names.
func (d *DB) UnheldNames(after string, limit int) ([]string, error) {
	return scanNames(d.db.Query(`SELECT name FROM unheld WHERE name > ? ORDER BY name LIMIT ?`, after, limit))
}
