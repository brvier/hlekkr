package mobile

import (
	"path/filepath"
	"testing"
	"time"

	"hlekkr/core/engine"
)

// TestFoldersFollowTheAccess: when the app comes back, a folder whose access
// has changed is looked at right away. By itself, the one that was refused
// would look later and later, ten seconds after at the earliest, and the one
// that is not would go on until its next scan.
func TestFoldersFollowTheAccess(t *testing.T) {
	g, dir := &gallery{shared: "/"}, t.TempDir()
	phone := startIn(t, dir, "phone", "127.0.0.1:0", g, nil)
	call(t, phone, "POST", "/folders", map[string]any{"id": "docs", "path": filepath.Join(dir, "docs")}, nil)
	type folder struct {
		State, Error string
		LastPull     time.Time
	}
	look := func() (f folder) { call(t, phone, "GET", "/folders/docs", nil, &f); return f }
	refused := func() bool { return look().Error == engine.ErrNoAccess.Error() }
	// The access is asked for several times while a folder is at work, until
	// it has pulled: only then does it stay as it was last found.
	usedSince := func(start time.Time) func() bool {
		return func() bool { f := look(); return f.State == string(engine.StateIdle) && f.LastPull.After(start) }
	}
	eventually(t, "the first scan", usedSince(time.Time{}))
	// A slow machine may take these ten seconds for once, not every time.
	for range 5 {
		start := time.Now()
		g.withdrawn.Store(true)
		phone.CheckStorage()
		eventually(t, "the folder to be left alone", refused)
		g.withdrawn.Store(false)
		phone.CheckStorage()
		eventually(t, "the folder to be used again", usedSince(start))
		if time.Since(start) < 10*time.Second {
			return
		}
	}
	t.Error("once the access is back, the folder waits for its own next attempt")
}
