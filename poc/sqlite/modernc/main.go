// Phase 0 experiment: open, write and read an SQLite database with the
// pure-Go modernc.org/sqlite driver (no cgo).
package main

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"

	_ "modernc.org/sqlite"
)

func main() {
	dir, _ := os.MkdirTemp("", "sqlitepoc")
	defer os.RemoveAll(dir)
	db, err := sql.Open("sqlite", "file:"+filepath.Join(dir, "t.db")+"?_pragma=journal_mode(WAL)")
	if err != nil {
		panic(err)
	}
	if _, err := db.Exec(`CREATE TABLE f(k TEXT PRIMARY KEY, v BLOB)`); err != nil {
		panic(err)
	}
	if _, err := db.Exec(`INSERT INTO f VALUES ('a', x'0102')`); err != nil {
		panic(err)
	}
	var v []byte
	if err := db.QueryRow(`SELECT v FROM f WHERE k='a'`).Scan(&v); err != nil {
		panic(err)
	}
	var ver string
	db.QueryRow(`SELECT sqlite_version()`).Scan(&ver)
	fmt.Printf("modernc ok: sqlite %s, read %x\n", ver, v)
}
