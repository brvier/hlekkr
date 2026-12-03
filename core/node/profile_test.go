package node

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"hlekkr/core/config"
	"hlekkr/core/protocol"
)

// TestManySmallFilesProfile reproduces the e2e scenario in one process, on
// the disk given by HLEKKR_PROFILE_DIR, for go test -cpuprofile.
func TestManySmallFilesProfile(t *testing.T) {
	base := os.Getenv("HLEKKR_PROFILE_DIR")
	if base == "" {
		t.Skip("set HLEKKR_PROFILE_DIR")
	}
	dir, err := os.MkdirTemp(base, "profile-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	mk := func(name string) *tnode {
		d := filepath.Join(dir, name)
		paths := config.Paths{ConfigFile: filepath.Join(d, "config.toml"), StateDir: filepath.Join(d, "state")}
		off := false
		cfg := &config.Config{Device: config.Device{Name: name, Listen: []string{"127.0.0.1:0"}, LocalDiscovery: &off}}
		cfg.Save(paths.ConfigFile)
		n, err := New(Options{Paths: paths, Log: quietLog(), DialBackoffMax: 200 * time.Millisecond,
			Session: protocol.SessionOptions{PingInterval: time.Second}})
		if err != nil {
			t.Fatal(err)
		}
		if err := n.Start(context.Background()); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(n.Stop)
		return &tnode{Node: n, dir: d, folder: filepath.Join(d, "sync")}
	}
	a, b := mk("alpha"), mk("beta")
	link(t, a, b)
	const n = 10000
	start := time.Now()
	for i := range n {
		d := filepath.Join(a.folder, fmt.Sprintf("d%02d", i%50))
		os.MkdirAll(d, 0o755)
		os.WriteFile(filepath.Join(d, fmt.Sprintf("f%05d.txt", i)), []byte(fmt.Sprintf("file %d\n", i)), 0o644)
	}
	last := 0
	for time.Since(start) < 15*time.Minute {
		st, err := b.Folder("f")
		if err == nil && st.LocalFiles == n {
			last = n
			break
		}
		if st.LocalFiles/1000 != last/1000 {
			t.Logf("%6.1fs %d files", time.Since(start).Seconds(), st.LocalFiles)
		}
		last = st.LocalFiles
		time.Sleep(200 * time.Millisecond)
	}
	t.Logf("%d files in %v", last, time.Since(start).Round(time.Second))
}
