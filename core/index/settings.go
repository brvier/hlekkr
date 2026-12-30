package index

import "strings"

// What the engine keeps beside the entries: small values (SetMeta), and the
// names whose need depends on its settings.

// SetMeta is DB.SetMeta inside the transaction; nil forgets the value.
func (t *Tx) SetMeta(key string, value []byte) error { return t.setMeta(key, value) }

// MetaUnder returns the values stored under the keys that start with prefix,
// by what follows it.
func (d *DB) MetaUnder(prefix string) (map[string][]byte, error) {
	start := metaPrefix + prefix
	rows, err := d.db.Query(`SELECT key, value FROM meta WHERE key >= ? AND key < ?`, start, start+"\U0010FFFF")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string][]byte{}
	for rows.Next() {
		var key string
		var value []byte
		if err := rows.Scan(&key, &value); err != nil {
			return nil, err
		}
		out[strings.TrimPrefix(key, start)] = value
	}
	return out, rows.Err()
}

// RemoteNames returns up to limit names the other devices announced, after
// the given one, in the order of the names.
func (d *DB) RemoteNames(after string, limit int) ([]string, error) {
	return scanNames(d.db.Query(`SELECT DISTINCT name FROM remote WHERE name > ? ORDER BY name LIMIT ?`, after, limit))
}

// MarkAllDirty forces a recomputation of the need status of every name the
// other devices announced.
func (t *Tx) MarkAllDirty() error {
	_, err := t.tx.Exec(`INSERT OR IGNORE INTO dirty(name) SELECT DISTINCT name FROM remote`)
	return err
}

// MarkUnsettledDirty does the same for the names that are needed, and for
// those the other devices announced and this one knows nothing of.
func (t *Tx) MarkUnsettledDirty() error {
	_, err := t.tx.Exec(`INSERT OR IGNORE INTO dirty(name) SELECT name FROM need
		UNION SELECT name FROM remote WHERE name NOT IN (SELECT name FROM local)`)
	return err
}
