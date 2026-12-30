// Package node runs a device: configuration, folders, connections, events.
// The Linux daemon and the Android binding both drive a Node.
package node

import (
	"bytes"
	"cmp"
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
	"hlekkr/core/fsys"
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
	// Access, if set, tells whether the system shows this process all that
	// a path holds, asked each time a folder there is about to be used
	// (phones, engine.ErrNoAccess).
	Access func(path string) bool
	// Applied, if set, is given the names of the files a folder has just
	// received, replaced or deleted, in the batches it writes them (phones,
	// whose gallery only shows what it is told of). It must not call the
	// node.
	Applied func(root string, names []string)
	// MobileMaxFileSize is the limit that the folders of a restoration get on
	// metered networks, zero for none: nobody could choose one before their
	// files come (phones).
	MobileMaxFileSize int64
	// FreePort: when a port of the configuration cannot be listened on,
	// another one is, or none: a phone calls the others anyway, and may hold
	// a second copy of the app, in a work profile.
	FreePort bool
	// NewDevice is what the configuration says of this device as long as its
	// file is missing or empty (default: what config.Load makes of none). The
	// first change that is saved writes it.
	NewDevice *config.Device
	// Now replaces the clock (tests that let hours pass).
	Now func() time.Time
	// LocalAddrs lists this device's addresses (default net.InterfaceAddrs).
	// It is asked every NetworkCheck (default defaultNetworkCheck), unless the
	// host reports the network itself (SetNetwork).
	LocalAddrs   func() ([]net.Addr, error)
	NetworkCheck time.Duration
	// FS opens the directory of a folder (default fsys.NewBasicFS).
	FS func(root string) (fsys.FS, error)
	// StorageWait is how long the disk of a folder is given to answer one
	// question, and a request that needs it to be dealt with (default
	// defaultStorageWait).
	StorageWait time.Duration
}

const defaultStorageWait = 10 * time.Second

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
	wg          sync.WaitGroup // of what runs beside the folders (keepers)

	cfgMu       sync.Mutex // serializes configuration changes
	stateSaveMu sync.Mutex
	groupSaveMu sync.Mutex
	secretsMu   sync.Mutex
	unsaved     map[string]error // files that could not be written (noteSave)
	stopping    atomic.Bool
	// lifecycleGeneration invalidates delayed pairing callbacks across a
	// Stop/Start boundary.
	lifecycleGeneration atomic.Uint64
	mu                  sync.Mutex
	cfg                 *config.Config
	configEdited        atomic.Bool // config.toml, by someone else (configProblems)
	configLost          string      // the configuration this device had (withoutConfig)
	// keepers run the folders. One that was removed stays until its engine
	// has ended, and so does any of them after a stop.
	keepers   map[string]*keeper
	listeners []net.Listener
	unlock    func() // releases the state directory's lock
	dialers   map[identity.DeviceID]*dialer
	sessions  map[identity.DeviceID]*sessionEntry
	// network: the current network as the host reports it (phones);
	// empty elsewhere. hostIPs: this device's addresses as the host
	// reports them; lan: the network they were last on (network.go).
	network    string
	hostIPs    []net.IP
	lan        []string
	incompat   map[identity.DeviceID]string
	rejected   map[identity.DeviceID]time.Time
	told       map[identity.DeviceID]told
	firstKnown map[identity.DeviceID]time.Time
	// early: the dates kept of a contact with a device that are later than now
	// (Unix nanoseconds), and when each one was first found so (past).
	early map[int64]time.Time
	// postdated: announcements dated too far ahead, by hash (hearAgain).
	postdated map[[32]byte]received
	started   time.Time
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
	// alone, with the keys their sheet covers (docs/CRYPTO.md §6.7). untold:
	// those it removed since, that have not heard it yet (tellRemoved).
	restored    map[identity.DeviceID][]restoredKey
	untold      map[identity.DeviceID]bool
	keyRotation map[string]rotationNeed

	// Problems shared within the group (problems.go): own is this device's
	// last list (ownKey its encoding, ownGenerated its time, kept across
	// restarts), remote the last list of each other device.
	own          *pb.ProblemReport
	ownKey       []byte
	ownGenerated int64
	ownMade      time.Time // when it was made, for time.Since
	remote       map[identity.DeviceID]*remoteReport
	received     receivedLists // problems.go
	reportKick   chan struct{}

	connMu sync.Mutex // serializes session registration (deduplication)
	// netMu serializes the changes of network and what each makes of the
	// folders: the last one wins. Taken after cfgMu.
	netMu sync.Mutex

	group *pairing.Group
	// registryMu: the registry decides on statements, received or signed
	// here, as a whole. Nothing is waited for with it held.
	registryMu sync.Mutex
	// heard is what this device has yet to follow, one change at a time
	// (groupMu); groupKick asks for it.
	heard     heard
	groupMu   sync.Mutex
	groupKick chan struct{}
	tokens    *pairing.Tokens
	// pairWaiting: pairing sessions waiting for their request, oldest
	// first (servePairing). answerMu: a request is being dealt with
	// (answerPairing). pairMu: a payload is being used (UsePairing);
	// pairAnswer: where its creator's answer is expected (askInSession).
	pairWaiting []*transport.Conn
	answerMu    sync.Mutex
	pairMu      sync.Mutex
	pairAnswer  *pairAnswer

	keysMu     sync.Mutex
	folderKeys map[string]*folderKey
	keyrings   map[string]*vault.Keyring // cache, cleared on any key change
	keysAside  []keysAside               // received, to be saved later

	// records are the recovery sheets' public keys (docs/CRYPTO.md §6.7),
	// recordsAt when they last changed since the start; restore is a
	// restoration from a sheet in progress, if any.
	records   []*pb.RecoveryRecord
	recordsAt time.Time
	restore   *pendingRestore
	offerMu   sync.Mutex // serializes the acceptance of offered vaults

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
	// hubFlags: whether each peer last said that it is a hub (advertised);
	// advertKick asks for this and learned to be saved.
	hubFlags   map[identity.DeviceID]bool
	advertKick chan struct{}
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
	if opts.DialBackoffMax <= 0 {
		opts.DialBackoffMax = time.Minute
	}
	if opts.HubCheckInterval <= 0 {
		opts.HubCheckInterval = DefaultHubCheckInterval
	}
	if opts.Limiter == nil {
		opts.Limiter = transport.NewLimiter()
	}
	if opts.ReportInterval <= 0 {
		opts.ReportInterval = DefaultReportInterval
	}
	if opts.LocalAddrs == nil {
		opts.LocalAddrs = net.InterfaceAddrs
	}
	if opts.NetworkCheck <= 0 {
		opts.NetworkCheck = defaultNetworkCheck
	}
	if opts.FS == nil {
		opts.FS = func(root string) (fsys.FS, error) { return fsys.NewBasicFS(root) }
	}
	if opts.StorageWait <= 0 {
		opts.StorageWait = defaultStorageWait
	}
	cfg, err := config.Load(opts.Paths.ConfigFile)
	if err != nil {
		return nil, err
	}
	if opts.NewDevice != nil && configGone(opts.Paths.ConfigFile) {
		cfg.Device = *opts.NewDevice
		cfg.Defaults()
	}
	id, created, err := identity.LoadOrCreate(opts.Secrets)
	if err != nil {
		return nil, fmt.Errorf("identity: %w", err)
	}
	n := &Node{
		paths: opts.Paths, log: opts.Log, opts: opts, id: id, cfg: cfg,
		bus:           newEventBus(),
		keepers:       map[string]*keeper{},
		dialers:       map[identity.DeviceID]*dialer{},
		sessions:      map[identity.DeviceID]*sessionEntry{},
		incompat:      map[identity.DeviceID]string{},
		rejected:      map[identity.DeviceID]time.Time{},
		told:          map[identity.DeviceID]told{},
		firstKnown:    map[identity.DeviceID]time.Time{},
		early:         map[int64]time.Time{},
		postdated:     map[[32]byte]received{},
		restored:      map[identity.DeviceID][]restoredKey{},
		untold:        map[identity.DeviceID]bool{},
		discovered:    map[identity.DeviceID]map[string]time.Time{},
		notices:       map[string]Problem{},
		keyRotation:   map[string]rotationNeed{},
		group:         pairing.NewGroup(pairing.KeysOf(id)),
		groupKick:     make(chan struct{}, 1),
		unsaved:       map[string]error{},
		folderKeys:    map[string]*folderKey{},
		keyrings:      map[string]*vault.Keyring{},
		learned:       map[identity.DeviceID][]string{},
		hubFlags:      map[identity.DeviceID]bool{},
		advertKick:    make(chan struct{}, 1),
		callbacks:     map[string]time.Time{},
		callbacksBusy: map[string]bool{},
		hubKick:       make(chan struct{}, 1),
		remote:        map[identity.DeviceID]*remoteReport{},
		received:      newReceivedLists(),
		reportKick:    make(chan struct{}, 1),
	}
	n.tokens = pairing.NewTokens(n.now)
	n.mobileCap.Store(cfg.Device.MobileDataCap)
	if created {
		n.log.Info("new device identity created", "id", id.ID.String())
	}
	for _, w := range cfg.Warnings {
		n.log.Warn("setting that cannot be used", "file", opts.Paths.ConfigFile, "setting", w)
	}
	if err := n.loadFolderKeys(); err != nil {
		return nil, err
	}
	if err := n.loadRestore(); err != nil {
		return nil, err
	}
	damaged, err := n.loadGroup()
	if err != nil {
		return nil, err
	}
	n.model = model.New(id.ID, cfg.Device.Name, n.now, model.Hooks{
		FolderNeedsPull: n.folderNeedsPull,
		Event:           n.modelEvent,
		Statements:      n.receiveStatements,
		GroupStatements: n.group.Statements,
		FolderKeys:      n.receiveFolderKeys,
		KeysFor:         n.keysFor,
		Advertise:       n.advertise,
		Advertised:      n.advertised,
		Keyring:         n.keyring,
		FolderOffered:   n.folderOffered,
		RecoveryRecords: n.receiveRecords,
		Records:         n.recordsFor,
		PurgeAsked:      n.purgeAsked,
		Shares:          n.shares,
	}, n.log)
	for _, p := range cfg.Peers {
		n.applyPeer(p)
	}
	n.model.SetIgnoredOffers(cfg.IgnoredIDs())
	if err := n.loadState(); err != nil {
		return nil, err
	}
	if created && len(cfg.Peers) > 0 {
		n.addNotice(Problem{Level: StateError, Kind: "new-identity", Action: "dismiss", Since: n.now(),
			Message: fmt.Sprintf("%s holds no identity, although the configuration names %d devices: this device has a new one, which they do not know. Put the lost directory back, or remove this device from the group and pair it again", opts.Paths.StateDir, len(cfg.Peers))})
	}
	if cleared := n.group.Cleared(); len(cleared) > 0 {
		// An earlier version took them out of the configuration, not the user.
		for _, id := range cleared {
			n.forgetFirst(id)
		}
		// In this order: only the registry of that version tells it.
		n.saveState()
		n.saveGroup()
	}
	n.revalidateGroup()
	if damaged != nil {
		n.repairGroup(*damaged)
	}
	if n.configLost = n.lostConfig(); n.configLost != "" {
		n.log.Error("the configuration of this device is gone, nothing is synchronized", "file", opts.Paths.ConfigFile)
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

// shares lists the folders of the configuration, with the devices each one is
// shared with.
func (n *Node) shares() map[string][]identity.DeviceID {
	out := map[string][]identity.DeviceID{}
	for _, f := range n.Config().Folders {
		out[f.ID] = deviceIDs(f.Devices)
	}
	return out
}

// deviceIDs parses the device list of a folder.
func deviceIDs(list []string) (out []identity.DeviceID) {
	for _, s := range list {
		if id, err := identity.ParseDeviceID(s); err == nil {
			out = append(out, id)
		}
	}
	return out
}

func (n *Node) applyPeer(p config.Peer) {
	id, err := identity.ParseDeviceID(p.ID)
	if err != nil {
		return
	}
	trust, _ := model.ParseTrust(p.Trust)
	if p.Restored {
		n.markRestored(id)
	}
	n.model.SetDevice(model.Device{ID: id, Name: p.Name, Addresses: p.Addresses, Trust: trust, Hub: p.Hub})
	n.mu.Lock()
	defer n.mu.Unlock()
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
	if n.unlock != nil {
		n.mu.Lock()
		defer n.mu.Unlock()
		return fmt.Errorf("the last run has not ended: the storage of folder %s does not answer",
			strings.Join(slices.Sorted(maps.Keys(n.keepers)), ", "))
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
	n.cfgMu.Lock() // the index of a folder being added is not a stray one
	cfg := n.Config()
	n.dropStrayIndexes(cfg)
	var folders []*keeper
	for _, fc := range cfg.Folders {
		folders = append(folders, n.keepFolder(fc))
	}
	n.cfgMu.Unlock()
	// A folder whose storage does not answer comes later.
	n.settle(n.opts.StorageWait/2, folders...)
	if n.withoutConfig() == "" {
		// These forget what concerns devices that were removed: here the file
		// that names them is gone, and may come back.
		n.followRegistry()
		n.checkRestored()
		n.checkRestore()
	}
	n.completeKeys()
	cfg = n.Config()
	lc := net.ListenConfig{Control: reusePort}
	for _, addr := range cfg.Device.Listen {
		ln, err := lc.Listen(n.ctx, "tcp", addr)
		if err != nil && n.opts.FreePort {
			n.log.Warn("port not available, taking another one", "addr", addr, "err", err)
			if ln, err = listenElsewhere(n.ctx, lc, addr); err != nil {
				n.log.Warn("not listening: this device only calls the others", "err", err)
				continue
			}
		}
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
	n.wg.Add(5)
	go n.housekeeping()
	go n.networkLoop()
	go n.followLoop()
	go n.mobileLoop()
	go n.advertisedLoop()
	n.wg.Add(3)
	go n.hubLoop()
	go n.ddnsLoop()
	go n.reportLoop()
	n.startDiscovery(cfg)
	n.publish(model.Event{Type: "started", Device: n.id.ID.String(), Message: brand.Version})
	return nil
}

// listenElsewhere listens on a free port, on the same interfaces.
func listenElsewhere(ctx context.Context, lc net.ListenConfig, addr string) (net.Listener, error) {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	return lc.Listen(ctx, "tcp", net.JoinHostPort(host, "0"))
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

// Stop ends every activity and saves the state. It is idempotent, and is
// serialized with Start so concurrent lifecycle calls cannot add work while
// Stop is waiting for it.
//
// A folder whose storage does not answer may still be at work when it returns:
// the state directory stays locked until it ends.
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
	// Cancel, then close every connection, before waiting for anything: a
	// configuration change holds cfgMu while it tells the peers, and one that
	// went silent keeps it there until its connection is closed. startSession
	// and keepFolder hold connMu while they check ctx and register what they
	// start: under that barrier, nothing is added after the cancellation.
	n.connMu.Lock()
	n.lifecycleGeneration.Add(1)
	n.cancel()
	n.mu.Lock()
	for _, ln := range n.listeners {
		ln.Close()
	}
	var closing sync.WaitGroup
	for _, e := range n.sessions {
		closing.Go(func() { e.s.Close("shutting down") })
	}
	for _, c := range n.pairWaiting {
		closing.Go(func() { c.Close() })
	}
	n.mu.Unlock()
	n.connMu.Unlock()
	closing.Wait()
	n.saveHubFlags()
	n.retrySaves()
	// Wait for an in-progress configuration mutation, then reject new ones.
	// Drain a secret write which began before the flag was set as well. Final
	// state and group saves are deliberately not subject to this flag.
	n.cfgMu.Lock()
	n.stopping.Store(true)
	n.cfgMu.Unlock()
	n.secretsMu.Lock()
	n.secretsMu.Unlock()
	n.wg.Wait()
	// No goroutine remains which could reference these runtime entries. Clear
	// them so a later Start cannot inherit closed listeners or cancelled
	// dialers.
	n.mu.Lock()
	n.listeners = nil
	clear(n.sessions)
	clear(n.dialers)
	n.disc = nil
	n.mu.Unlock()
	n.followGroup() // what the last messages brought is saved
	n.saveState()   // before the wait for the folders, which may be cut short
	if left := n.endFolders(); len(left) == 0 {
		n.unlock()
		n.unlock = nil
	} else {
		go func() {
			for _, k := range left {
				<-k.done
			}
			n.lifecycleMu.Lock()
			defer n.lifecycleMu.Unlock()
			n.unlock()
			n.unlock = nil
		}()
	}
	// Keep ctx for goroutines which read it during shutdown, but make a later
	// Start possible only after all of those goroutines have finished.
	n.connMu.Lock()
	n.cancel = nil
	n.connMu.Unlock()
}

// endFolders waits for the folders to end, which their context asks them to. It
// returns those at work on a storage that does not answer, or that takes too
// long: the service manager only waits for so long, and kills the process then.
func (n *Node) endFolders() (left []*keeper) {
	n.mu.Lock()
	keepers := slices.Collect(maps.Values(n.keepers))
	n.mu.Unlock()
	late, cancel := context.WithTimeout(context.Background(), 6*n.opts.StorageWait)
	defer cancel()
	for _, k := range keepers {
		select {
		case <-k.done:
			continue
		case <-k.disk.silence():
		case <-late.Done():
		}
		select {
		case <-k.done:
		default:
			n.log.Warn("stopping without a folder, which waits for its storage", "folder", k.id)
			left = append(left, k)
		}
	}
	return left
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
	if r, err := n.runner(folder); err == nil {
		r.requestPull()
	}
}

// ErrNotFound is returned for an unknown folder or device.
var ErrNotFound = errors.New("not found")

// ErrInternal is wrapped by the errors that come from this device rather
// than from the request: a file of the configuration or of the state that
// cannot be written.
var ErrInternal = errors.New("internal error")

var errNodeStopped = errors.New("node is stopping")

// ---------------------------------------------------------------- actions

// Rescan asks a folder for an immediate scan. A folder that could not be
// opened is tried again first; one that is being opened is scanned then.
func (n *Node) Rescan(folder string) error {
	if f, ok := n.Config().Folder(folder); ok && f.Paused {
		return errPaused(folder)
	}
	r, err := n.runner(folder)
	if err != nil {
		if k := n.tryAgain(folder); k != nil {
			n.settle(n.opts.StorageWait, k)
			_, err = n.runner(folder)
		}
		if errors.Is(err, ErrNotReady) {
			return nil
		}
		return err
	}
	r.requestScan()
	return nil
}

// errPaused refuses what a paused folder would only do once resumed.
func errPaused(folder string) error {
	return fmt.Errorf("folder %s is paused: resume it first", folder)
}

// ConfirmDeletions lets a folder apply a pending mass deletion. count is the
// number of deletions the user was shown, 0 when it is not known
// (engine.Folder.ConfirmDeletions).
func (n *Node) ConfirmDeletions(folder string, count int) error {
	r, err := n.runner(folder)
	if err != nil {
		return err
	}
	if r.eng == nil {
		return errVault
	}
	if r.cfg.Paused {
		return errPaused(folder)
	}
	if err := r.eng.ConfirmDeletions(count); err != nil {
		return err
	}
	r.requestPull()
	r.eng.Interrupt() // the pull in progress, if any, holds the deletions back
	n.publish(model.Event{Type: "mass-deletion-confirmed", Folder: folder})
	return nil
}

// updateConfig applies fn to a copy of the configuration, validates and
// saves it, then makes it current.
func (n *Node) updateConfig(fn func(c *config.Config) error) (*config.Config, error) {
	c, err := n.draftConfig(fn)
	if err != nil {
		return nil, err
	}
	if err := n.commitConfig(c); err != nil {
		return nil, err
	}
	return c, nil
}

// draftConfig applies fn to a copy of the configuration and validates it:
// what a request leads to is known before anything is written.
func (n *Node) draftConfig(fn func(c *config.Config) error) (*config.Config, error) {
	if n.stopping.Load() {
		return nil, errNodeStopped
	}
	c := n.Config()
	if err := fn(c); err != nil {
		return nil, err
	}
	c.Defaults()
	if err := c.Validate(); err != nil {
		return nil, err
	}
	return c, nil
}

// commitConfig saves a draft and makes it current.
func (n *Node) commitConfig(c *config.Config) error {
	if n.stopping.Load() {
		return errNodeStopped
	}
	if lost := n.withoutConfig(); lost != "" && len(c.Folders)+len(c.Peers) == 0 {
		// The next start would find a file, and take the folders for removed.
		return errors.New(lost)
	}
	if err := c.Save(n.paths.ConfigFile); errors.Is(err, config.ErrChanged) {
		return err // the user's doing, reported by configProblems
	} else if err != nil {
		return fmt.Errorf("%w: %w", ErrInternal, err)
	}
	n.mu.Lock()
	n.cfg, n.configLost = c, ""
	n.mu.Unlock()
	n.noteSave(n.paths.ConfigFile, nil)
	return nil
}

// withoutConfig tells what is missing while this device runs without the
// configuration it had, "" otherwise. That ends with the first folder or
// device that is declared again.
func (n *Node) withoutConfig() string {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.configLost
}

// lostConfig tells that the configuration file is missing or empty although
// the state has folders or other devices, "" if that is not so. An identity
// alone is that of a device never configured.
func (n *Node) lostConfig() string {
	if !configGone(n.paths.ConfigFile) {
		return ""
	}
	var devices, folders []string
	for _, st := range n.group.Members() {
		name := n.deviceName(st.Subject)
		if trust := trustFromPB(st.Body.Trust); trust != model.Trusted {
			name += " (" + trust.String() + ")"
		}
		devices = append(devices, name)
	}
	files, _ := os.ReadDir(filepath.Dir(n.dbPath("")))
	for _, f := range files {
		if id, ok := strings.CutSuffix(f.Name(), ".db"); ok {
			folders = append(folders, id)
		}
	}
	if len(folders) == 0 {
		folders = slices.Sorted(maps.Keys(n.folderKeys))
	}
	if len(devices)+len(folders) == 0 {
		return ""
	}
	return fmt.Sprintf("%s is missing or empty: nothing is synchronized any more. Put it back, from a backup for instance, and restart the daemon; failing that, add again what this device had (folders: %s; devices: %s)",
		n.paths.ConfigFile, cmp.Or(strings.Join(folders, ", "), "none"), cmp.Or(strings.Join(devices, ", "), "none"))
}

// configGone reports whether a configuration file is missing or empty. One
// that is written here never is, not even without any folder.
func configGone(path string) bool {
	b, err := os.ReadFile(path)
	return err != nil || len(bytes.TrimSpace(b)) == 0
}

// configProblems tells what sets config.toml and the configuration in use
// apart.
func (n *Node) configProblems(cfg *config.Config) []Problem {
	// While a change is being saved, the file is ahead of what is in use for
	// a moment: the last answer stands.
	if n.cfgMu.TryLock() {
		n.configEdited.Store(n.Config().Edited(n.paths.ConfigFile))
		n.cfgMu.Unlock()
	}
	var out []Problem
	if lost := n.withoutConfig(); lost != "" {
		out = append(out, Problem{Level: StateError, Kind: "config-missing", Message: lost})
	}
	if n.configEdited.Load() {
		out = append(out, Problem{Level: StateWarning, Kind: "config-changed",
			Message: n.paths.ConfigFile + " was edited while the daemon runs: restart the daemon to apply the edit; until then, every change of the configuration is refused"})
	}
	if len(cfg.Warnings) > 0 {
		out = append(out, Problem{Level: StateWarning, Kind: "config-invalid",
			Message: n.paths.ConfigFile + ": " + strings.Join(cfg.Warnings, "; ")})
	}
	return out
}

// AddPeer declares a device by hand. For one that is already known it changes
// the name and the addresses, each only when given (addresses: not nil).
//
// The trust level of a known device, like the return of a revoked one, is
// decided by a pairing, which signs it for the whole group. Neither is taken
// from here: it would hold on this device alone, and a level left out of a
// request would hand the folder keys to an untrusted node.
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
	if n.group.Revoked(id) {
		return fmt.Errorf("device %s was removed from the group: only a new pairing brings it back", id.Short())
	}
	p.ID = id.String()
	addrs := slices.Clone(p.Addresses)
	for i, a := range addrs {
		if addrs[i], err = config.Address(a); err != nil {
			return err
		}
	}
	p.Addresses = addrs
	c, err := n.updateConfig(func(c *config.Config) error {
		old, known := c.Peer(id)
		if !known {
			if st := n.group.Announcement(id); st != nil {
				// Missing from this configuration only, a lost one for instance.
				held := trustFromPB(st.Body.Trust).String()
				if p.Trust != "" && p.Trust != held {
					return missingTrust(id.Short(), held)
				}
				p.Trust = held
			}
			c.Peers = append(c.Peers, p)
			return nil
		}
		if p.Trust != "" && p.Trust != old.Trust {
			return fmt.Errorf("device %s is already known, as %s: to change its trust, remove it, then pair it again", id.Short(), old.Trust)
		}
		if p.Name != "" {
			old.Name = p.Name
		}
		if p.Addresses != nil {
			old.Addresses = p.Addresses
		}
		return nil
	})
	if err != nil {
		return err
	}
	added, _ := c.Peer(id)
	n.applyPeer(*added)
	n.decidedHere(id)
	n.startDialer(id)
	n.kickDialer(id)
	n.publish(model.Event{Type: "device-added", Device: id.String(), Message: added.Name})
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
	count := 0
	err := n.changeFolder(folder, func(f *config.Folder) error {
		devs, err := fn(slices.Clone(f.Devices))
		if err != nil {
			return err
		}
		if slices.Equal(devs, f.Devices) {
			return errNoChange
		}
		f.Devices, count = devs, len(devs)
		return nil
	})
	if errors.Is(err, errNoChange) {
		return nil
	}
	if err != nil {
		return err
	}
	n.publish(model.Event{Type: "folder-devices-changed", Folder: folder, Count: count})
	return nil
}

// changeFolder changes the settings of a folder, which starts again with them.
// It returns once it has, or later if its engine takes long to end: the change
// is saved then, and the state of the folder tells where it is.
func (n *Node) changeFolder(folder string, fn func(f *config.Folder) error) error {
	n.cfgMu.Lock()
	_, err := n.updateConfig(func(c *config.Config) error {
		f, ok := c.Folder(folder)
		if !ok {
			return fmt.Errorf("%w: folder %s", ErrNotFound, folder)
		}
		return fn(f)
	})
	var k *keeper
	if err == nil {
		k = n.restartFolder(folder)
	}
	n.cfgMu.Unlock()
	n.settle(n.opts.StorageWait, k)
	return err
}

// SetPaused pauses or resumes a folder.
func (n *Node) SetPaused(folder string, paused bool) error {
	err := n.changeFolder(folder, func(f *config.Folder) error {
		if f.Paused == paused {
			return errNoChange
		}
		f.Paused = paused
		return nil
	})
	if errors.Is(err, errNoChange) {
		return nil
	}
	if err != nil {
		return err
	}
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

// AddFolder adds a folder and starts it. One that is refused, or that cannot
// be opened, leaves nothing behind.
func (n *Node) AddFolder(f config.Folder) error {
	// The disk is asked first, and nothing else waits for its answer.
	var place config.Place
	var unusable error
	if f.Type != engine.Vault.String() {
		place, unusable = n.lookAt(f.Path)
	}
	n.cfgMu.Lock()
	k, undo, err := n.addFolder(f, place, unusable)
	n.cfgMu.Unlock()
	if err != nil {
		return err
	}
	return n.folderAdded(f, k, undo)
}

// folderAdded waits for a folder that was just added to be open, or takes it
// out again.
func (n *Node) folderAdded(f config.Folder, k *keeper, undo func() error) error {
	n.settle(n.opts.StorageWait, k)
	// A vault is accepted without anyone to read the answer: it stays, and
	// shows its error.
	isVault := f.Type == engine.Vault.String()
	if err := k.result(); err != nil && !isVault {
		return errors.Join(err, undo())
	}
	n.cfgMu.Lock()
	n.model.SetIgnoredOffers(n.Config().IgnoredIDs())
	n.cfgMu.Unlock()
	if isVault {
		n.keepOffer(f.ID)
	}
	n.publish(model.Event{Type: "folder-added", Folder: f.ID, Message: f.Path})
	return nil
}

// addFolder adds a folder to the configuration and starts it. unusable is why
// its directory cannot be used, if so. undo takes it out again. Called with
// cfgMu held; what it returns is for folderAdded, once it is released.
func (n *Node) addFolder(f config.Folder, place config.Place, unusable error) (k *keeper, undo func() error, err error) {
	// Accepting a folder a peer proposes, even one ignored: share it back
	// with the peer by default, and wait for its key instead of creating one.
	// An ignored folder is known from the configuration while its proposer
	// is not connected.
	before := n.Config()
	o, offered := n.model.Offer(f.ID)
	if !offered {
		for _, i := range before.IgnoredFolders {
			if i.ID == f.ID {
				o, offered = model.OfferedFolder{ID: i.ID, Label: i.Label, Device: i.Device}, true
			}
		}
	}
	if offered {
		// A vault that is taken back finds the devices that share it by
		// itself, if the one it was kept for is gone.
		if _, known := n.deviceByString(o.Device); len(f.Devices) == 0 && (known || f.Type != engine.Vault.String()) {
			f.Devices = []string{o.Device}
		}
		if f.Label == "" {
			f.Label = o.Label
		}
	}
	c, err := n.draftConfig(func(c *config.Config) error {
		if _, here := c.Folder(f.ID); here {
			return fmt.Errorf("folder %s already exists", f.ID)
		}
		c.Folders = append(c.Folders, f)
		c.IgnoredFolders = slices.DeleteFunc(c.IgnoredFolders, func(i config.IgnoredFolder) bool { return i.ID == f.ID })
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	if err := cmp.Or(n.removedErr(f.ID), n.ownIndex(f.ID)); err != nil {
		return nil, nil, err
	}
	isVault := f.Type == engine.Vault.String()
	switch {
	case isVault && !n.selfUntrusted():
		return nil, nil, errors.New("a vault is what an untrusted node keeps of a folder it cannot read: this device is trusted, add the folder with a path")
	case !isVault:
		if err := cmp.Or(checkPatterns(f), unusable); err != nil {
			return nil, nil, err
		}
		if err := n.overlap(place); err != nil {
			return nil, nil, err
		}
	}
	if err := n.prepareIndex(f.ID, isVault); err != nil {
		return nil, nil, fmt.Errorf("%w: the index of folder %s, removed earlier: %w", ErrInternal, f.ID, err)
	}
	forgetKey := func() {}
	if !isVault {
		if n.FolderKeyGeneration(f.ID) == 0 {
			forgetKey = func() { n.dropFolderKey(f.ID) }
		}
		if err := n.ensureFolderKey(f.ID, offered); err != nil {
			forgetKey()
			return nil, nil, fmt.Errorf("%w: %w", ErrInternal, err)
		}
	}
	if err := n.commitConfig(c); err != nil {
		forgetKey()
		return nil, nil, err
	}
	fc, _ := c.Folder(f.ID)
	k = n.keepFolder(*fc)
	return k, func() error { return n.undoAdd(k, before.IgnoredFolders, forgetKey) }, nil
}

// undoAdd takes a folder that could not be opened out of the configuration,
// where it may have been set aside before (ignored).
func (n *Node) undoAdd(k *keeper, ignored []config.IgnoredFolder, forgetKey func()) error {
	n.cfgMu.Lock()
	n.mu.Lock()
	current := n.keepers[k.id] == k
	n.mu.Unlock()
	if !current {
		n.cfgMu.Unlock()
		return nil // removed meanwhile
	}
	_, err := n.updateConfig(func(c *config.Config) error {
		c.Folders = slices.DeleteFunc(c.Folders, func(f config.Folder) bool { return f.ID == k.id })
		for _, i := range ignored {
			if i.ID == k.id {
				c.IgnoredFolders = append(c.IgnoredFolders, i)
			}
		}
		return nil
	})
	if err == nil {
		n.restartFolder(k.id)
		forgetKey()
	}
	n.cfgMu.Unlock()
	n.settle(n.opts.StorageWait, k)
	return err
}

// dropFolderKey forgets the key made for a folder that was not added in the
// end. The same folder accepted later from another device brings the key of
// the group: two keys for one generation would make every recovery sheet out
// of date.
func (n *Node) dropFolderKey(folder string) {
	n.keysMu.Lock()
	defer n.keysMu.Unlock()
	delete(n.folderKeys, folder)
	if err := n.saveFolderKeys(); err != nil {
		n.log.Warn("save folder keys", "err", err)
	}
}

// IgnoreOffer stops proposing a folder a peer offers: it is left out of
// the offers, here and after a restart, until it is added.
func (n *Node) IgnoreOffer(id string) error {
	n.cfgMu.Lock()
	defer n.cfgMu.Unlock()
	if slices.Contains(n.Config().IgnoredIDs(), id) {
		return nil // whether or not somebody offers it now
	}
	o, ok := n.model.Offer(id)
	if !ok {
		return fmt.Errorf("%w: offered folder %s", ErrNotFound, id)
	}
	c, err := n.updateConfig(func(c *config.Config) error {
		c.IgnoredFolders = append(c.IgnoredFolders, config.IgnoredFolder{ID: id, Label: o.Label, Device: o.Device})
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
// its index is deleted, once its engine has ended. An untrusted node does not
// take a vault back by itself.
func (n *Node) RemoveFolder(id string) error {
	n.cfgMu.Lock()
	var removed config.Folder
	c, err := n.updateConfig(func(c *config.Config) error {
		f, ok := c.Folder(id)
		if !ok {
			return fmt.Errorf("%w: folder %s", ErrNotFound, id)
		}
		removed = *f
		c.Folders = slices.DeleteFunc(c.Folders, func(f config.Folder) bool { return f.ID == id })
		if removed.Type == engine.Vault.String() && n.selfUntrusted() {
			refuseVault(c, removed)
		}
		return nil
	})
	if err != nil {
		n.cfgMu.Unlock()
		return err
	}
	n.model.SetIgnoredOffers(c.IgnoredIDs())
	isVault := removed.Type == engine.Vault.String()
	k := n.restartFolder(id)
	if k == nil && !isVault {
		err = n.dropIndex(id) // the node does not run
	}
	n.cfgMu.Unlock()
	if k != nil {
		n.settle(n.opts.StorageWait, k)
		select {
		case <-k.done:
			err = k.result()
		default: // later: the index is still in use
		}
	}
	if isVault {
		// The encrypted copies may be the only ones left: they stay, and
		// adding the vault again finds them.
		n.publish(model.Event{Type: "folder-removed", Folder: id, Message: "encrypted copies kept in " + n.vaultDir(id)})
		return nil
	}
	n.publish(model.Event{Type: "folder-removed", Folder: id})
	if err != nil {
		return fmt.Errorf("%w: folder %s is removed, but not its index: %w", ErrInternal, id, err)
	}
	return nil
}

// ---------------------------------------------------------------- state

type persisted struct {
	LastSeen   map[string]time.Time `json:"lastSeen"`
	FirstKnown map[string]time.Time `json:"firstKnown"`
	// Returning: devices that came back in the group, maybe with another trust
	// level than the one the configuration still has (settleReturned).
	Returning   []string                `json:"returning,omitempty"`
	Notices     []Problem               `json:"notices,omitempty"`
	KeyRotation map[string]rotationNeed `json:"keyRotation,omitempty"`
	// IgnoredStatements: hashes of untrusted statements already reported.
	IgnoredStatements []string `json:"ignoredStatements,omitempty"`
	// Restored: on an untrusted node, the devices known through a recovery
	// sheet alone, with the keys their sheet covers. Untold: those that were
	// removed and have not heard it yet.
	Restored map[string][]restoredKey `json:"restored,omitempty"`
	Untold   []string                 `json:"untold,omitempty"`
	// Advertised: public addresses peers gave for themselves.
	Advertised map[string][]string `json:"advertised,omitempty"`
	// Recovery: public keys of the recovery sheets (docs/CRYPTO.md §6.7).
	Recovery [][]byte `json:"recovery,omitempty"`
	// MobileData: bytes exchanged on metered networks this month.
	MobileData *monthlyUse `json:"mobileData,omitempty"`
	// Remote: the last list of problems of each other device;
	// ReportGenerated: the time of this device's last list (problems.go).
	Remote          map[string]*remoteReport `json:"remote,omitempty"`
	ReportGenerated int64                    `json:"reportGenerated,omitempty"`
}

func (n *Node) statePath() string { return filepath.Join(n.paths.StateDir, "state.json") }

// loadState reads the state back, before anything runs. A file that cannot be
// read is set aside and reported: the next save would replace it, with the
// folder keys to renew and the recovery sheets it names.
func (n *Node) loadState() error {
	path := n.statePath()
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		n.keepOut()
		return nil
	}
	var p persisted
	if err == nil {
		err = json.Unmarshal(b, &p)
	}
	if err != nil {
		n.keepOut()
		kept, aside := setAside(path)
		if aside != nil {
			return fmt.Errorf("%s cannot be read (%w) nor set aside: %w", path, err, aside)
		}
		n.log.Error("state file unreadable", "file", path, "err", err, "kept", kept)
		defer n.addNotice(Problem{Level: StateWarning, Kind: "state-unreadable", Name: filepath.Base(kept), Action: "dismiss", Since: n.now(),
			Message: fmt.Sprintf("%s could not be read (%v): what it held is forgotten, and the file is kept as %s", path, err, kept)})
	}
	// Of a file with a value of another type, p has the other values.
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
	returned := map[identity.DeviceID]*pairing.Statement{}
	for _, s := range p.Returning {
		if id, err := identity.ParseDeviceID(s); err == nil && n.group.Announcement(id) != nil {
			returned[id] = n.group.Announcement(id)
		}
	}
	n.heard.returned = returned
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
	for _, s := range p.Untold {
		if id, err := identity.ParseDeviceID(s); err == nil {
			n.untold[id] = true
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
	if p.MobileData != nil {
		n.mobile.use = *p.MobileData
	}
	if n.canKeepProblemReports() {
		now, keys := n.now(), n.currentKeys()
		for s, r := range p.Remote {
			if id, err := identity.ParseDeviceID(s); err == nil && r != nil {
				// As at reception. It may be the clock of this device that is
				// late, until the network gives it the time: the list stays.
				r.Generated = notAfter(r.Generated, now)
				r.noteKeys(r, keys) // a version up to 0.14.4 did not
				n.remote[id] = r
			}
		}
	}
	n.ownGenerated = p.ReportGenerated
	return nil
}

func (n *Node) saveState() {
	n.stateSaveMu.Lock()
	defer n.stateSaveMu.Unlock()
	n.writeState()
}

// writeState writes the state file, with recovery records that are not known
// here yet (addSheet). stateSaveMu is held.
func (n *Node) writeState(records ...*pb.RecoveryRecord) error {
	p := persisted{LastSeen: map[string]time.Time{}, FirstKnown: map[string]time.Time{}}
	for _, ps := range n.peerStatuses() {
		if !ps.LastSeen.IsZero() {
			p.LastSeen[ps.Device.ID.String()] = ps.LastSeen
		}
	}
	now := n.now()
	n.mu.Lock()
	for id, t := range n.firstKnown {
		p.FirstKnown[id.String()] = n.past(t, now)
	}
	for id := range n.heard.returned {
		p.Returning = append(p.Returning, id.String())
	}
	slices.Sort(p.Returning)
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
	for id := range n.untold {
		p.Untold = append(p.Untold, id.String())
	}
	slices.Sort(p.Untold)
	records, _ = vault.MergeRecords(n.records, records...)
	for _, r := range records {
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
	n.mobile.mu.Lock()
	if use := n.mobile.use; use.Used > 0 {
		p.MobileData = &use
	}
	n.mobile.mu.Unlock()
	b, err := json.MarshalIndent(p, "", "  ")
	if err == nil {
		err = writeAtomicFile(n.statePath(), b)
	}
	if err != nil {
		n.log.Error("save state", "err", err)
	}
	n.noteSave(n.statePath(), err)
	return err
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
			n.tidy()
		}
	}
}

// tidy is what is done every few minutes.
func (n *Node) tidy() {
	n.pruneConnectionMaps()
	n.saveState()
	n.retrySaves()
	n.hearAgain() // a clock set right is noticed sooner, but on a phone (networkLoop)
	n.announceKnown(false)
	n.presentSheets(presentEvery)
}

// ---------------------------------------------------------------- notices

// noticeKey tells one notice from another. The name counts for a file that is
// in no folder, one of this device; those of a folder would make too many.
func noticeKey(p Problem) string {
	key := p.Kind + "|" + p.Folder + "|" + p.Device
	if p.Folder == "" {
		key += "|" + p.Name
	}
	return key
}

// addNotice records a problem caused by an event; it stays until dismissed.
func (n *Node) addNotice(p Problem) {
	n.mu.Lock()
	_, known := n.notices[noticeKey(p)]
	n.notices[noticeKey(p)] = p
	n.mu.Unlock()
	if !known { // one that repeats is on the disk already
		n.saveState()
	}
	signal(n.reportKick)
}

// Dismiss removes the notices matching kind and, when not empty, folder and
// device. It returns how many were removed.
func (n *Node) Dismiss(kind, folder, device string) int {
	if kind == "restore-pending" && folder == "" {
		removed, _ := n.giveUpRestore(device)
		return removed
	}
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
	var kept string
	err := n.useFiles(folder, func(r *runner) (err error) {
		if r.eng == nil {
			return errVault
		}
		if kept, err = r.eng.ResolveConflict(name, keep); err == nil {
			r.requestScan()
		}
		return err
	})
	if err != nil {
		return "", err
	}
	return kept, nil
}

// Conflict is a conflict copy with the file it conflicts with and the names
// of the devices that wrote each.
type Conflict struct {
	engine.ConflictInfo
	// OriginalGone: the file does not exist any more. When it is not there
	// either (OriginalExists), it is still to come from another device.
	OriginalGone bool   `json:"originalGone,omitempty"`
	By           string `json:"by,omitempty"`
	OriginalBy   string `json:"originalBy,omitempty"`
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
		out = append(out, Conflict{ConflictInfo: ci, OriginalGone: r.gone(ci.Original), By: who(ci.Author), OriginalBy: who(ci.OriginalAuthor)})
	}
	return out, nil
}
