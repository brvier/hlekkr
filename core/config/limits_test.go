package config

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// loadText loads a configuration written in t's directory.
func loadText(t *testing.T, text string) *Config {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.toml")
	write(t, path, text)
	return load(t, path)
}

// TestSettingsOutOfRange: a number the program cannot work with does not
// prevent it from starting. A safe value stands for it, and a warning says
// so. Above all, no value empties the trash.
func TestSettingsOutOfRange(t *testing.T) {
	retention := func(c *Config) any { return c.Options.TrashRetentionDays }
	rescan := func(c *Config) any { return c.Options.RescanInterval.Duration }
	stale := func(c *Config) any { return c.Options.StaleDeviceDays }
	waiting := func(c *Config) any { return c.Options.WaitingPeerHours }
	for _, tc := range []struct {
		text string
		get  func(*Config) any
		want any
		warn bool
	}{
		{"[options]\ntrash_retention_days = 0", retention, 365, false},
		{"[options]\ntrash_retention_days = 1", retention, 1, false},
		{"[options]\ntrash_retention_days = 36500", retention, 36500, false},
		{"[options]\ntrash_retention_days = -1", retention, 36500, true},
		{"[options]\ntrash_retention_days = 200000", retention, 36500, true},
		{"[options]\ntrash_retention_days = 9223372036854775807", retention, 36500, true},
		{"[options]\nrescan_interval = \"0s\"", rescan, time.Hour, false},
		{"[options]\nrescan_interval = \"1s\"", rescan, time.Second, false},
		{"[options]\nrescan_interval = \"-1h\"", rescan, time.Hour, true},
		{"[options]\nrescan_interval = \"1ns\"", rescan, time.Hour, true},
		{"[options]\nstale_device_days = -1", stale, 7, true},
		{"[options]\nstale_device_days = 200000", stale, 36500, true},
		{"[options]\nwaiting_peer_hours = -5", waiting, 24, true},
		{"[options]\nwaiting_peer_hours = 9000000", waiting, 876000, true},
		{"[device]\nddns_interval = \"-1s\"", func(c *Config) any { return c.Device.DDNSInterval.Duration }, time.Duration(0), true},
		{"[device]\nmobile_data_cap = -1", func(c *Config) any { return c.Device.MobileDataCap }, int64(0), true},
		{"[[folders]]\nid = \"f\"\npath = \"/f\"\nrescan_interval = \"-1h\"", func(c *Config) any { return c.Folders[0].RescanInterval.Duration }, time.Duration(0), true},
		{"[[folders]]\nid = \"f\"\npath = \"/f\"\nrescan_interval = \"10m\"", func(c *Config) any { return c.Folders[0].RescanInterval.Duration }, 10 * time.Minute, false},
		{"[[folders]]\nid = \"f\"\npath = \"/f\"\nmass_delete_max = -1", func(c *Config) any { return c.Folders[0].MassDeleteMax }, 0, true},
		{"[[folders]]\nid = \"f\"\npath = \"/f\"\nmobile_max_file_size = -1", func(c *Config) any { return c.Folders[0].MobileMaxFileSize }, int64(0), true},
	} {
		c := loadText(t, tc.text)
		if got := tc.get(c); got != tc.want {
			t.Errorf("%q: %v, want %v", tc.text, got, tc.want)
		}
		if (len(c.Warnings) == 1) != tc.warn || len(c.Warnings) > 1 {
			t.Errorf("%q: warnings %q", tc.text, c.Warnings)
		}
		// What a request asks for is refused, not corrected.
		if err := c.Validate(); err != nil {
			t.Errorf("%q: once corrected: %v", tc.text, err)
		}
	}
	c := loadText(t, "")
	c.Device.MobileDataCap = -1
	if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "mobile_data_cap") || c.Device.MobileDataCap != -1 {
		t.Errorf("Validate: %v, value %d", err, c.Device.MobileDataCap)
	}
}

// TestDeviceIDsHaveOneForm: an ID is accepted in lower case and without
// dashes; everywhere else it is compared as text.
func TestDeviceIDsHaveOneForm(t *testing.T) {
	id, other := testID(t, "p"), testID(t, "q")
	typed := strings.ToLower(strings.ReplaceAll(id, "-", ""))
	c := loadText(t, `
[[peers]]
id = "`+typed+`"
introduced_by = "`+strings.ToLower(other)+`"
[[peers]]
id = "`+other+`"
[[folders]]
id = "f"
path = "/f"
devices = ["`+typed+`", "`+other+`", "`+id+`"]
[[ignored_folders]]
id = "g"
device = "`+typed+`"
`)
	if p := c.Peers[0]; p.ID != id || p.IntroducedBy != other {
		t.Errorf("peer %+v", p)
	}
	if d := c.Folders[0].Devices; !slices.Equal(d, []string{id, other}) {
		t.Errorf("devices of the folder: %q", d)
	}
	if d := c.IgnoredFolders[0].Device; d != id {
		t.Errorf("device of the ignored folder: %q", d)
	}
}

// TestAddressWithoutPort: an address typed without its port is meant for the
// usual one; what cannot be one is told, never skipped.
func TestAddressWithoutPort(t *testing.T) {
	for in, want := range map[string]string{
		"192.168.1.5":            "192.168.1.5:22100",
		"192.168.1.5:1":          "192.168.1.5:1",
		"home.example.net":       "home.example.net:22100",
		"home.example.net:443":   "home.example.net:443",
		"home.example.net:https": "home.example.net:443",
		"2001:db8::5":            "[2001:db8::5]:22100",
		"[2001:db8::5]":          "[2001:db8::5]:22100",
		"[2001:db8::5]:9":        "[2001:db8::5]:9",
		"fe80::1%eth0":           "[fe80::1%eth0]:22100",
		"":                       "",
		"home:":                  "",
		":22100":                 "",
		"http://home":            "",
		"home:port":              "",
		"two words":              "",
		"a,b":                    "",
		"192.168.1.5:22100:2000": "",
	} {
		got, err := Address(in)
		if (err == nil) != (want != "") || err == nil && got != want {
			t.Errorf("Address(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	c := loadText(t, `
[device]
public_address = "home.example.net"
[[peers]]
id = "`+testID(t, "p")+`"
name = "server"
addresses = ["192.168.1.5", "http://server", "server:https"]
`)
	if c.Device.PublicAddress != "home.example.net:22100" || !slices.Equal(c.Peers[0].Addresses, []string{"192.168.1.5:22100", "http://server", "server:443"}) {
		t.Errorf("%q, %q", c.Device.PublicAddress, c.Peers[0].Addresses)
	}
	if len(c.Warnings) != 1 || !strings.Contains(c.Warnings[0], "http://server") || !strings.Contains(c.Warnings[0], "server") {
		t.Errorf("warnings %q", c.Warnings)
	}
	for _, a := range []string{"http://home", "home:nosuchservice"} {
		if c = loadText(t, "[device]\npublic_address = \""+a+"\"\n"); len(c.Warnings) != 1 || c.Device.PublicAddress != a {
			t.Errorf("%s: public address %q, warnings %q", a, c.Device.PublicAddress, c.Warnings)
		}
	}
}
