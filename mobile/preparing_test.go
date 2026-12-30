package mobile

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"

	"hlekkr/core/api"
	"hlekkr/core/config"
	"hlekkr/core/fsys"
	"hlekkr/core/node"
)

// slowDisk holds back whoever reads a video while busy is locked.
type slowDisk struct {
	busy    sync.RWMutex
	waiting atomic.Int32
}

type slowFS struct {
	fsys.FS
	disk *slowDisk
}

func (f slowFS) Open(name string) (fsys.File, error) {
	if filepath.Ext(name) == ".mp4" {
		f.disk.waiting.Add(1)
		f.disk.busy.RLock()
		f.disk.busy.RUnlock()
		f.disk.waiting.Add(-1)
	}
	return f.FS.Open(name)
}

// TestPreparingAnIndexIsWork: what goes to an untrusted node is read and
// encrypted first, and no message shows it: a synchronization does not take
// the state for the one on which the last gave up as long as it goes on.
func TestPreparingAnIndexIsWork(t *testing.T) {
	disk, dir, off := &slowDisk{}, t.TempDir(), false
	n, err := node.New(node.Options{
		Paths:     config.Paths{ConfigFile: filepath.Join(dir, "config.toml"), StateDir: filepath.Join(dir, "state")},
		Log:       slog.New(slog.DiscardHandler),
		NewDevice: &config.Device{Name: "phone", Listen: []string{"127.0.0.1:0"}, LocalDiscovery: &off},
		FS: func(root string) (fsys.FS, error) {
			fs, err := fsys.NewBasicFS(root)
			return slowFS{fs, disk}, err
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := n.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(n.Stop)
	phone := &Core{n: n, h: api.Handler(n)}

	videos := filepath.Join(dir, "videos")
	if err := os.Mkdir(videos, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(videos, "holidays.mp4"), []byte("a long one"), 0o644); err != nil {
		t.Fatal(err)
	}
	call(t, phone, "POST", "/folders", map[string]any{"id": "videos", "path": videos}, nil)
	var f struct {
		State      string
		LocalFiles int
	}
	eventually(t, "the video in the index", func() bool {
		call(t, phone, "GET", "/folders/videos", nil, &f)
		return f.LocalFiles == 1 && f.State == "idle"
	})

	disk.busy.Lock()
	free := sync.OnceFunc(disk.busy.Unlock)
	t.Cleanup(free)
	server, _ := start(t, "server", "127.0.0.1:0", nil)
	var offer struct{ Payload string }
	call(t, server, "POST", "/pairing", map[string]any{"kind": "join"}, &offer)
	call(t, phone, "POST", "/pairing/adopt", map[string]any{"payload": offer.Payload, "trust": "untrusted", "folders": []string{"videos"}}, nil)
	eventually(t, "the video to be read for the node", func() bool { return n.Model().Announcing() && disk.waiting.Load() > 0 })
	phone.gaveUp.Store(phone.state())
	if phone.still() {
		t.Error("nothing is under way, while the index of the node is prepared")
	}
	free()
	eventually(t, "nothing under way once the node has it", func() bool {
		phone.gaveUp.Store(phone.state())
		return phone.still()
	})
}
