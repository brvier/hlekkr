package index

import "time"

// Kept is something that is deleted for good once it was kept for a while.
type Kept struct {
	Name string
	// Changed is another number each time the thing under this name is not
	// the same any more: it is then kept again from the start.
	Changed int64
	// Date is when it came, by the clock of the computer.
	Date time.Time
	For  time.Duration
}

// Expired returns the names of what was kept for long enough by the clock of
// the index, which it moves forward. What it is given for the first time
// starts there, and what it is not given any more is forgotten.
//
// The names are right even with an error: nothing can be recorded on a full
// disk, and what is to be deleted makes room.
func (d *DB) Expired(now time.Time, all []Kept) (names []string, err error) {
	type since struct{ changed, date int64 }
	err = d.Update(func(t *Tx) error {
		c, err := ReadClock(t.tx, now)
		if err != nil {
			return err
		}
		known := map[string]since{}
		rows, err := t.tx.Query(`SELECT name, changed, since FROM kept`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var name string
			var s since
			if err := rows.Scan(&name, &s.changed, &s.date); err != nil {
				return err
			}
			known[name] = s
		}
		if err := rows.Err(); err != nil {
			return err
		}
		found := map[string]since{}
		for _, k := range all {
			s, ok := known[k.Name]
			delete(known, k.Name)
			if !ok || s.changed != k.Changed {
				earliest, latest := c.Found(k.For)
				s = since{k.Changed, min(max(k.Date.Unix(), earliest), latest)}
				found[k.Name] = s
			}
			if c.Now-s.date >= int64(k.For/time.Second) {
				names = append(names, k.Name)
			}
		}
		if err := c.Save(t.tx.Tx); err != nil {
			return err
		}
		for name := range known {
			if err := t.ForgetKept(name); err != nil {
				return err
			}
		}
		for name, s := range found {
			if _, err := t.tx.Exec(`INSERT OR REPLACE INTO kept(name, changed, since) VALUES (?,?,?)`, name, s.changed, s.date); err != nil {
				return err
			}
		}
		return nil
	})
	return names, err
}

// ForgetKept forgets something that was deleted: what comes back under its
// name is something else.
func (t *Tx) ForgetKept(name string) error {
	_, err := t.tx.Exec(`DELETE FROM kept WHERE name=?`, name)
	return err
}
