package node

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"hlekkr/core/brand"
	"hlekkr/core/config"
	"hlekkr/core/engine"
	"hlekkr/core/identity"
	"hlekkr/core/model"
)

// Global states (SPEC.md §11).
const (
	StateOK      = "ok"
	StateSyncing = "syncing"
	StateWarning = "warning"
	StateError   = "error"
)

// StallAfter is how long a folder may have items to receive from a
// connected device without any progress (FolderStatus.LastProgress) before
// it is reported.
var StallAfter = 10 * time.Minute

// Problem is one condition the user must know about, with the action that
// resolves it when there is one.
type Problem struct {
	Level   string    `json:"level"` // warning or error
	Kind    string    `json:"kind"`
	Folder  string    `json:"folder,omitempty"`
	Device  string    `json:"device,omitempty"`
	Name    string    `json:"name,omitempty"`
	Message string    `json:"message"`
	Action  string    `json:"action,omitempty"`
	Since   time.Time `json:"since,omitzero"`
	// Source is the device that has the problem when it is not this one,
	// SourceName its name, Reported the time of its list (problems.go).
	// Of its actions, only dismiss is offered here.
	Source     string    `json:"source,omitempty"`
	SourceName string    `json:"sourceName,omitempty"`
	Reported   time.Time `json:"reported,omitzero"`
}

// Status is the global state for the API and the panel.
type Status struct {
	State     string    `json:"state"`
	DeviceID  string    `json:"deviceId"`
	Name      string    `json:"name"`
	Version   string    `json:"version"`
	Folders   int       `json:"folders"`
	Devices   int       `json:"devices"`
	Connected int       `json:"connected"`
	Problems  []Problem `json:"problems"`
	Listen    []string  `json:"listen"`
	Started   time.Time `json:"started"`
	// Offered lists folders proposed by peers and not configured here.
	Offered []model.OfferedFolder `json:"offered"`
	// Ignored lists the proposed folders set aside (config ignored_folders).
	Ignored []config.IgnoredFolder `json:"ignored"`
	// Hub describes the public address (hub or dynamic DNS configured).
	Hub *HubStatus `json:"hub,omitempty"`
	// RefusedConnections counts connections closed before any handshake
	// because their source exceeded its limit (docs/CRYPTO.md §2).
	RefusedConnections uint64 `json:"refusedConnections"`
	// Network is the current network as a phone reports it (unmetered,
	// metered, none); empty elsewhere. MobileData is this month's use of
	// metered networks, on a device that reports its network.
	Network    string      `json:"network,omitempty"`
	MobileData *MobileData `json:"mobileData,omitempty"`
}

// FolderStatus is a folder's state with its configuration.
type FolderStatus struct {
	engine.Status
	Devices []string `json:"devices"`
	Paused  bool     `json:"paused"`
	// Network is the folder's policy (any, wifi-only); WaitingNetwork is
	// set while the current network does not allow it.
	Network        string `json:"network"`
	WaitingNetwork bool   `json:"waitingNetwork,omitempty"`
	// MobileMaxFileSize is the folder's limit on metered networks (0:
	// none); SizeLimit is the limit in force now here; HeldFiles counts
	// the files the last pull left for another network, because of this
	// limit or of the one of the device that has them.
	MobileMaxFileSize int64 `json:"mobileMaxFileSize,omitempty"`
	SizeLimit         int64 `json:"sizeLimit,omitempty"`
	HeldFiles         int   `json:"heldFiles,omitempty"`
	// KeyGeneration is the current folder key generation (0: none yet).
	KeyGeneration uint32 `json:"keyGeneration"`
	// LastProgress is the last time an item was applied or a block of one
	// received, during a pull too, a pull found nothing to do, or a change
	// came while nothing was to receive; LastPull* describe the latest
	// finished pull.
	LastProgress     time.Time `json:"lastProgress,omitzero"`
	LastPull         time.Time `json:"lastPull,omitzero"`
	LastPullApplied  int       `json:"lastPullApplied"`
	LastPullDeferred int       `json:"lastPullDeferred"`
	LastPullFailed   int       `json:"lastPullFailed"`
	// Waiting lists devices whose changes are needed but which are not
	// connected, with the number of entries waiting for each.
	Waiting map[string]int `json:"waiting,omitempty"`
	// Vault describes a vault kept by this untrusted node.
	Vault *VaultStatus `json:"vault,omitempty"`
	// Nodes are the untrusted nodes keeping this folder, as seen from here.
	Nodes []model.VaultPeer `json:"nodes,omitempty"`
}

// VaultStatus counts what a vault holds: entries (deletions included),
// encrypted blocks, and entries waiting for their blocks.
type VaultStatus struct {
	Entries     int   `json:"entries"`
	Deleted     int   `json:"deleted"`
	Blocks      int   `json:"blocks"`
	Bytes       int64 `json:"bytes"`
	Needed      int   `json:"needed"`
	NeededBytes int64 `json:"neededBytes"`
}

// DeviceStatus describes a known device.
type DeviceStatus struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	Trust     string    `json:"trust"`
	Hub       bool      `json:"hub"`
	Addresses []string  `json:"addresses"`
	Connected bool      `json:"connected"`
	Address   string    `json:"address,omitempty"`
	Since     time.Time `json:"since,omitzero"`
	LastSeen  time.Time `json:"lastSeen,omitzero"`
	// SeenVia is the latest sign of the device through another one, when
	// it is not connected and that sign is more recent than LastSeen (D64).
	SeenVia *Sighting `json:"seenVia,omitempty"`
	Problem string    `json:"problem,omitempty"`
	// IntroducedBy is the device that announced this one, if any.
	IntroducedBy string `json:"introducedBy,omitempty"`
}

// Devices lists the known devices.
func (n *Node) Devices() []DeviceStatus {
	var out []DeviceStatus
	n.mu.Lock()
	incompat := map[identity.DeviceID]string{}
	for id, m := range n.incompat {
		incompat[id] = m
	}
	n.mu.Unlock()
	introduced := map[string]string{}
	for _, p := range n.Config().Peers {
		introduced[p.ID] = p.IntroducedBy
	}
	sightings := n.sightings()
	for _, ps := range n.model.PeerStatuses() {
		d := DeviceStatus{
			IntroducedBy: introduced[ps.Device.ID.String()],
			ID:           ps.Device.ID.String(), Name: ps.Device.Name, Trust: ps.Device.Trust.String(), Hub: ps.Device.Hub,
			Addresses: ps.Device.Addresses, Connected: ps.Connected, Address: ps.Address,
			Since: ps.Since, LastSeen: ps.LastSeen, Problem: incompat[ps.Device.ID],
		}
		if s, ok := sightings[d.ID]; ok && !d.Connected && s.At.After(d.LastSeen) {
			d.SeenVia = &s
		}
		out = append(out, d)
	}
	return out
}

// lastSign is the latest time d was seen, here or through another device.
func (d DeviceStatus) lastSign() time.Time {
	if d.SeenVia != nil && d.SeenVia.At.After(d.LastSeen) {
		return d.SeenVia.At
	}
	return d.LastSeen
}

// presentDevices lists the devices connected here or seen, here or through
// another one, within the stale-device delay: another device's report of
// their absence is out of date.
func (n *Node) presentDevices(cfg *config.Config, now time.Time) map[string]bool {
	stale := time.Duration(cfg.Options.StaleDeviceDays) * 24 * time.Hour
	out := map[string]bool{}
	for _, d := range n.Devices() {
		if t := d.lastSign(); d.Connected || (!t.IsZero() && now.Sub(t) <= stale) {
			out[d.ID] = true
		}
	}
	return out
}

func (n *Node) folderIDs() []string {
	n.mu.Lock()
	defer n.mu.Unlock()
	var ids []string
	for _, f := range n.cfg.Folders {
		ids = append(ids, f.ID)
	}
	return ids
}

// Folder returns one folder's state.
func (n *Node) Folder(id string) (FolderStatus, error) {
	r, err := n.runner(id)
	if err != nil {
		return FolderStatus{}, err
	}
	var fs FolderStatus
	if r.vf != nil {
		vs, err := r.vf.Status()
		if err != nil {
			return FolderStatus{}, err
		}
		fs.Status = engine.Status{ID: id, Label: r.cfg.Label, Type: engine.Vault.String(), Path: r.path, State: engine.StateIdle,
			LocalFiles: vs.Entries - vs.Deleted, LocalBytes: vs.Bytes, NeedFiles: vs.Needed, NeedBytes: vs.NeededBytes,
			Sequence: r.store.Sequence(), Errors: []engine.FileError{}, Conflicts: []string{}}
		if vs.Needed > 0 {
			fs.State = engine.StateSyncing
		}
		fs.Vault = &VaultStatus{Entries: vs.Entries, Deleted: vs.Deleted, Blocks: vs.Blocks, Bytes: vs.Bytes,
			Needed: vs.Needed, NeededBytes: vs.NeededBytes}
	} else {
		if fs.Status, err = r.eng.Status(); err != nil {
			return FolderStatus{}, err
		}
		fs.KeyGeneration = n.FolderKeyGeneration(id)
		fs.Nodes = n.model.VaultPeers(id)
	}
	fs.Devices, fs.Paused = r.cfg.Devices, r.cfg.Paused
	// The policy changes without restarting the folder: read the current
	// configuration, not the runner's copy.
	fs.Network = config.NetworkAny
	if fc, ok := n.Config().Folder(id); ok {
		if fc.Network != "" {
			fs.Network = fc.Network
		}
		fs.MobileMaxFileSize = fc.MobileMaxFileSize
	}
	fs.WaitingNetwork = n.model.Held(id)
	fs.SizeLimit = n.model.SizeLimit(id)
	var ps engine.PullStats
	fs.LastProgress, fs.LastPull, ps = r.progress()
	fs.LastPullApplied, fs.LastPullDeferred, fs.LastPullFailed = ps.Applied, ps.Deferred, ps.Failed
	fs.HeldFiles = ps.Held
	// Only files held by a size limit left: nothing moves until another
	// network or a higher limit, which the held count tells.
	if fs.State == engine.StateSyncing && fs.HeldFiles > 0 && fs.NeedFiles+fs.NeedDeletions <= fs.HeldFiles {
		fs.State = engine.StateIdle
	}
	if waiting, err := n.model.NeedSources(id); err == nil && len(waiting) > 0 {
		fs.Waiting = map[string]int{}
		for d, c := range waiting {
			fs.Waiting[d.String()] = c
		}
	}
	return fs, nil
}

// Folders lists the folders' states.
func (n *Node) Folders() []FolderStatus {
	var out []FolderStatus
	for _, id := range n.folderIDs() {
		fs, err := n.Folder(id)
		if err != nil {
			fs = FolderStatus{Status: engine.Status{ID: id, State: engine.StateError, Error: err.Error()}}
		}
		out = append(out, fs)
	}
	return out
}

// Status computes the global state and the list of problems: this
// device's, then those other devices reported.
func (n *Node) Status() Status {
	st, syncing := n.localStatus()
	st.Problems = append(st.Problems, n.remoteProblems(st.Problems, n.presentDevices(n.Config(), n.now()))...)
	st.State = StateOK
	if syncing {
		st.State = StateSyncing
	}
	for _, p := range st.Problems {
		if p.Level == StateError {
			st.State = StateError
			break
		}
		st.State = StateWarning
	}
	return st
}

// localStatus computes the global state with this device's problems only,
// and whether a folder is syncing; the state itself is left to Status.
func (n *Node) localStatus() (Status, bool) {
	cfg := n.Config()
	st := Status{
		DeviceID: n.id.ID.String(), Name: cfg.Device.Name, Version: brand.Version,
		Folders: len(cfg.Folders), Devices: len(cfg.Peers), Listen: n.ListenAddrs(), Started: n.started,
		Problems:           []Problem{},
		Offered:            n.model.Offered(),
		Hub:                n.hubStatus(cfg),
		RefusedConnections: n.refused.Load(),
		Network:            n.Network(),
	}
	if st.Network != "" {
		md := n.MobileData()
		st.MobileData = &md
	}
	if st.Offered == nil {
		st.Offered = []model.OfferedFolder{}
	}
	st.Ignored = slices.Clone(cfg.IgnoredFolders)
	if st.Ignored == nil {
		st.Ignored = []config.IgnoredFolder{}
	}
	now := n.now()
	devices := n.Devices()
	lastSeen := map[string]time.Time{}
	connected := map[string]bool{}
	names := map[string]string{}
	for _, d := range devices {
		lastSeen[d.ID], connected[d.ID], names[d.ID] = d.LastSeen, d.Connected, d.Name
		if d.Connected {
			st.Connected++
		}
	}
	add := func(p Problem) { st.Problems = append(st.Problems, p) }
	syncing := false
	if md := st.MobileData; md != nil && md.CapReached && st.Network == NetworkMetered {
		add(Problem{Level: StateWarning, Kind: "mobile-data-cap",
			Message: fmt.Sprintf("monthly mobile data cap reached (%d of %d bytes): nothing is exchanged on mobile data until next month", md.Used, md.Cap)})
	}

	for _, f := range n.Folders() {
		switch {
		case f.State == engine.StateError && strings.Contains(f.Error, "root"):
			add(Problem{Level: StateError, Kind: "root-missing", Folder: f.ID, Message: f.Error, Action: "rescan"})
		case f.State == engine.StateError:
			add(Problem{Level: StateError, Kind: "folder-error", Folder: f.ID, Message: f.Error})
		case f.State == engine.StateScanning || f.State == engine.StateSyncing:
			syncing = true
		}
		if f.PendingDeletions > 0 {
			add(Problem{Level: StateWarning, Kind: "mass-deletion", Folder: f.ID,
				Message: fmt.Sprintf("%d deletions wait for a confirmation", f.PendingDeletions), Action: "confirm-deletions"})
		}
		for _, e := range f.Errors {
			add(Problem{Level: StateWarning, Kind: "file-error", Folder: f.ID, Name: e.Name, Message: e.Message, Since: e.Time})
		}
		for _, c := range f.Conflicts {
			add(Problem{Level: StateWarning, Kind: "conflict", Folder: f.ID, Name: c, Message: "conflict copy " + c, Action: "resolve-conflict"})
		}
		limit := time.Duration(cfg.Options.WaitingPeerHours) * time.Hour
		waitingFor := slices.Sorted(func(yield func(string) bool) {
			for d := range f.Waiting {
				if !yield(d) {
					return
				}
			}
		})
		for _, d := range waitingFor {
			if !connected[d] && now.Sub(lastSeen[d]) > limit {
				add(Problem{Level: StateWarning, Kind: "waiting-peer", Folder: f.ID, Device: d,
					Message: fmt.Sprintf("%d changes wait for %s, absent since %s", f.Waiting[d], names[d], formatSince(lastSeen[d])),
					Since:   lastSeen[d]})
			}
		}
		for _, vp := range f.Nodes {
			d := vp.Device.String()
			if vp.KeyRetired {
				add(Problem{Level: StateWarning, Kind: "vault-key-retired", Folder: f.ID, Device: d,
					Message: fmt.Sprintf("%s no longer accepts the key this device seals with: connect to another trusted device to receive the new key", names[d])})
			}
			if vp.Unreadable > 0 {
				add(Problem{Level: StateWarning, Kind: "vault-unreadable", Folder: f.ID, Device: d,
					Message: fmt.Sprintf("%d entries kept by %s are sealed with a key this device lacks", vp.Unreadable, names[d])})
			}
		}
		// Files held back by a size limit wait for a network, not a pull.
		if f.NeedFiles+f.NeedDeletions > f.HeldFiles && len(f.Waiting) < len(f.Devices) {
			syncing = true
			if now.Sub(f.LastProgress) > StallAfter && f.PendingDeletions == 0 {
				add(Problem{Level: StateWarning, Kind: "stalled", Folder: f.ID, Since: f.LastProgress,
					Message: fmt.Sprintf("%d items to receive, no progress since %s (last pull: %d applied, %d deferred, %d failed)",
						f.NeedFiles+f.NeedDeletions, formatSince(f.LastProgress), f.LastPullApplied, f.LastPullDeferred, f.LastPullFailed)})
			}
		}
	}

	stale := time.Duration(cfg.Options.StaleDeviceDays) * 24 * time.Hour
	n.mu.Lock()
	first := map[string]time.Time{}
	for id, t := range n.firstKnown {
		first[id.String()] = t
	}
	n.mu.Unlock()
	for _, d := range devices {
		if d.Problem != "" {
			add(Problem{Level: StateError, Kind: "protocol-incompatible", Device: d.ID, Message: d.Problem})
		}
		if d.Connected {
			continue
		}
		// Absent when no device saw it either (D64).
		last := d.lastSign()
		ref := last
		if ref.IsZero() {
			ref = first[d.ID]
		}
		if !ref.IsZero() && now.Sub(ref) > stale {
			msg := fmt.Sprintf("%s not seen since %s", d.Name, formatSince(last))
			if last != d.LastSeen {
				msg += ", through " + cmp.Or(d.SeenVia.Name, "another device")
			}
			add(Problem{Level: StateWarning, Kind: "stale-device", Device: d.ID, Message: msg, Since: last})
		}
	}

	for _, f := range n.sheetMissing(cfg) {
		add(Problem{Level: StateWarning, Kind: "no-recovery-sheet", Folder: f, Action: "recovery-sheet",
			Message: "an untrusted node keeps this folder, but no recovery sheet covers its current key: print one"})
	}
	n.mu.Lock()
	if r := n.restore; r != nil {
		for _, d := range r.Nodes {
			if !slices.Contains(r.Done, d) {
				add(Problem{Level: StateWarning, Kind: "restore-pending", Device: d, Since: r.Started,
					Message: fmt.Sprintf("restoration started %s: %s has not accepted this device yet", formatSince(r.Started), names[d])})
			}
		}
	}
	for f, r := range n.keyRotation {
		add(Problem{Level: StateWarning, Kind: "key-rotation-needed", Folder: f, Device: r.Device, Since: r.Since,
			Message: fmt.Sprintf("%s was revoked and knew the key of this folder: renew it", r.Name), Action: "rotate-key"})
	}
	notices := slices.Collect(maps.Values(n.notices))
	n.mu.Unlock()
	n.hubProblems(cfg, now, add)
	slices.SortFunc(notices, func(a, b Problem) int { return a.Since.Compare(b.Since) })
	st.Problems = append(st.Problems, notices...)
	return st, syncing
}

func formatSince(t time.Time) string {
	if t.IsZero() {
		return "never"
	}
	return t.Local().Format("2006-01-02 15:04")
}
