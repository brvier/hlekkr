package api

import (
	"context"
	"encoding/json"
	"io/fs"
	"log/slog"
	"path/filepath"
	"testing"
	"time"

	"hlekkr/core/config"
	"hlekkr/core/fsys"
	"hlekkr/core/node"
)

// slowFS is a directory on a disk that takes its time to answer.
type slowFS struct {
	fsys.FS
	awake <-chan struct{}
}

func (f slowFS) Lstat(name string) (fs.FileInfo, error) {
	<-f.awake
	return f.FS.Lstat(name)
}

// TestFolderBeingOpened: what needs a folder that is not open yet is to be asked
// again, which is not the same as asking for one that is not there.
func TestFolderBeingOpened(t *testing.T) {
	dir := t.TempDir()
	paths := config.Paths{ConfigFile: filepath.Join(dir, "config.toml"), StateDir: filepath.Join(dir, "state")}
	off := false
	cfg := &config.Config{Device: config.Device{Name: "alpha", Listen: []string{"127.0.0.1:0"}, LocalDiscovery: &off},
		Folders: []config.Folder{{ID: "f", Path: filepath.Join(dir, "f")}}}
	if err := cfg.Save(paths.ConfigFile); err != nil {
		t.Fatal(err)
	}
	awake := make(chan struct{})
	n, err := node.New(node.Options{Paths: paths, Log: slog.New(slog.DiscardHandler), StorageWait: 100 * time.Millisecond,
		FS: func(root string) (fsys.FS, error) {
			disk, err := fsys.NewBasicFS(root)
			return slowFS{disk, awake}, err
		}})
	if err != nil {
		t.Fatal(err)
	}
	if err := n.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(n.Stop)

	h := Handler(n)
	needsIt := [][2]string{
		{"GET", "/folders/f/files"},
		{"GET", "/folders/f/backup"},
		{"GET", "/folders/f/conflicts"},
		{"POST", "/folders/f/confirm-deletions"},
	}
	for _, r := range needsIt {
		code, body := ask(t, h, r[0], r[1], "")
		var e Error
		if json.Unmarshal([]byte(body), &e); code != 503 || e.Error == "" {
			t.Errorf("%s %s: %d %s, want 503 and a message", r[0], r[1], code, body)
		}
	}
	if code, body := ask(t, h, "GET", "/folders/f", ""); code != 200 {
		t.Errorf("the folder itself: %d %s", code, body)
	}
	if code, _ := ask(t, h, "GET", "/folders/none/files", ""); code != 404 {
		t.Errorf("unknown folder: %d", code)
	}

	close(awake)
	deadline := time.Now().Add(time.Minute)
	for code := 503; code == 503; time.Sleep(20 * time.Millisecond) {
		if code, _ = ask(t, h, "GET", "/folders/f/files", ""); time.Now().After(deadline) {
			t.Fatal("still not open")
		}
	}
	if code, body := ask(t, h, "GET", "/folders/f/files", ""); code != 200 {
		t.Errorf("once it is open: %d %s", code, body)
	}
}
