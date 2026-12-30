package config

import (
	"os"
	"path/filepath"
	"testing"
)

// home makes a user's directory with the files of the program at their usual
// places, and returns it with those places.
func home(t *testing.T) (string, Paths) {
	t.Helper()
	dir := t.TempDir()
	p := Paths{
		ConfigFile: filepath.Join(dir, ".config/app/config.toml"),
		StateDir:   filepath.Join(dir, ".local/state/app"),
		Socket:     filepath.Join(dir, "run/app.sock"),
	}
	for _, d := range []string{filepath.Dir(p.ConfigFile), p.StateDir, filepath.Dir(p.Socket), filepath.Join(dir, "data/docs")} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	return dir, p
}

func symlink(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
}

func checkPath(p Paths, path string) error {
	_, err := p.Place(path)
	return err
}

// overlap tells whether two folders of a user's directory overlap, whichever
// is asked first.
func overlap(t *testing.T, own Paths, dir, a, b string) bool {
	t.Helper()
	var places [2]Place
	for i, path := range []string{a, b} {
		var err error
		if places[i], err = own.Place(filepath.Join(dir, path)); err != nil {
			t.Fatalf("%s: %v", path, err)
		}
	}
	if places[0].Overlaps(places[1]) != places[1].Overlaps(places[0]) {
		t.Errorf("%s and %s: it depends on the order", a, b)
	}
	return places[0].Overlaps(places[1])
}

// TestFolderKeepsOffOwnFiles: a folder neither holds nor lies among the files
// that make this device what it is, however its path is written.
func TestFolderKeepsOffOwnFiles(t *testing.T) {
	dir, own := home(t)
	symlink(t, dir, filepath.Join(dir, "data/link"))
	for _, path := range []string{
		"/", filepath.Dir(dir), dir, dir + "/../" + filepath.Base(dir),
		filepath.Join(dir, ".config"), filepath.Join(dir, ".config/app"),
		filepath.Join(dir, ".local"), filepath.Join(dir, ".local/state"), own.StateDir,
		filepath.Join(own.StateDir, "index"), filepath.Join(own.StateDir, "not/there/yet"),
		filepath.Join(dir, "run"),
		filepath.Join(dir, "data/link"), filepath.Join(dir, "data/link/.config"), filepath.Join(dir, "data/link/.local/state/app/new"),
	} {
		if err := checkPath(own, path); err == nil {
			t.Errorf("%s: accepted", path)
		}
	}
	for _, path := range []string{
		filepath.Join(dir, "data"), filepath.Join(dir, "data/docs"), filepath.Join(dir, "Documents"),
		filepath.Join(dir, ".config/editor"), filepath.Join(dir, ".config/app/notes"), filepath.Join(dir, ".local/state/application"),
		filepath.Join(dir, "run/mounts"), filepath.Join(dir, "data/link/data/docs"),
	} {
		if err := checkPath(own, path); err != nil {
			t.Errorf("%s: %v", path, err)
		}
	}
}

// TestFolderKeepsOffLinkedConfiguration: a configuration file kept with other
// settings and linked from its usual place is not shared with them, and
// neither is the link.
func TestFolderKeepsOffLinkedConfiguration(t *testing.T) {
	dir, own := home(t)
	dotfiles := filepath.Join(dir, "dotfiles")
	if err := os.Mkdir(dotfiles, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dotfiles, "app.toml"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	symlink(t, filepath.Join(dotfiles, "app.toml"), own.ConfigFile)
	for _, path := range []string{dotfiles, filepath.Join(dir, ".config")} {
		if err := checkPath(own, path); err == nil {
			t.Errorf("%s: accepted", path)
		}
	}
}

// TestFoldersOverlapThroughLinks: two folders one inside the other are found
// out through links too, and before their directories are made.
func TestFoldersOverlapThroughLinks(t *testing.T) {
	dir, own := home(t)
	symlink(t, filepath.Join(dir, "data"), filepath.Join(dir, "link"))
	for _, paths := range [][2]string{
		{"data", "link/docs"}, {"data/docs", "link"}, {"data", "link"}, {"link/new", "data/new/deeper"},
	} {
		if !overlap(t, own, dir, paths[0], paths[1]) {
			t.Errorf("%v: accepted", paths)
		}
	}
	for _, paths := range [][2]string{{"data/docs", "link/doc"}, {"data/new", "link/docs"}, {"link/a", "data/b"}, {"music", "data"}} {
		if overlap(t, own, dir, paths[0], paths[1]) {
			t.Errorf("%v: refused", paths)
		}
	}
}
