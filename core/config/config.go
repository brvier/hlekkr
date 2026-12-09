// Package config reads and writes the daemon's TOML configuration
// (SPEC.md §11) and resolves its standard locations.
package config

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/BurntSushi/toml"

	"hlekkr/core/brand"
	"hlekkr/core/engine"
	"hlekkr/core/identity"
	"hlekkr/core/model"
)

// Duration is a time.Duration written as "1h30m" in TOML.
type Duration struct{ time.Duration }

func (d Duration) MarshalText() ([]byte, error) { return []byte(d.String()), nil }

func (d *Duration) UnmarshalText(b []byte) error {
	v, err := time.ParseDuration(string(b))
	if err != nil {
		return err
	}
	d.Duration = v
	return nil
}

// Config is the whole configuration file.
type Config struct {
	Device  Device   `toml:"device"`
	Options Options  `toml:"options"`
	Peers   []Peer   `toml:"peers"`
	Folders []Folder `toml:"folders"`
	// IgnoredFolders are folders peers propose that are not proposed here
	// any more; adding one accepts it all the same.
	IgnoredFolders []IgnoredFolder `toml:"ignored_folders,omitempty"`
}

// IgnoredFolder is a folder proposed by a peer and ignored here: its label
// and proposer are kept to find it again in the file.
type IgnoredFolder struct {
	ID     string `toml:"id" json:"id"`
	Label  string `toml:"label,omitempty" json:"label"`
	Device string `toml:"device,omitempty" json:"device"`
}

// Device describes this device.
type Device struct {
	Name string `toml:"name"`
	// Listen lists listening addresses ("host:port"); empty means the
	// device only dials out (as phones do).
	Listen []string `toml:"listen"`
	Hub    bool     `toml:"hub"`
	// PublicAddress is the address other devices use from outside the LAN
	// (hub, phase 3).
	PublicAddress string `toml:"public_address,omitempty"`
	// DDNSCommand is run by /bin/sh at start and every DDNSInterval to
	// update a dynamic DNS record; no provider is built in.
	DDNSCommand  string   `toml:"ddns_command,omitempty"`
	DDNSInterval Duration `toml:"ddns_interval,omitzero"`
	// LocalDiscovery enables mDNS announcements and browsing (phase 2).
	LocalDiscovery *bool `toml:"local_discovery,omitempty"`
	// MobileDataCap bounds the bytes exchanged on metered networks per
	// calendar month (SPEC.md §10); 0: no cap. Only phones report a
	// metered network.
	MobileDataCap int64 `toml:"mobile_data_cap,omitempty"`
}

// Options are global tunables.
type Options struct {
	RescanInterval Duration `toml:"rescan_interval"`
	// StaleDeviceDays: a device not seen for this long is a warning.
	StaleDeviceDays int `toml:"stale_device_days"`
	// WaitingPeerHours: files waiting for a device absent this long are a
	// warning.
	WaitingPeerHours   int `toml:"waiting_peer_hours"`
	TrashRetentionDays int `toml:"trash_retention_days"`
}

// Peer is a known device.
type Peer struct {
	ID        string   `toml:"id"`
	Name      string   `toml:"name"`
	Addresses []string `toml:"addresses"`
	Trust     string   `toml:"trust"`
	Hub       bool     `toml:"hub,omitempty"`
	// IntroducedBy is the device that announced this one (phase 2).
	IntroducedBy string `toml:"introduced_by,omitempty"`
}

// Folder is a synchronized folder. A folder of type "vault" is kept by an
// untrusted node for its trusted devices: it has no path, only encrypted
// copies in the state directory (SPEC.md §14).
type Folder struct {
	ID      string   `toml:"id"`
	Label   string   `toml:"label"`
	Path    string   `toml:"path,omitempty"`
	Type    string   `toml:"type"`
	Devices []string `toml:"devices"`
	Ignore  []string `toml:"ignore,omitempty"`
	// SyncPermissions defaults to true on Linux.
	SyncPermissions *bool    `toml:"sync_permissions,omitempty"`
	RescanInterval  Duration `toml:"rescan_interval,omitempty"`
	// MassDeleteMax overrides the mass deletion threshold.
	MassDeleteMax int `toml:"mass_delete_max,omitempty"`
	// Paused stops scanning and pulling.
	Paused bool `toml:"paused,omitempty"`
	// Network restricts the networks the folder syncs on (SPEC.md §10):
	// NetworkAny (default) or NetworkWiFiOnly. Only phones report their
	// network; elsewhere every folder syncs.
	Network string `toml:"network,omitempty"`
	// MobileMaxFileSize: with Network "any", files larger than this many
	// bytes wait for an unmetered network, both ways; 0: no limit.
	MobileMaxFileSize int64 `toml:"mobile_max_file_size,omitempty"`
}

// Network policies of a folder. "wifi-only" means unmetered networks: a
// metered Wi-Fi (phone hotspot) counts as mobile data.
const (
	NetworkAny      = "any"
	NetworkWiFiOnly = "wifi-only"
)

// WiFiOnly reports whether the folder waits for an unmetered network.
func (f Folder) WiFiOnly() bool { return f.Network == NetworkWiFiOnly }

// hostName makes a device's name of the machine's: macOS gives its own with
// the ".local" under which it announces itself on the network.
func hostName(h string) string {
	h = strings.TrimSuffix(h, ".local")
	if h == "" {
		return brand.Name
	}
	return h
}

// Defaults fills unset options.
func (c *Config) Defaults() {
	if c.Device.Listen == nil {
		// Listening on every interface is needed to be paired and found on
		// the LAN; "listen = []" turns it off (phones).
		c.Device.Listen = []string{fmt.Sprintf(":%d", brand.DefaultPort)}
	}
	if c.Device.Name == "" {
		h, _ := os.Hostname()
		c.Device.Name = hostName(h)
	}
	if c.Options.RescanInterval.Duration == 0 {
		c.Options.RescanInterval.Duration = time.Hour
	}
	if c.Options.StaleDeviceDays == 0 {
		c.Options.StaleDeviceDays = 7
	}
	if c.Options.WaitingPeerHours == 0 {
		c.Options.WaitingPeerHours = 24
	}
	if c.Options.TrashRetentionDays == 0 {
		c.Options.TrashRetentionDays = 365
	}
	for i := range c.Peers {
		if c.Peers[i].Trust == "" {
			c.Peers[i].Trust = model.Trusted.String()
		}
	}
	for i := range c.Folders {
		f := &c.Folders[i]
		if f.Type == "" {
			f.Type = engine.SendReceive.String()
		}
		if f.Label == "" {
			f.Label = f.ID
		}
	}
}

var folderIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

// ValidFolderID reports whether id can name a folder (and its database).
func ValidFolderID(id string) bool { return folderIDPattern.MatchString(id) }

// Validate checks the configuration and returns every problem found.
func (c *Config) Validate() error {
	var errs []error
	if c.Device.MobileDataCap < 0 {
		errs = append(errs, errors.New("device: mobile_data_cap must not be negative"))
	}
	peers := map[identity.DeviceID]bool{}
	untrusted := map[identity.DeviceID]bool{}
	for _, p := range c.Peers {
		id, err := identity.ParseDeviceID(p.ID)
		if err != nil {
			errs = append(errs, fmt.Errorf("peer %q: %w", p.Name, err))
			continue
		}
		if peers[id] {
			errs = append(errs, fmt.Errorf("peer %s listed twice", id.Short()))
		}
		peers[id] = true
		if t, err := model.ParseTrust(p.Trust); err != nil {
			errs = append(errs, fmt.Errorf("peer %s: %w", id.Short(), err))
		} else if t == model.Untrusted {
			untrusted[id] = true
		}
	}
	ids := map[string]bool{}
	paths := map[string]string{}
	for _, f := range c.Folders {
		if !ValidFolderID(f.ID) {
			errs = append(errs, fmt.Errorf("folder id %q: letters, digits, '.', '_' and '-' only, 64 at most", f.ID))
		}
		if ids[f.ID] {
			errs = append(errs, fmt.Errorf("folder %s listed twice", f.ID))
		}
		ids[f.ID] = true
		ft, err := engine.ParseFolderType(f.Type)
		if err != nil {
			errs = append(errs, fmt.Errorf("folder %s: %w", f.ID, err))
		}
		vault := err == nil && ft == engine.Vault
		if f.Network != "" && f.Network != NetworkAny && f.Network != NetworkWiFiOnly {
			errs = append(errs, fmt.Errorf("folder %s: network %q: expected %s or %s", f.ID, f.Network, NetworkAny, NetworkWiFiOnly))
		}
		if f.MobileMaxFileSize < 0 {
			errs = append(errs, fmt.Errorf("folder %s: mobile_max_file_size must not be negative", f.ID))
		}
		switch {
		case vault && f.Path != "":
			errs = append(errs, fmt.Errorf("folder %s: a vault has no path, its encrypted copies live in the state directory", f.ID))
		case !vault:
			p, err := ExpandPath(f.Path)
			if err != nil {
				errs = append(errs, fmt.Errorf("folder %s: %w", f.ID, err))
				break
			}
			for other, op := range paths {
				if p == op || strings.HasPrefix(p, op+"/") || strings.HasPrefix(op, p+"/") {
					errs = append(errs, fmt.Errorf("folder %s: path overlaps folder %s", f.ID, other))
				}
			}
			paths[f.ID] = p
		}
		for _, d := range f.Devices {
			id, err := identity.ParseDeviceID(d)
			if err != nil {
				errs = append(errs, fmt.Errorf("folder %s: device %q: %w", f.ID, d, err))
			} else if !peers[id] {
				errs = append(errs, fmt.Errorf("folder %s: device %s is not a known peer", f.ID, id.Short()))
			} else if vault && untrusted[id] {
				errs = append(errs, fmt.Errorf("folder %s: device %s: %w", f.ID, id.Short(), ErrVaultUntrusted))
			}
		}
	}
	return errors.Join(errs...)
}

// ErrVaultUntrusted: a vault is kept for trusted devices only; two untrusted
// nodes never exchange anything (SPEC.md §14).
var ErrVaultUntrusted = errors.New("a vault is only shared with trusted devices")

// ExpandPath resolves "~/" and requires an absolute path.
func ExpandPath(p string) (string, error) {
	if p == "~" || strings.HasPrefix(p, "~/") {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		p = filepath.Join(home, strings.TrimPrefix(p, "~"))
	}
	if !filepath.IsAbs(p) {
		return "", fmt.Errorf("path %q must be absolute", p)
	}
	return filepath.Clean(p), nil
}

// Load reads a configuration file. A missing file gives the defaults.
func Load(path string) (*Config, error) {
	c := &Config{}
	b, err := os.ReadFile(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
	case err != nil:
		return nil, err
	default:
		md, err := toml.Decode(string(b), c)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		if und := md.Undecoded(); len(und) > 0 {
			return nil, fmt.Errorf("%s: unknown keys %v", path, und)
		}
	}
	c.Defaults()
	if err := c.Validate(); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return c, nil
}

const header = "# " + brand.DisplayName + " configuration. Rewritten by " + brand.DaemonName +
	" when changed through the API:\n# comments are not kept.\n\n"

// Save writes the configuration atomically with mode 0600.
func (c *Config) Save(path string) error {
	var buf bytes.Buffer
	buf.WriteString(header)
	if err := toml.NewEncoder(&buf).Encode(c); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".config-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(buf.Bytes()); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// Clone returns a deep copy.
func (c *Config) Clone() *Config {
	n := *c
	n.Device.Listen = slices.Clone(c.Device.Listen)
	n.Peers = slices.Clone(c.Peers)
	for i := range n.Peers {
		n.Peers[i].Addresses = slices.Clone(c.Peers[i].Addresses)
	}
	n.Folders = slices.Clone(c.Folders)
	for i := range n.Folders {
		n.Folders[i].Devices = slices.Clone(c.Folders[i].Devices)
		n.Folders[i].Ignore = slices.Clone(c.Folders[i].Ignore)
	}
	n.IgnoredFolders = slices.Clone(c.IgnoredFolders)
	return &n
}

// Folder returns the folder with the given ID.
func (c *Config) Folder(id string) (*Folder, bool) {
	for i := range c.Folders {
		if c.Folders[i].ID == id {
			return &c.Folders[i], true
		}
	}
	return nil, false
}

// IgnoredIDs lists the IDs of the ignored folders.
func (c *Config) IgnoredIDs() []string {
	ids := make([]string, len(c.IgnoredFolders))
	for i, f := range c.IgnoredFolders {
		ids[i] = f.ID
	}
	return ids
}

// Peer returns the peer with the given ID.
func (c *Config) Peer(id identity.DeviceID) (*Peer, bool) {
	for i := range c.Peers {
		if pid, err := identity.ParseDeviceID(c.Peers[i].ID); err == nil && pid == id {
			return &c.Peers[i], true
		}
	}
	return nil, false
}

// ---------------------------------------------------------------- locations

// Paths are the standard locations of a device's files.
type Paths struct {
	ConfigFile string
	StateDir   string
	Socket     string
}

func xdg(env, fallback string) string {
	if v := os.Getenv(env); v != "" && filepath.IsAbs(v) {
		return v
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, fallback)
}

// DefaultPaths follows the XDG base directory specification, on macOS too:
// the same paths as on Linux, and the same documentation.
func DefaultPaths() Paths {
	state := filepath.Join(xdg("XDG_STATE_HOME", ".local/state"), brand.Name)
	return Paths{
		ConfigFile: filepath.Join(xdg("XDG_CONFIG_HOME", ".config"), brand.Name, "config.toml"),
		StateDir:   state,
		Socket:     filepath.Join(socketDir(runtime.GOOS, os.Getenv("XDG_RUNTIME_DIR"), state), brand.SocketName),
	}
}

// socketDir is where the local API socket goes: the session's runtime
// directory. Without one, a directory of the user's own among the temporary
// files; except on macOS, which has no runtime directory and clears old
// files out of the temporary ones, the socket of a running daemon included:
// the state directory there.
func socketDir(goos, runtimeDir, state string) string {
	switch {
	case runtimeDir != "":
		return runtimeDir
	case goos == "darwin":
		return state
	}
	return filepath.Join(os.TempDir(), fmt.Sprintf("%s-%d", brand.Name, os.Getuid()))
}
