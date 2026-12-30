package node

import (
	"cmp"
	"errors"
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
	// More, when set, is the number of problems that this one stands for: they
	// were left out of a list (maxSameProblems, maxReportProblems).
	More int `json:"more,omitempty"`
	// Other is the second device of a revocation-conflict.
	Other string `json:"other,omitempty"`
	// OriginalGone: the file that this conflict copy is a copy of does not
	// exist any more (FolderStatus.OriginalsGone).
	OriginalGone bool `json:"originalGone,omitempty"`
	// Source is the device that has the problem when it is not this one,
	// SourceName its name, Reported the time of its list (problems.go).
	// Of its actions, only dismiss is offered here.
	Source     string    `json:"source,omitempty"`
	SourceName string    `json:"sourceName,omitempty"`
	Reported   time.Time `json:"reported,omitzero"`
}

// CountProblems is how many problems a list tells of, with those that one of
// its entries stands for.
func CountProblems(ps []Problem) int {
	n := 0
	for _, p := range ps {
		n += max(p.More, 1)
	}
	return n
}

// maxSameProblems is how many files in error, and how many conflicts, are
// listed one by one for each folder. Beyond it a list is of no help to a
// person, and freezes what shows it; the state of the folder has them all.
const maxSameProblems = 50

// APIVersion goes up when a request of the API starts to say something that an
// older daemon would ignore without a word: a client that relies on it looks at
// Status.API first. 1: the number of deletions that are confirmed, and the
// trust level of a known device, kept when it is not given.
const APIVersion = 1

// Status is the global state for the API and the panel.
type Status struct {
	State    string `json:"state"`
	DeviceID string `json:"deviceId"`
	Name     string `json:"name"`
	Version  string `json:"version"`
	// API is the APIVersion of the daemon that answers, 0 from version 0.14.4
	// or before.
	API       int       `json:"api"`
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
	// Untrusted: the group takes this device for an untrusted node. It keeps
	// vaults, and one that was removed (Ignored) is taken back without a path.
	Untrusted bool `json:"untrusted,omitempty"`
}

// FolderStatus is a folder's state with its configuration.
type FolderStatus struct {
	engine.Status
	Devices []string `json:"devices"`
	Paused  bool     `json:"paused"`
	// OriginalsGone are those of the first Conflicts whose original does not
	// exist any more (runner.originalsGone).
	OriginalsGone []string `json:"originalsGone"`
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
	// Unwatched is why the changes made here are not all noticed as they
	// happen: the periodic rescan alone sees the others.
	Unwatched string `json:"unwatched,omitempty"`
	// KeyGeneration is the current folder key generation (0: none yet).
	KeyGeneration uint32 `json:"keyGeneration"`
	// receivable: something needed can come now (runner.canReceive).
	receivable bool
	// LastProgress is the last time an item was applied or a block of one
	// received, during a pull too, a pull found nothing to do, or what is to
	// receive could begin to come; LastPull* describe the latest finished
	// pull.
	LastProgress     time.Time `json:"lastProgress,omitzero"`
	LastPull         time.Time `json:"lastPull,omitzero"`
	LastPullApplied  int       `json:"lastPullApplied"`
	LastPullDeferred int       `json:"lastPullDeferred"`
	LastPullFailed   int       `json:"lastPullFailed"`
	// Waiting lists devices whose changes are needed but which are not
	// connected, with the number of entries waiting for each.
	Waiting map[string]int `json:"waiting,omitempty"`
	// The other way, as last counted (spread.go): Undelivered counts, for
	// each device that is not connected, the files made here that it has
	// not; Nowhere, those that no other device has.
	Undelivered map[string]int `json:"undelivered,omitempty"`
	Nowhere     int            `json:"nowhere,omitempty"`
	// alone counts, for each device, the files that it would take and no
	// other device has.
	alone map[string]int
	// Vault describes a vault kept by this untrusted node.
	Vault *VaultStatus `json:"vault,omitempty"`
	// Nodes are the untrusted nodes keeping this folder, as seen from here.
	Nodes []model.VaultPeer `json:"nodes"`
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
	// Damaged counts the blocks in use that this node's disk lost or
	// altered, asked again of the devices.
	Damaged int `json:"damaged,omitempty"`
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

// peerStatuses lists the known devices, with a date of last contact that can be
// counted from (past).
func (n *Node) peerStatuses() []model.PeerStatus {
	list, now := n.model.PeerStatuses(), n.now()
	n.mu.Lock()
	defer n.mu.Unlock()
	for i := range list {
		list[i].LastSeen = n.past(list[i].LastSeen, now)
	}
	return list
}

// past returns the date of a contact, or, when it is later than now, the moment
// when that was first found: it was noted while the clock was ahead, and the
// device would be there for as long. The date itself is kept as it is while this
// runs: the clock may be the one that is wrong, on a small computer that has not
// got the time from the network yet. Called with n.mu held.
func (n *Node) past(t, now time.Time) time.Time {
	now = now.Round(0) // what the clock shows, however long this has been running
	if !t.Round(0).After(now) {
		delete(n.early, t.UnixNano())
		return t
	}
	if found, ok := n.early[t.UnixNano()]; !ok || found.After(now) {
		n.early[t.UnixNano()] = now
	}
	return n.early[t.UnixNano()]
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
	for _, ps := range n.peerStatuses() {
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
	fc, ok := n.Config().Folder(id)
	if !ok {
		return FolderStatus{}, fmt.Errorf("%w: %s", ErrNotFound, id)
	}
	return n.folderStatus(*fc), nil
}

// Folders lists the folders' states.
func (n *Node) Folders() []FolderStatus {
	var out []FolderStatus
	for _, fc := range n.Config().Folders {
		out = append(out, n.folderStatus(fc))
	}
	return out
}

// folderStatus describes a configured folder. One that cannot be opened or
// read keeps what its configuration says of it, with the reason.
func (n *Node) folderStatus(fc config.Folder) FolderStatus {
	var fs FolderStatus
	r, err := n.runner(fc.ID)
	if err == nil {
		fs, err = n.runnerStatus(r)
		err = r.interrupted(err)
	}
	n.mu.Lock()
	k := n.keepers[fc.ID]
	switch {
	case k == nil:
	case err == nil:
		read := fs
		k.last = &read
	case errors.Is(err, ErrNotReady) && k.last != nil:
		// Between two engines it is as it was, and is scanned next.
		if fs = *k.last; fs.State != engine.StateError {
			fs.State = engine.StateScanning
		}
		err = nil
	}
	n.mu.Unlock()
	if err != nil {
		ft, _ := engine.ParseFolderType(fc.Type)
		path, perr := config.ExpandPath(fc.Path)
		switch {
		case ft == engine.Vault:
			path = n.vaultDir(fc.ID)
		case perr != nil:
			path = fc.Path
		}
		fs = FolderStatus{Status: engine.Status{ID: fc.ID, Label: fc.Label, Type: ft.String(), Path: path,
			State: engine.StateError, Error: err.Error()}}
		if errors.Is(err, ErrNotReady) || errors.Is(err, errNodeStopped) {
			fs.State, fs.Error = engine.StateScanning, ""
		}
	}
	if k != nil {
		if err := k.disk.failure(); err != nil {
			fs.State, fs.RootMissing = engine.StateError, false
			fs.Error = err.Error() + "; the folder goes on by itself once it is back"
		}
	}
	fs.Devices, fs.Paused = nonNil(fc.Devices), fc.Paused
	fs.Errors, fs.Conflicts = nonNil(fs.Errors), nonNil(fs.Conflicts)
	fs.OriginalsGone, fs.Nodes = nonNil(fs.OriginalsGone), nonNil(fs.Nodes)
	fs.Network, fs.MobileMaxFileSize = cmp.Or(fc.Network, config.NetworkAny), fc.MobileMaxFileSize
	fs.WaitingNetwork = n.model.Held(fc.ID)
	fs.SizeLimit = n.model.SizeLimit(fc.ID)
	return fs
}

// nonNil makes sure that a list is shown as one, even empty.
func nonNil[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}

// runnerStatus is the state of an open folder.
func (n *Node) runnerStatus(r *runner) (fs FolderStatus, err error) {
	id := r.cfg.ID
	if r.vf != nil {
		vs, err := r.vf.Status()
		if err != nil {
			return fs, err
		}
		fs.Status = engine.Status{ID: id, Label: r.cfg.Label, Type: engine.Vault.String(), Path: r.path, State: engine.StateIdle,
			LocalFiles: vs.Entries - vs.Deleted, LocalBytes: vs.Bytes, NeedFiles: vs.Needed, NeedBytes: vs.NeededBytes,
			Sequence: r.store.Sequence()}
		if vs.Needed > 0 {
			fs.State = engine.StateSyncing
		}
		if vs.Error != "" {
			fs.State, fs.Error = engine.StateError, vs.Error
		}
		fs.Vault = &VaultStatus{Entries: vs.Entries, Deleted: vs.Deleted, Blocks: vs.Blocks, Bytes: vs.Bytes,
			Needed: vs.Needed, NeededBytes: vs.NeededBytes, Damaged: vs.Damaged}
	} else {
		if fs.Status, err = r.eng.Status(); err != nil {
			return fs, err
		}
		if r.cfg.Paused && fs.State == engine.StateError {
			// It goes by what it met before the pause. The disk may well be
			// away on purpose: it is looked at again once resumed.
			fs.State, fs.Error, fs.RootMissing = engine.StateIdle, "", false
		}
		fs.OriginalsGone = r.originalsGone(fs.Conflicts)
		fs.KeyGeneration = n.FolderKeyGeneration(id)
		fs.Nodes = n.model.VaultPeers(id)
	}
	failure, unwatched := r.failing()
	if failure != "" && fs.State != engine.StateError {
		fs.State, fs.Error = engine.StateError, failure
	}
	fs.Unwatched = unwatched
	var ps engine.PullStats
	fs.LastProgress, fs.LastPull, ps = r.progress()
	fs.LastPullApplied, fs.LastPullDeferred, fs.LastPullFailed = ps.Applied, ps.Deferred, ps.Failed
	fs.HeldFiles = ps.Held
	var since time.Time
	if fs.receivable, since, err = r.canReceive(fs.Status); err != nil {
		return fs, err
	}
	if fs.State == engine.StateSyncing && !fs.receivable {
		fs.State = engine.StateIdle
	}
	if since.After(fs.LastProgress) {
		fs.LastProgress = since
	}
	if waiting, err := n.model.NeedSources(id); err == nil && len(waiting) > 0 {
		fs.Waiting = map[string]int{}
		for d, c := range waiting {
			fs.Waiting[d.String()] = c
		}
	}
	if r.db != nil && len(r.cfg.Devices) > 0 {
		n.tellSpread(r, &fs)
	}
	return fs, nil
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
		DeviceID: n.id.ID.String(), Name: cfg.Device.Name, Version: brand.Version, API: APIVersion,
		Folders: len(cfg.Folders), Devices: len(cfg.Peers), Listen: n.ListenAddrs(), Started: n.started,
		Problems:           []Problem{},
		Offered:            n.model.Offered(),
		Hub:                n.hubStatus(cfg),
		RefusedConnections: n.refused.Load(),
		Network:            n.Network(),
		Untrusted:          n.selfUntrusted(),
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
	seen := map[string]time.Time{} // a device never seen counts from when it was added
	connected := map[string]bool{}
	names := map[string]string{}
	n.mu.Lock()
	for id, t := range n.firstKnown {
		seen[id.String()] = n.past(t, now)
	}
	n.mu.Unlock()
	for _, d := range devices {
		lastSeen[d.ID], connected[d.ID], names[d.ID] = d.LastSeen, d.Connected, d.Name
		if id, err := identity.ParseDeviceID(d.ID); err == nil && d.Name == "" {
			names[d.ID] = n.deviceName(id)
		}
		if !d.LastSeen.IsZero() {
			seen[d.ID] = d.LastSeen
		}
		if d.Connected {
			st.Connected++
		}
	}
	add := func(p Problem) { st.Problems = append(st.Problems, p) }
	// addFirst adds problems of one kind in one folder, the first ones only.
	addFirst := func(ps []Problem, what string) {
		if left := len(ps) - maxSameProblems; left > 1 {
			ps = append(ps[:maxSameProblems], Problem{Level: ps[0].Level, Kind: ps[0].Kind, Folder: ps[0].Folder, More: left,
				Message: fmt.Sprintf("%d more %s: the state of the folder lists them all", left, what)})
		}
		st.Problems = append(st.Problems, ps...)
	}
	syncing := false
	if md := st.MobileData; md != nil && md.CapReached && st.Network == NetworkMetered {
		// Not what was used: the list of problems would then change with each
		// one sent, on mobile data.
		add(Problem{Level: StateWarning, Kind: "mobile-data-cap",
			Message: fmt.Sprintf("monthly cap of %d bytes of mobile data reached: no folder is synchronized on mobile data until next month", md.Cap)})
	}

	for _, p := range n.configProblems(cfg) {
		add(p)
	}
	for _, f := range n.Folders() {
		switch {
		case f.State == engine.StateError && f.RootMissing:
			add(Problem{Level: StateError, Kind: "root-missing", Folder: f.ID, Message: f.Error, Action: "rescan"})
		case f.State == engine.StateError && f.Error == engine.ErrNoAccess.Error():
			add(Problem{Level: StateError, Kind: "no-file-access", Folder: f.ID, Message: f.Error})
		case f.State == engine.StateError:
			add(Problem{Level: StateError, Kind: "folder-error", Folder: f.ID, Message: f.Error})
		case f.State == engine.StateScanning || f.State == engine.StateSyncing:
			syncing = true
		}
		if f.Unwatched != "" {
			add(Problem{Level: StateWarning, Kind: "watch-unavailable", Folder: f.ID,
				Message: "changes made to the files are not all seen before the next periodic rescan: " + f.Unwatched})
		}
		if f.PendingDeletions > 0 {
			add(Problem{Level: StateWarning, Kind: "mass-deletion", Folder: f.ID,
				Message: fmt.Sprintf("%d deletions wait for a confirmation", f.PendingDeletions), Action: "confirm-deletions"})
		}
		var files []Problem
		for _, e := range slices.Concat(f.Errors, n.model.Unannounced(f.ID)) {
			files = append(files, Problem{Level: StateWarning, Kind: "file-error", Folder: f.ID, Name: e.Name, Message: e.Message, Since: e.Time})
		}
		addFirst(files, "files in error")
		for _, d := range n.model.OfferedBy(f.ID) {
			add(Problem{Level: StateWarning, Kind: "share-one-sided", Folder: f.ID, Device: d.String(),
				Message: fmt.Sprintf("%s shares this folder, which is not shared with it here: nothing is exchanged with it", names[d.String()])})
		}
		files = nil
		for _, c := range f.Conflicts {
			files = append(files, Problem{Level: StateWarning, Kind: "conflict", Folder: f.ID, Name: c, Message: "conflict copy " + c, Action: "resolve-conflict",
				OriginalGone: slices.Contains(f.OriginalsGone, c)})
		}
		addFirst(files, "conflict copies")
		// What waits for each device: to come from it, to go to it.
		type wait struct{ in, out int }
		waits := map[string]wait{}
		for d, c := range f.Waiting {
			waits[d] = wait{in: c}
		}
		if d := goingTo(f, connected, seen); d != "" {
			waits[d] = wait{in: waits[d].in, out: f.alone[d]}
		}
		limit := time.Duration(cfg.Options.WaitingPeerHours) * time.Hour
		for _, d := range slices.Sorted(maps.Keys(waits)) {
			if !connected[d] && now.Sub(seen[d]) > limit {
				add(Problem{Level: StateWarning, Kind: "waiting-peer", Folder: f.ID, Device: d, Since: lastSeen[d],
					Message: waitingMessage(names[d], lastSeen[d], waits[d].in, waits[d].out)})
			}
		}
		if f.Vault != nil && f.Vault.Damaged > 0 {
			add(Problem{Level: StateError, Kind: "vault-block-corrupt", Folder: f.ID,
				Message: fmt.Sprintf("%d encrypted blocks are lost or damaged on this node's disk: they are not served, and asked again of the devices that have the files", f.Vault.Damaged)})
		}
		for _, vp := range f.Nodes {
			d := vp.Device.String()
			if vp.Error != "" {
				add(Problem{Level: StateError, Kind: "folder-error", Folder: f.ID, Device: d,
					Message: fmt.Sprintf("nothing more is sent to %s: %s", names[d], vp.Error)})
			}
			if vp.KeyRetired {
				add(Problem{Level: StateWarning, Kind: "vault-key-retired", Folder: f.ID, Device: d,
					Message: fmt.Sprintf("%s no longer accepts the key this device seals with: connect to another trusted device to receive the new key", names[d])})
			}
			if vp.Unreadable > 0 {
				add(Problem{Level: StateWarning, Kind: "vault-unreadable", Folder: f.ID, Device: d,
					Message: fmt.Sprintf("%d entries kept by %s are sealed with a key this device lacks", vp.Unreadable, names[d])})
			}
			if vp.PurgeBlocked > 0 {
				add(Problem{Level: StateWarning, Kind: "vault-purge-blocked", Folder: f.ID, Device: d,
					Message: fmt.Sprintf("%d entries kept by %s are only there under an older key: that key still opens them", vp.PurgeBlocked, names[d])})
			}
		}
		if f.receivable && now.Sub(f.LastProgress) > StallAfter {
			add(Problem{Level: StateWarning, Kind: "stalled", Folder: f.ID, Since: f.LastProgress,
				Message: fmt.Sprintf("%d items to receive, no progress since %s (last pull: %d applied, %d deferred, %d failed)",
					f.NeedFiles+f.NeedDeletions, formatSince(f.LastProgress), f.LastPullApplied, f.LastPullDeferred, f.LastPullFailed)})
		}
	}

	stale := time.Duration(cfg.Options.StaleDeviceDays) * 24 * time.Hour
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
			ref = seen[d.ID]
		}
		if !ref.IsZero() && now.Sub(ref) > stale {
			msg := fmt.Sprintf("%s not seen since %s", names[d.ID], formatSince(last))
			if last != d.LastSeen {
				msg += ", through " + cmp.Or(d.SeenVia.Name, "another device")
			}
			add(Problem{Level: StateWarning, Kind: "stale-device", Device: d.ID, Message: msg, Since: last})
		}
	}

	for _, p := range slices.Concat(n.saveProblems(), n.clockProblems(), n.keyProblems(cfg), n.shareProblems(cfg), n.sheetProblems(cfg, devices, now)) {
		add(p)
	}
	n.mu.Lock()
	if r := n.restore; r != nil {
		for _, d := range r.waiting() {
			add(Problem{Level: StateWarning, Kind: "restore-pending", Device: d, Since: r.Started, Action: "give-up-node",
				Message: fmt.Sprintf("restoration started %s: %s has not accepted this device yet; if it is given up, the files that it alone keeps do not come back unless the sheet is presented again",
					formatSince(r.Started), names[d])})
		}
	}
	for _, f := range slices.Sorted(maps.Keys(n.keyRotation)) {
		// Kept for a folder that was removed: added again, it has the same key.
		if _, ok := cfg.Folder(f); !ok {
			continue
		}
		r := n.keyRotation[f]
		add(Problem{Level: StateWarning, Kind: "key-rotation-needed", Folder: f, Device: r.Device, Since: r.Since,
			Message: fmt.Sprintf("%s was revoked and knew the key of this folder: renew it", r.Name), Action: "rotate-key"})
	}
	notices := slices.Collect(maps.Values(n.notices))
	n.mu.Unlock()
	n.hubProblems(cfg, now, add)
	slices.SortFunc(notices, func(a, b Problem) int {
		return cmp.Or(a.Since.Compare(b.Since), strings.Compare(noticeKey(a), noticeKey(b)))
	})
	st.Problems = append(st.Problems, notices...)
	return st, syncing
}

// goingTo returns the device that the files no other device has wait for: of
// those that would take them, the one seen last. There is none while one of
// them is connected, nor while the user or the network keeps the folder from
// being exchanged.
func goingTo(f FolderStatus, connected map[string]bool, seen map[string]time.Time) string {
	last := ""
	for _, d := range slices.Sorted(maps.Keys(f.alone)) {
		if connected[d] || f.Paused || f.WaitingNetwork {
			return ""
		}
		if last == "" || seen[d].After(seen[last]) {
			last = d
		}
	}
	return last
}

// waitingMessage tells what waits for an absent device, in each direction.
func waitingMessage(device string, seen time.Time, in, out int) string {
	var what []string
	if in > 0 {
		what = append(what, fmt.Sprintf("%d changes to receive from it", in))
	}
	if out > 0 {
		what = append(what, fmt.Sprintf("%d files to send to it, which no other device has", out))
	}
	absent := "absent since " + formatSince(seen)
	if seen.IsZero() {
		absent = "never seen"
	}
	return fmt.Sprintf("%s, %s: %s", device, absent, strings.Join(what, "; "))
}

func formatSince(t time.Time) string {
	if t.IsZero() {
		return "never"
	}
	return localTime(t).Format("2006-01-02 15:04")
}
