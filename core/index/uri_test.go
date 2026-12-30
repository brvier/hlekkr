package index

import (
	"os"
	"path/filepath"
	"testing"

	"hlekkr/core/protocol/pb"
)

// TestStateDirectoryWithAnyName: the databases of two folders are two files,
// in the directory they were asked for, whatever its name is. SQLite reads a
// path as a URI: "#" and "?" end it, "%" starts an escape.
func TestStateDirectoryWithAnyName(t *testing.T) {
	for _, dir := range []string{"plain", "with#sharp", "with?mark", "with%20escape", "with%percent", "with space"} {
		t.Run(dir, func(t *testing.T) {
			root := t.TempDir()
			state := filepath.Join(root, "state "+dir)
			if err := os.Mkdir(state, 0o700); err != nil {
				t.Fatal(err)
			}
			var dbs []*DB
			for _, name := range []string{"one.db", "two.db"} {
				db, err := Open(filepath.Join(state, name), Options{Synchronous: "OFF"})
				if err != nil {
					t.Fatalf("%s: %v", name, err)
				}
				defer db.Close()
				dbs = append(dbs, db)
				if _, err := os.Stat(filepath.Join(state, name)); err != nil {
					t.Errorf("%s is not where it was asked for: %v", name, err)
				}
			}
			err := dbs[0].Update(func(tx *Tx) error {
				return tx.PutLocal(&pb.FileInfo{Name: "doc", Type: pb.FileType_FILE, Version: &pb.Vector{Counters: []*pb.Counter{{Id: 1, Value: 1}}}})
			})
			if err != nil {
				t.Fatal(err)
			}
			if fi, err := dbs[1].Local("doc"); err != nil || fi != nil {
				t.Errorf("the index of a folder has the file of another one: %v %v", fi, err)
			}
			left, _ := os.ReadDir(root)
			if len(left) != 1 {
				t.Errorf("files beside the state directory: %v", left)
			}
		})
	}
}
