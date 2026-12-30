package index

import "database/sql"

// IsIndex reports whether the database at path is the index of a folder. The
// entries that an untrusted node keeps for others (core/vault) are in a
// database of the same name, and they describe copies that may be the only
// ones left: before one is deleted, only what it holds tells them apart.
func IsIndex(path string) (bool, error) {
	db, err := sql.Open("sqlite3", FileURI(path)+"?mode=rw&_pragma=busy_timeout(10000)")
	if err != nil {
		return false, err
	}
	defer db.Close()
	// Refused by one package, the database of the other may have some of its
	// tables all the same. This one has the columns that its owner gave it.
	var n int
	err = db.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('remote') WHERE name='name'`).Scan(&n)
	return n > 0, err
}
