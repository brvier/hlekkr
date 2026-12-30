package config

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func write(t *testing.T, path, text string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

func read(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func load(t *testing.T, path string) *Config {
	t.Helper()
	c, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// TestSaveKeepsManualEdit: a file edited since it was read is not replaced,
// whoever writes: the configuration, or a copy of it with a change.
func TestSaveKeepsManualEdit(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	write(t, path, "[device]\nname = \"laptop\"\n")
	c := load(t, path)
	if c.Edited(path) {
		t.Fatal("edited, just after it was read")
	}
	for _, name := range []string{"first", "second"} {
		c = c.Clone()
		c.Device.Name = name
		if err := c.Save(path); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
	edited := read(t, path) + "\n# my own line\n"
	write(t, path, edited)
	if err := c.Save(path); !errors.Is(err, ErrChanged) || !c.Edited(path) {
		t.Fatalf("saved over an edit: %v, edited %v", err, c.Edited(path))
	}
	if read(t, path) != edited {
		t.Fatalf("the edit is lost: %s", read(t, path))
	}
	if left, _ := filepath.Glob(filepath.Join(filepath.Dir(path), ".config-*")); len(left) != 0 {
		t.Fatalf("temporary files left: %v", left)
	}

	// Read again, the edited file is the one to replace.
	c = load(t, path)
	c.Device.Name = "third"
	if err := c.Save(path); err != nil {
		t.Fatal(err)
	}
	// A file that is gone holds no edit.
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := c.Save(path); err != nil {
		t.Fatal(err)
	}
	if got := load(t, path).Device.Name; got != "third" {
		t.Fatalf("name %q", got)
	}
}

// TestSaveNeverReplacesAnUnreadFile: a configuration made without reading the
// file that is there does not know what it would replace.
func TestSaveNeverReplacesAnUnreadFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	c := load(t, path)
	write(t, path, "[device]\nname = \"written meanwhile\"\n")
	if err := c.Save(path); !errors.Is(err, ErrChanged) {
		t.Fatalf("%v", err)
	}
}

// TestSaveThroughLink: a configuration kept with other settings and linked
// from its usual place is written there, and stays linked.
func TestSaveThroughLink(t *testing.T) {
	for name, target := range map[string]string{
		"relative":   "../settings/app.toml",
		"absolute":   "",
		"two links":  "../settings/other",
		"no file":    "../settings/new.toml",
		"own folder": "other.toml",
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			real, link := filepath.Join(dir, "settings", "app.toml"), filepath.Join(dir, "conf", "config.toml")
			for _, d := range []string{real, link} {
				if err := os.MkdirAll(filepath.Dir(d), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			switch name {
			case "absolute":
				target = real
			case "two links":
				symlink(t, "app.toml", filepath.Join(dir, "settings", "other"))
			case "no file":
				real = filepath.Join(dir, "settings", "new.toml")
			case "own folder":
				real = filepath.Join(dir, "conf", "other.toml")
			}
			if name != "no file" {
				write(t, real, "[device]\nname = \"laptop\"\n")
			}
			symlink(t, target, link)
			c := load(t, link)
			c.Device.Name = "renamed"
			for range 2 {
				if err := c.Save(link); err != nil {
					t.Fatal(err)
				}
			}
			if got, err := os.Readlink(link); err != nil || got != target {
				t.Errorf("the link is now %q, %v", got, err)
			}
			if !strings.Contains(read(t, real), "renamed") {
				t.Errorf("not written where the link leads")
			}
		})
	}
	loop := filepath.Join(t.TempDir(), "config.toml")
	symlink(t, "config.toml", loop)
	if err := (&Config{}).Save(loop); err == nil {
		t.Error("a link to itself: saved")
	}
}

// TestSaveThroughLinkedDirectory: ".." in a link is seen from the directory
// where the link really lies.
func TestSaveThroughLinkedDirectory(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "dotfiles", "app"), 0o700); err != nil {
		t.Fatal(err)
	}
	real := filepath.Join(dir, "dotfiles", "common.toml")
	write(t, real, "[device]\nname = \"laptop\"\n")
	symlink(t, "../common.toml", filepath.Join(dir, "dotfiles", "app", "config.toml"))
	symlink(t, filepath.Join(dir, "dotfiles", "app"), filepath.Join(dir, "conf"))
	path := filepath.Join(dir, "conf", "config.toml")
	c := load(t, path)
	c.Device.Name = "renamed"
	if err := c.Save(path); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(read(t, real), "renamed") {
		t.Error("not written where the link leads")
	}
}
