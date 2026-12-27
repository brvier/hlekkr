package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"hlekkr/core/brand"
	"hlekkr/core/identity"
)

func testID(t *testing.T, seed string) string {
	t.Helper()
	return identity.ComputeID([]byte(seed), nil).String()
}

func TestLoadSaveRoundTrip(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.toml")
	peer := testID(t, "p")
	src := `
[device]
name = "laptop"
listen = ["0.0.0.0:22100"]

[options]
rescan_interval = "30m"

[[peers]]
id = "` + peer + `"
name = "desktop"
addresses = ["192.168.1.10:22100"]

[[folders]]
id = "docs"
path = "` + filepath.Join(dir, "docs") + `"
devices = ["` + peer + `"]
ignore = ["*.tmp"]
`
	if err := os.WriteFile(path, []byte(src), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if c.Options.RescanInterval.Duration != 30*time.Minute || c.Folders[0].Type != "sendreceive" ||
		c.Folders[0].Label != "docs" || c.Peers[0].Trust != "trusted" || c.Options.StaleDeviceDays != 7 {
		t.Fatalf("defaults not applied: %+v", c)
	}
	if err := c.Save(path); err != nil {
		t.Fatal(err)
	}
	st, _ := os.Stat(path)
	if st.Mode().Perm() != 0o600 {
		t.Fatalf("mode %o", st.Mode().Perm())
	}
	c2, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if c2.Folders[0].Ignore[0] != "*.tmp" || c2.Peers[0].Addresses[0] != "192.168.1.10:22100" {
		t.Fatalf("round trip lost data: %+v", c2)
	}
}

func TestMissingFileGivesDefaults(t *testing.T) {
	c, err := Load(filepath.Join(t.TempDir(), "none.toml"))
	if err != nil {
		t.Fatal(err)
	}
	if c.Device.Name == "" || c.Options.RescanInterval.Duration != time.Hour {
		t.Fatalf("%+v", c)
	}
}

func TestValidationErrors(t *testing.T) {
	dir := t.TempDir()
	peer := testID(t, "p")
	cases := map[string]string{
		"unknown key":      "[device]\nnmae = \"x\"\n",
		"bad peer id":      "[[peers]]\nid = \"nope\"\n",
		"bad trust":        "[[peers]]\nid = \"" + peer + "\"\ntrust = \"maybe\"\n",
		"relative path":    "[[folders]]\nid = \"a\"\npath = \"docs\"\n",
		"bad folder id":    "[[folders]]\nid = \"../x\"\npath = \"/tmp/x\"\n",
		"bad type":         "[[folders]]\nid = \"a\"\npath = \"/tmp/a\"\ntype = \"mirror\"\n",
		"unknown device":   "[[folders]]\nid = \"a\"\npath = \"/tmp/a\"\ndevices = [\"" + peer + "\"]\n",
		"overlapping path": "[[folders]]\nid = \"a\"\npath = \"/tmp/a\"\n[[folders]]\nid = \"b\"\npath = \"/tmp/a/b\"\n",
		"duplicate folder": "[[folders]]\nid = \"a\"\npath = \"/tmp/a\"\n[[folders]]\nid = \"a\"\npath = \"/tmp/b\"\n",
	}
	for name, src := range cases {
		path := filepath.Join(dir, strings.ReplaceAll(name, " ", "_")+".toml")
		os.WriteFile(path, []byte(src), 0o600)
		if _, err := Load(path); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestHostName(t *testing.T) {
	for host, want := range map[string]string{
		"xps":                "xps",
		"Mac-de-Lea.local":   "Mac-de-Lea",
		"pi.example.org":     "pi.example.org",
		"local":              "local",
		"":                   brand.Name,
		".local":             brand.Name,
		"a.local.example.fr": "a.local.example.fr",
	} {
		if got := hostName(host); got != want {
			t.Errorf("hostName(%q) = %q, want %q", host, got, want)
		}
	}
}

func TestSocketDir(t *testing.T) {
	state := filepath.FromSlash("/home/u/.local/state/" + brand.Name)
	if got := socketDir("linux", "/run/user/1000", state); got != "/run/user/1000" {
		t.Errorf("linux, with a runtime directory: %q", got)
	}
	if got := socketDir("darwin", "/run/user/1000", state); got != "/run/user/1000" {
		t.Errorf("macOS, with a runtime directory asked for: %q", got)
	}
	// Without a runtime directory, every system uses the user's state
	// directory rather than a shared temporary directory.
	if got := socketDir("darwin", "", state); got != state {
		t.Errorf("macOS: %q", got)
	}
	if got := socketDir("linux", "", state); got != state {
		t.Errorf("linux, without a runtime directory: %q", got)
	}
}
