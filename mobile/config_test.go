package mobile

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"hlekkr/core/config"
)

// phoneIn starts the phone whose files are in dir as the app does, with the
// name that Android gives.
func phoneIn(t *testing.T, dir string, store *memStore) *Core {
	t.Helper()
	c, err := Start(filepath.Join(dir, "config"), filepath.Join(dir, "state"), "Pixel", store, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Stop)
	return c
}

// TestPhoneWithoutItsConfiguration: a phone that lost its configuration is
// told so, instead of getting one without any folder. The indexes stay, and the
// phone keeps its name. A phone that is new is not accused of anything.
func TestPhoneWithoutItsConfiguration(t *testing.T) {
	dir, store := t.TempDir(), &memStore{m: map[string][]byte{}}
	file := filepath.Join(dir, "config", "config.toml")
	type overview struct {
		Name     string
		Problems []struct{ Kind, Message string }
	}
	look := func(c *Core) (o overview) {
		t.Helper()
		call(t, c, "GET", "/status", nil, &o)
		return o
	}

	c := phoneIn(t, dir, store)
	if o := look(c); o.Name != "Pixel" || len(o.Problems) > 0 {
		t.Fatalf("a new phone: %+v", o)
	}
	photos := t.TempDir()
	call(t, c, "POST", "/folders", map[string]any{"id": "photos", "path": photos}, nil)
	c.Stop()
	cfg, err := config.Load(file)
	if err != nil || cfg.Device.Name != "Pixel" || cfg.Device.LocalDiscovery == nil || *cfg.Device.LocalDiscovery {
		t.Fatalf("the first change saved %+v, %v", cfg, err)
	}

	for what, lose := range map[string]func() error{
		"missing": func() error { return os.Remove(file) },
		"empty":   func() error { return os.WriteFile(file, nil, 0o600) },
	} {
		if err := lose(); err != nil {
			t.Fatal(what, err)
		}
		c = phoneIn(t, dir, store)
		o := look(c)
		if o.Name != "Pixel" || len(o.Problems) != 1 || o.Problems[0].Kind != "config-missing" || !strings.Contains(o.Problems[0].Message, "photos") {
			t.Errorf("%s: %+v", what, o)
		}
		if b, err := os.ReadFile(file); len(b) > 0 {
			t.Errorf("%s: something was written in its place: %q, %v", what, b, err)
		}
		if _, err := os.Stat(filepath.Join(dir, "state", "index", "photos.db")); errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s: the index of the folder is gone", what)
		}
		c.Stop()
		if err := errors.Join(os.RemoveAll(file), cfg.Save(file)); err != nil {
			t.Fatal(what, err)
		}
	}
}
