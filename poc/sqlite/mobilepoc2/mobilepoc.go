// Package mobilepoc is a phase 0 experiment: a gomobile-bound function that
// opens an SQLite database (ncruces/go-sqlite3: SQLite compiled to WebAssembly, run by wazero) in a
// directory provided by the Android app.
package mobilepoc

import (
	"database/sql"
	"fmt"
	"path/filepath"

	_ "github.com/ncruces/go-sqlite3/driver"
)

// Check opens dir/poc.db, writes a row, reads it back and reports the
// SQLite version. It returns an error string instead of panicking.
func Check(dir string) string {
	db, err := sql.Open("sqlite3", "file:"+filepath.Join(dir, "poc.db")+"?_pragma=journal_mode(WAL)")
	if err != nil {
		return "open: " + err.Error()
	}
	defer db.Close()
	if _, err := db.Exec(`CREATE TABLE IF NOT EXISTS f(k TEXT PRIMARY KEY, v INTEGER)`); err != nil {
		return "create: " + err.Error()
	}
	if _, err := db.Exec(`INSERT INTO f VALUES ('n', 1) ON CONFLICT(k) DO UPDATE SET v = v + 1`); err != nil {
		return "insert: " + err.Error()
	}
	var n int
	var ver string
	if err := db.QueryRow(`SELECT v, sqlite_version() FROM f WHERE k='n'`).Scan(&n, &ver); err != nil {
		return "select: " + err.Error()
	}
	return fmt.Sprintf("ok sqlite=%s opens=%d", ver, n)
}
