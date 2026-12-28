// Package node runs a device: configuration, folders, connections, events.
// The Linux daemon and the Android binding both drive a Node.
package node

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"google.golang.org/protobuf/proto"

	"hlekkr/core/brand"
	"hlekkr/core/config"
	"hlekkr/core/discovery"
	"hlekkr/core/engine"
	"hlekkr/core/identity"
	"hlekkr/core/model"
	"hlekkr/core/pairing"
	"hlekkr/core/protocol"
	"hlekkr/core/protocol/pb"
	"hlekkr/core/transport"
	"hlekkr/core/vault"
)

// Options configure a node.
type Options struct {
	Paths config.Paths
	Log   *slog.Logger
	// Secrets stores the identity; defaults to a file store in the state
	// directory (Android passes a Keystore-backed store).
	Secrets identity.SecretStore
	// Session tunes peer sessions (tests use short intervals).
	Session protocol.SessionOptions
	// DialBackoffMax caps the reconnection delay.
	DialBackoffMax time.Duration
	// DiscoveryInterval overrides the period of local discovery queries.
	DiscoveryInterval time.Duration
	// ProtocolMin and ProtocolMax override the advertised protocol
	// versions (compatibility tests).
	ProtocolMin, ProtocolMax uint32
	// HubCheckInterval is the period of a hub's public address check
	// (default DefaultHubCheckInterval).
	HubCheckInterval time.Duration
	// Limiter bounds incoming handshakes (default transport.NewLimiter).
	Limiter *transport.Limiter
	// ReportInterval is the shortest delay between two lists of this
	// device's problems for the group (default DefaultReportInterval).
	ReportInterval time.Duration
	// Announce, with local discovery off, still announces this device on
	// the LAN, from the addresses the host reports (phones, see
	// startDiscovery).
	Announce bool
	// Now replaces the clock (tests that let hours pass).
	Now func() time.Time
}

// lanDiscovery is local discovery as the node drives it.
type lanDiscovery interface {
	// Query starts a round now: ask for the others (if browsing) and
	// announce this device.
	Query()
	// SetPairing says in the announcements which device's pairing payload
	// this one is using; the zero ID ends it.
	SetPairing(id identity.DeviceID)
}

// Node is a running device.
type Node struct {
	paths config.Paths
	log   *slog.Logger
	opts  Options
	id    *identity.Identity
	model *model.Model
	bus   *EventBus

	ctx    context.Context
	cancel context.CancelFunc
	// lifecycleMu serializes Start and Stop. In particular, a Stop cannot
	// wait on the WaitGroup while a concurrent Start is still adding to it.
	lifecycleMu sync.Mutex
	// setupWG tracks folder opens which may outlive the initial running
	// check. Stop cancels first, waits for these opens, then snapshots resources.
	setupWG sync.WaitGroup
	wg      sync.WaitGroup

	cfgMu       sync.Mutex // serializes configuration changes
	stateSaveMu sync.Mutex
	groupSaveMu sync.Mutex
	secretsMu   sync.Mutex
	stopping    atomic.Bool
	// lifecycleGeneration invalidates delayed pairing callbacks across a
	// Stop/Start boundary.
	lifecycleGeneration atomic.Uint64
	mu                  sync.Mutex
	cfg                 *config.Config
	runners             map[string]*runner
	openErrs            map[string]string // folders that failed to open
	listeners           []net.Listener
	unlock              func() // releases the state directory's lock
	dialers             map[identity.DeviceID]*dialer
	sessions            map[identity.DeviceID]*sessionEntry
	// network: the current network as the host reports it (phones);
	// empty elsewhere. hostIPs: this device's addresses as the host
	// reports them (network.go).
	network    string
	hostIPs    []net.IP
	incompat   map[identity.DeviceID]string
	rejected   map[identity.DeviceID]time.Time
	firstKnown map[identity.DeviceID]time.Time
	started    time.Time
	// discovered: addresses found by local discovery, with the last time
	// each was seen.
	discovered map[identity.DeviceID]map[string]time.Time
	// disc is local discovery, nil when disabled: the mDNS service, or
	// announcements only (phones).
	disc lanDiscovery
	// lanPeer: a known device was found on the current network, which a
	// phone then announces itself on (startDiscovery).
	lanPeer bool
	// notices are problems caused by past events, kept until dismissed.
	notices map[string]Problem
	// ignoredStatements are hashes of untrusted statements already
	// reported, oldest first: a statement relayed again stays quiet.
	ignoredStatements []string
	// restored: devices this untrusted node knows through a recovery sheet
	// alone, with the keys their sheet covers (docs/CRYPTO.md §6.7).
	restored    map[identity.DeviceID][]restoredKey
	keyRotation map[string]rotationNeed

	// Problems shared within the group (problems.go): own is this device's
	// last list (ownKey its encoding, ownGenerated its time, kept across
	// restarts), remote the last list of each other device.
	own          *pb.ProblemReport
	ownKey       []byte
	ownGenerated int64
	remote       map[identity.DeviceID]*remoteReport
	reportKick   chan struct{}

	connMu sync.Mutex // serializes session registration (deduplication)

	group   *pairing.Group
	groupMu sync.Mutex // serializes statement processing
	tokens  *pairing.Tokens
	// pairWaiting: pairing sessions waiting for their request, oldest
	// first (servePairing).
	pairWaiting []*transport.Conn

	keysMu     sync.Mutex
	folderKeys map[string]*folderKey
	keyrings   map[string]*vault.Keyring // cache, cleared on any key change

	// records are the recovery sheets' public keys (docs/CRYPTO.md §6.7);
	// restore is a restoration from a sheet in progress, if any.
	records []*pb.RecoveryRecord
	restore *pendingRestore
	offerMu sync.Mutex // serializes the acceptance of offered vaults

	// redeem: the pairing payload this device is using, if any;
	// callbacks: when each pairing candidate address was last dialed back,
	// callbacksBusy those being dialed back (pair.go).
	redeem        *redeem
	callbacks     map[string]time.Time
	callbacksBusy map[string]bool

	// learned: public addresses that peers advertise for themselves.
	learned map[identity.DeviceID][]string
	hub     hubState
	hubKick chan struct{}
	// refused counts connections closed by the limiter.
	refused atomic.Uint64

	// metered: the network is metered (mobile data, mobiledata.go);
	// mobile counts its use this month, mobileCap is the monthly cap.
	metered   atomic.Bool
	mobile    mobileData
	mobileCap atomic.Int64
}

// New loads the configuration and identity. Nothing runs before Start.
func New(opts Options) (*Node, error) {
	if opts.Log == nil {
		opts.Log = slog.Default()
	}
	if opts.Secrets == nil {
		opts.Secrets = identity.FileStore{Dir: opts.Paths.StateDir}
	}
	if opts.DialBackoffMax == 0 {
		opts.DialBackoffMax = time.Minute
	}
	if opts.HubCheckInterval == 0 {
		opts.HubCheckInterval = DefaultHubCheckInterval
	}
	if opts.Limiter == nil {
		opts.Limiter = transport.NewLimiter()
	}
	if opts.ReportInterval == 0 {
		opts.ReportInterval = DefaultReportInterval
	}
	cfg, err := config.Load(opts.Paths.ConfigFile)
	if err != nil {
		return nil, err
	}
	id, created, err := identity.LoadOrCreate(opts.Secrets)
	if err != nil {
		return nil, fmt.Errorf("identity: %w", err)
	}
	n := &Node{
		paths: opts.Paths, log: opts.Log, opts: opts, id: id, cfg: cfg,
		bus:           newEventBus(),
		runners:       map[string]*runner{},
		openErrs:      map[string]string{},
		dialers:       map[identity.DeviceID]*dialer{},
		sessions:      map[identity.DeviceID]*sessionEntry{},
		incompat:      map[identity.DeviceID]string{},
		rejected:      map[identity.DeviceID]time.Time{},
		firstKnown:    map[identity.DeviceID]time.Time{},
		restored:      map[identity.DeviceID][]restoredKey{},
		discovered:    map[identity.DeviceID]map[string]time.Time{},
		notices:       map[string]Problem{},
		keyRotation:   map[string]rotationNeed{},
		group:         pairing.NewGroup(pairing.KeysOf(id)),
		folderKeys:    map[string]*folderKey{},
		keyrings:      map[string]*vault.Keyring{},
		learned:       map[identity.DeviceID][]string{},
		callbacks:     map[string]time.Time{},
		callbacksBusy: map[string]bool{},
		hubKick:       make(chan struct{}, 1),
		remote:        map[identity.DeviceID]*remoteReport{},
		reportKick:    make(chan struct{}, 1),
	}
	n.tokens = pairing.NewTokens(n.now)
	n.mobileCap.Store(cfg.Device.MobileDataCap)
	if created {
		n.log.Info("new device identity created", "id", id.ID.String())
	}
	if err := n.loadFolderKeys(); err != nil {
		return nil, err
	}
	if err := n.loadRestore(); err != nil {
		return nil, err
	}
	groupErr := n.loadGroup()
	n.model = model.New(id.ID, cfg.Device.Name, n.now, model.Hooks{
		FolderNeedsPull: n.folderNeedsPull,
		Event:           n.modelEvent,
		Statements:      n.handleStatements,
		GroupStatements: n.group.Statements,
		FolderKeys:      n.receiveFolderKeys,
		KeysFor:         n.keysFor,
		Advertise:       n.advertise,
		Advertised:      n.advertised,
		Keyring:         n.keyring,
		FolderOffered:   n.folderOffered,
		RecoveryRecords: n.receiveRecords,
		Records:         n.recoveryRecords,
	}, n.log)
	for _, p := range cfg.Peers {
		n.applyPeer(p)
	}
	n.model.SetIgnoredOffers(cfg.IgnoredIDs())
	n.loadState()
	n.revalidateGroup()
	if groupErr != nil && n.group.HasContents() {
		// Unmarshal may have skipped bad entries after loading valid ones.
		// Rewrite only that valid subset. A wholesale JSON/version failure
		// loads nothing and is left untouched for diagnosis.
		n.saveGroup()
	}
	return n, nil
}

func (n *Node) now() time.Time {
	if n.opts.Now != nil {
		return n.opts.Now()
	}
	return time.Now()
}

func (n *Node) publish(e model.Event) {
	if e.Time.IsZero() {
		e.Time = n.now()
	}
	n.bus.Publish(e)
}

// ID returns this device's identity.
func (n *Node) ID() identity.DeviceID { return n.id.ID }

// Name returns this device's name.
func (n *Node) Name() string { return n.model.Name() }

// Events returns the event bus.
func (n *Node) Events() *EventBus { return n.bus }

// Model exposes the model (tests, mobile binding).
func (n *Node) Model() *model.Model { return n.model }

// Config returns a copy of the current configuration.
func (n *Node) Config() *config.Config {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.cfg.Clone()
}

func (n *Node) applyPeer(p config.Peer) {
	id, err := identity.ParseDeviceID(p.ID)
	if err != nil {
		return
	}
	trust, _ := model.ParseTrust(p.Trust)
	n.model.SetDevice(model.Device{ID: id, Name: p.Name, Addresses: p.Addresses, Trust: trust, Hub: p.Hub})
	if _, ok := n.firstKnown[id]; !ok {
		n.firstKnown[id] = n.now()
	}
}

// Start opens the folders and starts listening and dialing.
func (n *Node) Start(ctx context.Context) error {
	n.lifecycleMu.Lock()
	defer n.lifecycleMu.Unlock()
	if n.cancel != nil {
		return errors.New("node is already started")
	}
	unlock, err := lockState(n.paths.StateDir)
	if err != nil {
		return err
	}
	n.unlock = unlock
	n.connMu.Lock()
	n.ctx, n.cancel = context.WithCancel(ctx)
	n.connMu.Unlock()
	n.stopping.Store(false)
	n.lifecycleGeneration.Add(1)
	n.started = n.now()
	n.revalidateGroup()
	cfg := n.Config()
	for _, fc := range cfg.Folders {
		n.startFolder(fc)
	}
	n.dropRevoked()
	n.checkRestored()
	cfg = n.Config()
	lc := net.ListenConfig{Control: reusePort}
	for _, addr := range cfg.Device.Listen {
		ln, err := lc.Listen(n.ctx, "tcp", addr)
		if err != nil {
			n.stopLocked()
			return fmt.Errorf("listen %s: %w", addr, err)
		}
		n.log.Info("listening", "addr", ln.Addr().String())
		n.mu.Lock()
		n.listeners = append(n.listeners, ln)
		n.mu.Unlock()
		n.wg.Add(1)
		go n.acceptLoop(ln)
	}
	for _, p := range cfg.Peers {
		if id, err := identity.ParseDeviceID(p.ID); err == nil {
			n.startDialer(id)
		}
	}
	n.wg.Add(2)
	go n.housekeeping()
	go n.mobileLoop()
	n.wg.Add(3)
	go n.hubLoop()
	go n.ddnsLoop()
	go n.reportLoop()
	n.startDiscovery(cfg)
	n.publish(model.Event{Type: "started", Device: n.id.ID.String(), Message: brand.Version})
	return nil
}

// startDiscovery runs mDNS: browsing always, announcing only when this
// device listens on every interface (an address bound to one host is not
// reachable through what the LAN sees).
//
// With local discovery off, Options.Announce keeps the announcements alone
// (phones, docs/PROTOCOL.md): the host browses with its own means and
// reports with DeviceFound. Announcing a stable ID on every network would
// let anyone there recognize the phone, so it only announces during a
// pairing, or on a network where it found a known device.
func (n *Node) startDiscovery(cfg *config.Config) {
	port := 0
	for _, a := range n.ListenAddrs() {
		host, p, err := net.SplitHostPort(a)
		if ip := net.ParseIP(host); err == nil && ip != nil && ip.IsUnspecified() {
			port, _ = strconv.Atoi(p)
			break
		}
	}
	if cfg.Device.LocalDiscovery != nil && !*cfg.Device.LocalDiscovery {
		if !n.opts.Announce || port == 0 {
			return
		}
		a := discovery.NewAnnouncer(discovery.AnnouncerConfig{Self: n.id.ID, Port: port, Log: n.log,
			Interval: n.opts.DiscoveryInterval, Addresses: n.hostAddresses,
			Active: func() bool {
				n.mu.Lock()
				defer n.mu.Unlock()
				return n.lanPeer && n.network != NetworkNone
			}})
		n.mu.Lock()
		n.disc = a
		n.mu.Unlock()
		n.wg.Add(1)
		go func() {
			defer n.wg.Done()
			a.Run(n.ctx)
		}()
		return
	}
	svc := discovery.New(discovery.Config{Self: n.id.ID, Port: port, Found: n.deviceFound,
		PairingFound: n.pairingFound, Log: n.log, Interval: n.opts.DiscoveryInterval})
	n.mu.Lock()
	n.disc = svc
	n.mu.Unlock()
	n.wg.Add(1)
	go func() {
		defer n.wg.Done()
		if err := svc.Run(n.ctx); err != nil {
			n.log.Warn("local discovery disabled", "err", err)
		}
	}()
}

func (n *Node) startFolder(fc config.Folder) {
	n.connMu.Lock()
	if n.ctx == nil || n.ctx.Err() != nil {
		n.connMu.Unlock()
		return
	}
	n.setupWG.Add(1)
	n.connMu.Unlock()
	defer n.setupWG.Done()
	r, err := n.openFolder(fc)

	// Register the runner and Add its goroutine under the same barrier as
	// Stop. If shutdown began while openFolder was running, close the
	// unstarted runner before releasing that barrier.
	n.connMu.Lock()
	if n.ctx == nil || n.ctx.Err() != nil {
		if r != nil {
			r.closeUnstarted()
		}
		n.connMu.Unlock()
		return
	}
	n.mu.Lock()
	if err != nil {
		n.openErrs[fc.ID] = err.Error()
		n.mu.Unlock()
		n.connMu.Unlock()
		n.log.Error("cannot open folder", "folder", fc.ID, "err", err)
		go n.publish(model.Event{Type: "folder-error", Folder: fc.ID, Message: err.Error()})
		return
	}
	delete(n.openErrs, fc.ID)
	n.runners[fc.ID] = r
	n.wg.Add(1)
	n.mu.Unlock()
	n.connMu.Unlock()
	go func() {
		defer n.wg.Done()
		r.run()
	}()
}

// Stop ends every activity and saves the state. It is idempotent, and is
// serialized with Start so concurrent lifecycle calls cannot add work while
// Stop is waiting for it.
func (n *Node) Stop() {
	n.lifecycleMu.Lock()
	defer n.lifecycleMu.Unlock()
	n.stopLocked()
}

// stopLocked is Stop with lifecycleMu held. Start uses it to clean up a
// partially started node without recursively taking the same mutex.
func (n *Node) stopLocked() {
	if n.cancel == nil {
		return
	}
	// Wait for an in-progress configuration mutation, then reject new ones.
	// Drain a secret write which began before the flag was set as well. Final
	// state and group saves are deliberately not subject to this flag.
	n.cfgMu.Lock()
	n.stopping.Store(true)
	n.cfgMu.Unlock()
	n.secretsMu.Lock()
	n.secretsMu.Unlock()
	// startSession holds connMu while checking ctx, registering a session and
	// adding its goroutines. Cancel under that barrier, then wait for folder
	// opens which began before cancellation. No new setup can be added after
	// the cancellation; the resource snapshot is taken only afterwards.
	n.connMu.Lock()
	n.lifecycleGeneration.Add(1)
	n.cancel()
	n.connMu.Unlock()
	n.setupWG.Wait()
	n.connMu.Lock()
	n.mu.Lock()
	for _, ln := range n.listeners {
		ln.Close()
	}
	var sessions []*protocol.Session
	for _, e := range n.sessions {
		sessions = append(sessions, e.s)
	}
	runners := make([]*runner, 0, len(n.runners))
	for _, r := range n.runners {
		runners = append(runners, r)
	}
	n.mu.Unlock()
	n.connMu.Unlock()
	for _, s := range sessions {
		s.Close("shutting down")
	}
	for _, r := range runners {
		r.stop()
	}
	n.wg.Wait()
	// No goroutine remains which could reference these runtime entries. Clear
	// them so a later Start cannot inherit closed listeners, cancelled dialers
	// or runners whose databases were already closed.
	n.mu.Lock()
	n.listeners = nil
	clear(n.sessions)
	clear(n.runners)
	clear(n.dialers)
	n.disc = nil
	n.mu.Unlock()
	n.saveState()
	if n.unlock != nil {
		n.unlock()
		n.unlock = nil
	}
	// Keep ctx for goroutines which read it during shutdown, but make a later
	// Start possible only after all of those goroutines have finished.
	n.connMu.Lock()
	n.cancel = nil
	n.connMu.Unlock()
}

// ListenAddrs returns the actual listening addresses.
func (n *Node) ListenAddrs() []string {
	n.mu.Lock()
	defer n.mu.Unlock()
	var out []string
	for _, ln := range n.listeners {
		out = append(out, ln.Addr().String())
	}
	return out
}

func (n *Node) folderNeedsPull(folder string) {
	n.mu.Lock()
	r := n.runners[folder]
	n.mu.Unlock()
	if r != nil {
		r.requestPull()
	}
}

func (n *Node) runner(id string) (*runner, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	r, ok := n.runners[id]
	if !ok {
		if msg, failed := n.openErrs[id]; failed {
			return nil, fmt.Errorf("folder %s could not be opened: %s", id, msg)
		}
		return nil, fmt.Errorf("%w: %s", ErrNotFound, id)
	}
	return r, nil
}

// ErrNotFound is returned for an unknown folder or device.
var ErrNotFound = errors.New("not found")

var errNodeStopped = errors.New("node is stopping")

// ---------------------------------------------------------------- actions

// Rescan asks a folder for an immediate scan.
func (n *Node) Rescan(folder string) error {
	r, err := n.runner(folder)
	if err != nil {
		return err
	}
	r.requestScan()
	return nil
}

// ConfirmDeletions lets a folder apply a pending mass deletion.
func (n *Node) ConfirmDeletions(folder string) error {
	r, err := n.runner(folder)
	if err != nil {
		return err
	}
	if r.eng == nil {
		return errVault
	}
	r.eng.ConfirmDeletions()
	r.requestPull()
	n.publish(model.Event{Type: "mass-deletion-confirmed", Folder: folder})
	return nil
}

// updateConfig applies fn to a copy of the configuration, validates and
// saves it, then makes it current.
func (n *Node) updateConfig(fn func(c *config.Config) error) (*config.Config, error) {
	if n.stopping.Load() {
		return nil, errNodeStopped
	}
	n.mu.Lock()
	c := n.cfg.Clone()
	n.mu.Unlock()
	if err := fn(c); err != nil {
		return nil, err
	}
	c.Defaults()
	if err := c.Validate(); err != nil {
		return nil, err
	}
	if n.stopping.Load() {
		return nil, errNodeStopped
	}
	if err := c.Save(n.paths.ConfigFile); err != nil {
		return nil, err
	}
	n.mu.Lock()
	n.cfg = c
	n.mu.Unlock()
	return c, nil
}

// AddPeer adds or updates a known device.
func (n *Node) AddPeer(p config.Peer) error {
	n.cfgMu.Lock()
	defer n.cfgMu.Unlock()
	id, err := identity.ParseDeviceID(p.ID)
	if err != nil {
		return err
	}
	if id == n.id.ID {
		return errors.New("this is this device's own ID")
	}
	p.ID = id.String()
	_, err = n.updateConfig(func(c *config.Config) error {
		if old, ok := c.Peer(id); ok {
			*old = p
		} else {
			c.Peers = append(c.Peers, p)
		}
		return nil
	})
	if err != nil {
		return err
	}
	n.applyPeer(p)
	n.startDialer(id)
	n.kickDialer(id)
	n.publish(model.Event{Type: "device-added", Device: id.String(), Message: p.Name})
	return nil
}

// ShareFolder adds devices to a folder.
func (n *Node) ShareFolder(folder string, ids ...identity.DeviceID) error {
	return n.setFolderDevices(folder, func(devs []string) ([]string, error) {
		for _, id := range ids {
			if !n.model.IsKnown(id) {
				return nil, fmt.Errorf("%w: device %s", ErrNotFound, id.Short())
			}
			if !slices.Contains(devs, id.String()) {
				devs = append(devs, id.String())
			}
		}
		return devs, nil
	})
}

// UnshareFolder removes a device from a folder.
func (n *Node) UnshareFolder(folder string, id identity.DeviceID) error {
	return n.setFolderDevices(folder, func(devs []string) ([]string, error) {
		return slices.DeleteFunc(devs, func(d string) bool { return d == id.String() }), nil
	})
}

func (n *Node) setFolderDevices(folder string, fn func([]string) ([]string, error)) error {
	n.cfgMu.Lock()
	defer n.cfgMu.Unlock()
	var fc config.Folder
	_, err := n.updateConfig(func(c *config.Config) error {
		f, ok := c.Folder(folder)
		if !ok {
			return fmt.Errorf("%w: folder %s", ErrNotFound, folder)
		}
		devs, err := fn(slices.Clone(f.Devices))
		if err != nil {
			return err
		}
		if slices.Equal(devs, f.Devices) {
			return errNoChange
		}
		f.Devices = devs
		fc = *f
		return nil
	})
	if errors.Is(err, errNoChange) {
		return nil
	}
	if err != nil {
		return err
	}
	n.restartFolder(fc)
	n.publish(model.Event{Type: "folder-devices-changed", Folder: folder, Count: len(fc.Devices)})
	return nil
}

// SetPaused pauses or resumes a folder.
func (n *Node) SetPaused(folder string, paused bool) error {
	n.cfgMu.Lock()
	defer n.cfgMu.Unlock()
	var fc config.Folder
	_, err := n.updateConfig(func(c *config.Config) error {
		f, ok := c.Folder(folder)
		if !ok {
			return fmt.Errorf("%w: folder %s", ErrNotFound, folder)
		}
		if f.Paused == paused {
			return errNoChange
		}
		f.Paused = paused
		fc = *f
		return nil
	})
	if errors.Is(err, errNoChange) {
		return nil
	}
	if err != nil {
		return err
	}
	n.restartFolder(fc)
	typ := "folder-resumed"
	if paused {
		typ = "folder-paused"
	}
	n.publish(model.Event{Type: typ, Folder: folder})
	return nil
}

// RemovePeer revokes a device: it is removed here and the signed revocation
// removes it from every member (SPEC.md §5).
func (n *Node) RemovePeer(id identity.DeviceID) error { return n.RevokePeer(id) }

// AddFolder adds a folder and starts it.
func (n *Node) AddFolder(f config.Folder) error {
	n.cfgMu.Lock()
	defer n.cfgMu.Unlock()
	if _, err := n.runner(f.ID); err == nil {
		return fmt.Errorf("folder %s already exists", f.ID)
	}
	// Accepting a folder a peer proposes, even one ignored: share it back
	// with the peer by default, and wait for its key instead of creating one.
	// An ignored folder is known from the configuration while its proposer
	// is not connected.
	o, offered := n.model.Offer(f.ID)
	if !offered {
		for _, i := range n.Config().IgnoredFolders {
			if i.ID == f.ID {
				o, offered = model.OfferedFolder{ID: i.ID, Label: i.Label, Device: i.Device}, true
			}
		}
	}
	if offered {
		if len(f.Devices) == 0 {
			f.Devices = []string{o.Device}
		}
		if f.Label == "" {
			f.Label = o.Label
		}
	}
	if f.Type != engine.Vault.String() {
		if err := n.ensureFolderKey(f.ID, offered); err != nil {
			return err
		}
	}
	c, err := n.updateConfig(func(c *config.Config) error {
		if _, ok := c.Folder(f.ID); ok {
			return fmt.Errorf("folder %s already exists", f.ID)
		}
		c.Folders = append(c.Folders, f)
		c.IgnoredFolders = slices.DeleteFunc(c.IgnoredFolders, func(i config.IgnoredFolder) bool { return i.ID == f.ID })
		return nil
	})
	if err != nil {
		return err
	}
	n.model.SetIgnoredOffers(c.IgnoredIDs())
	fc, _ := c.Folder(f.ID)
	n.startFolder(*fc)
	n.publish(model.Event{Type: "folder-added", Folder: f.ID, Message: fc.Path})
	return nil
}

// IgnoreOffer stops proposing a folder a peer offers: it is left out of
// the offers, here and after a restart, until it is added.
func (n *Node) IgnoreOffer(id string) error {
	n.cfgMu.Lock()
	defer n.cfgMu.Unlock()
	o, ok := n.model.Offer(id)
	if !ok {
		return fmt.Errorf("%w: offered folder %s", ErrNotFound, id)
	}
	c, err := n.updateConfig(func(c *config.Config) error {
		if !slices.Contains(c.IgnoredIDs(), id) {
			c.IgnoredFolders = append(c.IgnoredFolders, config.IgnoredFolder{ID: id, Label: o.Label, Device: o.Device})
		}
		return nil
	})
	if err != nil {
		return err
	}
	n.model.SetIgnoredOffers(c.IgnoredIDs())
	n.publish(model.Event{Type: "folder-offer-ignored", Folder: id, Device: o.Device, Message: o.Label})
	return nil
}

// RemoveFolder stops synchronizing a folder. Its files are left untouched;
// its index is deleted.
func (n *Node) RemoveFolder(id string) error {
	n.cfgMu.Lock()
	defer n.cfgMu.Unlock()
	var removed config.Folder
	_, err := n.updateConfig(func(c *config.Config) error {
		f, ok := c.Folder(id)
		if !ok {
			return fmt.Errorf("%w: folder %s", ErrNotFound, id)
		}
		removed = *f
		c.Folders = slices.DeleteFunc(c.Folders, func(f config.Folder) bool { return f.ID == id })
		return nil
	})
	if err != nil {
		return err
	}
	n.stopFolder(id)
	if removed.Type == engine.Vault.String() {
		// The encrypted copies may be the only ones left: they stay, and
		// adding the vault again finds them.
		n.publish(model.Event{Type: "folder-removed", Folder: id, Message: "encrypted copies kept in " + n.vaultDir(id)})
		return nil
	}
	for _, suffix := range []string{"", "-wal", "-shm"} {
		os.Remove(n.dbPath(id) + suffix)
	}
	n.publish(model.Event{Type: "folder-removed", Folder: id})
	return nil
}

func (n *Node) stopFolder(id string) {
	n.model.RemoveFolder(id)
	n.mu.Lock()
	r := n.runners[id]
	delete(n.runners, id)
	delete(n.openErrs, id)
	n.mu.Unlock()
	if r != nil {
		r.stop()
	}
}

func (n *Node) restartFolder(fc config.Folder) {
	n.stopFolder(fc.ID)
	n.startFolder(fc)
}

// ---------------------------------------------------------------- state

type persisted struct {
	LastSeen    map[string]time.Time    `json:"lastSeen"`
	FirstKnown  map[string]time.Time    `json:"firstKnown"`
	Notices     []Problem               `json:"notices,omitempty"`
	KeyRotation map[string]rotationNeed `json:"keyRotation,omitempty"`
	// IgnoredStatements: hashes of untrusted statements already reported.
	IgnoredStatements []string `json:"ignoredStatements,omitempty"`
	// Restored: on an untrusted node, the devices known through a recovery
	// sheet alone, with the keys their sheet covers.
	Restored map[string][]restoredKey `json:"restored,omitempty"`
	// Advertised: public addresses peers gave for themselves.
	Advertised map[string][]string `json:"advertised,omitempty"`
	// Recovery: public keys of the recovery sheets (docs/CRYPTO.md §6.7).
	Recovery [][]byte `json:"recovery,omitempty"`
	// MobileData: bytes exchanged on metered networks this month.
	MobileData *MobileData `json:"mobileData,omitempty"`
	// Remote: the last list of problems of each other device;
	// ReportGenerated: the time of this device's last list (problems.go).
	Remote          map[string]*remoteReport `json:"remote,omitempty"`
	ReportGenerated int64                    `json:"reportGenerated,omitempty"`
}

func (n *Node) statePath() string { return filepath.Join(n.paths.StateDir, "state.json") }

func (n *Node) loadState() {
	b, err := os.ReadFile(n.statePath())
	if err != nil {
		return
	}
	var p persisted
	if json.Unmarshal(b, &p) != nil {
		return
	}
	for s, t := range p.LastSeen {
		if id, err := identity.ParseDeviceID(s); err == nil {
			n.model.SetLastSeen(id, t)
		}
	}
	for s, t := range p.FirstKnown {
		if id, err := identity.ParseDeviceID(s); err == nil {
			n.firstKnown[id] = t
		}
	}
	for _, pr := range p.Notices {
		n.notices[noticeKey(pr)] = pr
	}
	for f, r := range p.KeyRotation {
		n.keyRotation[f] = r
	}
	n.ignoredStatements = p.IgnoredStatements
	for s, keys := range p.Restored {
		if id, err := identity.ParseDeviceID(s); err == nil {
			n.restored[id] = keys
		}
	}
	for _, b := range p.Recovery {
		r := &pb.RecoveryRecord{}
		if proto.Unmarshal(b, r) == nil && vault.ValidRecord(r) {
			n.records = append(n.records, r)
		}
	}
	n.records, _ = vault.MergeRecords(nil, n.records...)
	// Restored devices are loaded above; revalidate before using the group
	// to decide whether remote problem reports may be retained.
	n.revalidateGroup()
	for s, a := range p.Advertised {
		if id, err := identity.ParseDeviceID(s); err == nil {
			n.learned[id] = a
		}
	}
	if md := p.MobileData; md != nil {
		n.mobile.month, n.mobile.used = md.Month, md.Used
	}
	if n.canKeepProblemReports() {
		now := n.now()
		for s, r := range p.Remote {
			if id, err := identity.ParseDeviceID(s); err == nil && r != nil {
				generated, ok := boundReportGenerated(r.Generated, now)
				if !ok {
					delete(n.remote, id)
					continue
				}
				r.Generated = generated
				n.remote[id] = r
			}
		}
	}
	n.ownGenerated = p.ReportGenerated
}

func (n *Node) saveState() {
	n.stateSaveMu.Lock()
	defer n.stateSaveMu.Unlock()
	p := persisted{LastSeen: map[string]time.Time{}, FirstKnown: map[string]time.Time{}}
	for _, ps := range n.model.PeerStatuses() {
		if !ps.LastSeen.IsZero() {
			p.LastSeen[ps.Device.ID.String()] = ps.LastSeen
		}
	}
	n.mu.Lock()
	for id, t := range n.firstKnown {
		p.FirstKnown[id.String()] = t
	}
	for _, pr := range n.notices {
		p.Notices = append(p.Notices, pr)
	}
	slices.SortFunc(p.Notices, func(a, b Problem) int { return strings.Compare(noticeKey(a), noticeKey(b)) })
	if len(n.keyRotation) > 0 {
		p.KeyRotation = maps.Clone(n.keyRotation)
	}
	p.IgnoredStatements = slices.Clone(n.ignoredStatements)
	for id, keys := range n.restored {
		if p.Restored == nil {
			p.Restored = map[string][]restoredKey{}
		}
		p.Restored[id.String()] = keys
	}
	for _, r := range n.records {
		if b, err := proto.Marshal(r); err == nil {
			p.Recovery = append(p.Recovery, b)
		}
	}
	for id, a := range n.learned {
		if p.Advertised == nil {
			p.Advertised = map[string][]string{}
		}
		p.Advertised[id.String()] = slices.Clone(a)
	}
	for id, r := range n.remote {
		if p.Remote == nil {
			p.Remote = map[string]*remoteReport{}
		}
		c := *r
		c.Problems = slices.Clone(r.Problems)
		p.Remote[id.String()] = &c
	}
	p.ReportGenerated = n.ownGenerated
	n.mu.Unlock()
	if month, used := n.mobile.get(n.now()); used > 0 {
		p.MobileData = &MobileData{Month: month, Used: used}
	}
	b, _ := json.MarshalIndent(p, "", "  ")
	if err := writeAtomicFile(n.statePath(), b); err != nil {
		n.log.Error("save state", "err", err)
	}
}

func (n *Node) housekeeping() {
	defer n.wg.Done()
	t := time.NewTicker(5 * time.Minute)
	defer t.Stop()
	for {
		select {
		case <-n.ctx.Done():
			return
		case <-t.C:
			n.pruneConnectionMaps()
			n.saveState()
		}
	}
}

// ---------------------------------------------------------------- notices

func noticeKey(p Problem) string { return p.Kind + "|" + p.Folder + "|" + p.Device }

// addNotice records a problem caused by an event; it stays until dismissed.
func (n *Node) addNotice(p Problem) {
	n.mu.Lock()
	n.notices[noticeKey(p)] = p
	n.mu.Unlock()
	n.saveState()
	signal(n.reportKick)
}

// Dismiss removes the notices matching kind and, when not empty, folder and
// device. It returns how many were removed.
func (n *Node) Dismiss(kind, folder, device string) int {
	n.mu.Lock()
	removed := 0
	for k, p := range n.notices {
		if p.Kind == kind && (folder == "" || p.Folder == folder) && (device == "" || p.Device == device) {
			delete(n.notices, k)
			removed++
		}
	}
	n.mu.Unlock()
	if removed > 0 {
		n.saveState()
		signal(n.reportKick)
	}
	return removed
}

// ResolveConflict settles a conflict copy (engine.KeepOriginal,
// KeepConflict or KeepBoth) and returns the name kept.
func (n *Node) ResolveConflict(folder, name, keep string) (string, error) {
	r, err := n.runner(folder)
	if err != nil {
		return "", err
	}
	if r.eng == nil {
		return "", errVault
	}
	kept, err := r.eng.ResolveConflict(name, keep)
	if err != nil {
		return "", err
	}
	r.requestScan()
	return kept, nil
}

// Conflict is a conflict copy with the file it conflicts with and the names
// of the devices that wrote each.
type Conflict struct {
	engine.ConflictInfo
	By         string `json:"by,omitempty"`
	OriginalBy string `json:"originalBy,omitempty"`
}

// Conflicts describes a folder's conflict copies.
func (n *Node) Conflicts(folder string) ([]Conflict, error) {
	r, err := n.runner(folder)
	if err != nil {
		return nil, err
	}
	if r.eng == nil {
		return nil, errVault
	}
	st, err := r.eng.Status()
	if err != nil {
		return nil, err
	}
	names := map[string]string{n.id.ID.Short(): n.Config().Device.Name}
	for _, d := range n.model.Devices() {
		names[d.ID.Short()] = d.Name
	}
	who := func(short string) string {
		if s, ok := names[short]; ok && s != "" {
			return s
		}
		return short
	}
	out := []Conflict{}
	for _, name := range st.Conflicts {
		ci, err := r.eng.Conflict(name)
		if err != nil {
			continue // resolved meanwhile
		}
		out = append(out, Conflict{ConflictInfo: ci, By: who(ci.Author), OriginalBy: who(ci.OriginalAuthor)})
	}
	return out, nil
}
