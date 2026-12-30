package node

import (
	"database/sql"
	"os"
	"path/filepath"
	"testing"
	"time"

	"hlekkr/core/config"
)

// A device that has no room left to record what it encrypts for an untrusted
// node sends nothing to it, and says so. The backup goes on by itself once
// there is room.
func TestBackupThatCannotBeRecordedIsShown(t *testing.T) {
	a, node := newBackup(t, config.Folder{ID: "docs"})
	exec := func(query string) {
		t.Helper()
		db, err := sql.Open("sqlite3", "file:"+a.dbPath("docs")+"?_pragma=busy_timeout(10000)")
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		if _, err := db.Exec(query); err != nil {
			t.Fatal(err)
		}
	}
	write := func(name string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(a.dir, "folders", "docs", name), []byte(name), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := a.Rescan("docs"); err != nil {
			t.Fatal(err)
		}
	}
	shown := func() bool {
		for _, p := range a.Status().Problems {
			if p.Kind == "folder-error" && p.Folder == "docs" && p.Device == node.ID().String() && p.Level == StateError {
				return true
			}
		}
		return false
	}

	exec(`CREATE TRIGGER full_disk BEFORE INSERT ON vault_blocks BEGIN SELECT RAISE(ABORT, 'database or disk is full'); END`)
	write("one.txt")
	waitFor(t, "the problem", 30*time.Second, shown)
	if st, err := node.Folder("docs"); err != nil || st.Vault.Entries != 1 || st.Vault.Needed != 0 {
		t.Fatalf("the node was told of a file it cannot get: %+v (%v)", st.Vault, err)
	}
	exec(`DROP TRIGGER full_disk`)
	write("two.txt")
	waitFor(t, "every file on the node", 30*time.Second, func() bool {
		st, err := node.Folder("docs")
		return err == nil && st.Vault.Entries == 3 && st.Vault.Needed == 0
	})
	if shown() {
		t.Fatal("still shown once the files went")
	}
}
