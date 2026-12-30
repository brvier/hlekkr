// Package engine implements the synchronization of one folder: scanning the
// local tree into the index, deciding per file what to do by comparing
// version vectors, downloading blocks, resolving conflicts, and keeping every
// overwritten or deleted file in the trash (SPEC.md §8).
//
// The engine performs no network I/O itself: blocks come through a
// BlockSource, and remote index entries are handed in with ApplyRemote. The
// same code runs in the daemon, on Android and in the simulator.
package engine

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"hlekkr/core/fsys"
	"hlekkr/core/identity"
	"hlekkr/core/index"
	"hlekkr/core/protocol/pb"
)

// FolderType is the synchronization direction of a folder.
type FolderType int

const (
	SendReceive FolderType = iota
	SendOnly
	ReceiveOnly
	// Vault is a folder kept by an untrusted node (SPEC.md §14): never run
	// by the engine, it is handled by core/vault.
	Vault
)

func (t FolderType) String() string {
	switch t {
	case SendOnly:
		return "sendonly"
	case ReceiveOnly:
		return "receiveonly"
	case Vault:
		return "vault"
	default:
		return "sendreceive"
	}
}

// ParseFolderType parses the configuration spelling.
func ParseFolderType(s string) (FolderType, error) {
	switch s {
	case "", "sendreceive":
		return SendReceive, nil
	case "sendonly":
		return SendOnly, nil
	case "receiveonly":
		return ReceiveOnly, nil
	case "vault":
		return Vault, nil
	}
	return 0, fmt.Errorf("unknown folder type %q", s)
}

// Config is the engine's view of a folder's configuration.
type Config struct {
	ID    string
	Label string
	Type  FolderType
	// Ignores are the patterns of what is not synchronized (CheckPattern).
	Ignores []string
	// SyncPermissions applies and detects permission bits, on a disk that
	// keeps them (storage).
	SyncPermissions bool
	// Mass deletion guard (SPEC.md §8): more than MassDeleteMax files
	// deleted within an hour, or more than MassDeleteRatio of the folder's
	// files when they are at least MassDeleteRatioMin, or all of them,
	// need a confirmation. A ratio of 1 or more only leaves the first limit.
	MassDeleteMax      int
	MassDeleteRatio    float64
	MassDeleteRatioMin int
	// TrashRetention is how long trashed files are kept.
	TrashRetention time.Duration
	// MaxBlockParallelism bounds concurrent block downloads per file.
	MaxBlockParallelism int
}

// WithDefaults fills unset fields.
func (c Config) WithDefaults() Config {
	if c.MassDeleteMax == 0 {
		c.MassDeleteMax = 500
	}
	if c.MassDeleteRatio == 0 {
		c.MassDeleteRatio = 0.5
	}
	if c.MassDeleteRatioMin == 0 {
		c.MassDeleteRatioMin = 3
	}
	if c.TrashRetention == 0 {
		c.TrashRetention = 365 * 24 * time.Hour
	}
	if c.MaxBlockParallelism == 0 {
		c.MaxBlockParallelism = 8
	}
	return c
}

// EventType names what happened.
type EventType string

const (
	EventFileError        EventType = "file-error"
	EventConflict         EventType = "conflict"
	EventConflictResolved EventType = "conflict-resolved"
	EventMassDeletion     EventType = "mass-deletion-pending"
	EventFolderError      EventType = "folder-error"
	EventFolderState      EventType = "folder-state"
	EventLocalIndexChange EventType = "local-index-changed"
	EventRemoteRejected   EventType = "remote-entry-rejected"
	EventItemSynced       EventType = "item-synced"
)

// Event is emitted by the engine. Sinks must not block.
type Event struct {
	Type    EventType
	Folder  string
	Name    string
	Message string
	Count   int
	Time    time.Time
}

// FileError is a per-file problem shown to the user.
type FileError struct {
	Name    string    `json:"name"`
	Message string    `json:"message"`
	Time    time.Time `json:"time"` // when it began

	scan uint64 // the last scan when it was last met
}

// State is the folder's coarse state.
type State string

const (
	StateIdle     State = "idle"
	StateScanning State = "scanning"
	StateSyncing  State = "syncing"
	StateError    State = "error"
)

// BlockSource fetches a block of a file version from one of the devices
// that announced it. It gives up when ctx ends.
type BlockSource interface {
	Fetch(ctx context.Context, devices []identity.DeviceID, folder, name string, offset int64, size uint32, hash []byte) ([]byte, error)
	// SharingPeers lists the devices that can be asked now.
	SharingPeers(folder string) []identity.DeviceID
}

// ErrNoSource means no connected device can provide the block now.
var ErrNoSource = errors.New("no device available for this block")

// ErrHeld means the devices that have a file exchange nothing that large
// for now, or this device does not (a phone on mobile data, SPEC.md §10):
// the file waits for another network.
var ErrHeld = errors.New("file too large for the current network")

// SourceFilter tells whether a device may be asked now for blocks of a
// file of this size.
type SourceFilter func(d identity.DeviceID, size int64) bool

// Folder synchronizes one folder.
type Folder struct {
	cfg   Config
	fs    fsys.FS
	db    *index.DB
	me    identity.DeviceID
	short uint64
	now   func() time.Time
	emit  func(Event)
	// access tells whether the system shows all the folder holds (nil: it
	// always does), see SetAccess.
	access func() bool

	excludes   patterns // of cfg.Ignores
	badExclude error    // why one of them cannot be used

	mu           sync.Mutex          // serializes Scan and Pull
	scanGen      uint64              // scans so far, written under mu and stMu
	writing      map[string]*writing // files being written, by name, under mu
	settingsRead bool                // followSettings is done, under mu
	token        string              // of the marker, empty until Init has it, under mu
	noToken      bool                // the marker could not be given one (adoptRoot), under mu
	judged       map[string]bool     // see deletionGuard, under mu
	moved        map[string]string   // the new name of files to delete, see findMoves, under mu
	notMoved     map[string]bool     // those that were not here under it in time, under mu

	stMu             sync.Mutex
	state            State
	folderErr        string
	rootMissing      bool                 // folderErr is ErrRootMissing
	scanErrors       map[string]FileError // by file name, see scanError
	pullErrors       map[string]FileError // by file name, see pullError
	lost             map[string]lostBlock // by file name, see unreadable
	pendingDeletions int                  // files whose deletion waits for a confirmation
	confirmed        int                  // files that may be deleted since it was given
	lastScan         time.Time
	lastSync         time.Time
	lastProgress     time.Time // see LastProgress
	rescanNeeded     bool

	sumMu sync.Mutex
	sum   *summary

	storage      atomic.Pointer[storage] // nil while it is not known
	sources      atomic.Pointer[SourceFilter]
	indexPending atomic.Pointer[func() bool]
	interrupted  atomic.Bool
	urgent       atomic.Int32  // actions of the user waiting for mu (lockNow)
	activity     atomic.Uint64 // see Activity
	stopPull     atomic.Pointer[context.CancelFunc]
	partials     map[string]partial // by temporary name, under mu
	refused      map[string]refusal // by file name, under mu
	tried        tried              // under mu
}

// Interrupt asks the pull in progress, if any, to stop at the next safe
// point, so that a scan or an action of the user does not wait for its end:
// what is left stays needed, and what was downloaded of a file is kept. A
// pull that has just started goes on for a while, so that changes made here
// without a pause cannot keep the folder from receiving anything.
func (f *Folder) Interrupt() { f.interrupted.Store(true) }

// lockNow takes mu for an action of the user: a pull in progress stops
// first, without waiting for the blocks it is receiving.
func (f *Folder) lockNow() {
	f.urgent.Add(1)
	defer f.urgent.Add(-1)
	if stop := f.stopPull.Load(); stop != nil {
		(*stop)()
	}
	f.mu.Lock()
}

// SetSourceFilter limits the devices asked for blocks by file size; nil
// lifts the limit.
func (f *Folder) SetSourceFilter(fn SourceFilter) {
	if fn == nil {
		f.sources.Store(nil)
		return
	}
	f.sources.Store(&fn)
}

// allowedSources filters the devices that may be asked for a file of this
// size now.
func (f *Folder) allowedSources(devices []identity.DeviceID, size int64) []identity.DeviceID {
	fn := f.sources.Load()
	if fn == nil {
		return devices
	}
	var out []identity.DeviceID
	for _, d := range devices {
		if (*fn)(d, size) {
			out = append(out, d)
		}
	}
	return out
}

// summary is what Status reads from the whole local index. Reading it
// decodes every entry: it is reused while the local index is unchanged, and
// while it changes (a sync in progress) for at most ten times what the last
// computation took, so that frequent status reads cost at most a tenth of
// the time (SPEC.md §11 asks for a responsive panel, not an exact count).
type summary struct {
	seq       uint64
	at        time.Time
	cost      time.Duration
	counts    index.Counts
	conflicts []string
	invalid   int
}

func (f *Folder) localSummary() (summary, error) {
	seq := f.db.Sequence()
	f.sumMu.Lock()
	defer f.sumMu.Unlock()
	now := time.Now() // real time: the cost is real, whatever the folder's clock
	if s := f.sum; s != nil && (s.seq == seq || now.Sub(s.at) < 10*s.cost) {
		return *s, nil
	}
	s := summary{seq: seq, at: now}
	err := f.db.LocalAll(func(fi *pb.FileInfo) error {
		if isNotHere(fi) || fi.Invalid && f.ignored(fi.Name) {
			return nil // excluded, or it was
		}
		switch {
		case fi.Deleted:
			s.counts.Deleted++
		case fi.Type == pb.FileType_DIRECTORY:
			s.counts.Directories++
		case fi.Type == pb.FileType_SYMLINK:
			s.counts.Symlinks++
		default:
			s.counts.Files++
			s.counts.Bytes += fi.Size
		}
		if !fi.Deleted && IsConflictName(fi.Name) {
			s.conflicts = append(s.conflicts, fi.Name)
		}
		if fi.Invalid && f.cfg.Type == ReceiveOnly {
			s.invalid++
		}
		return nil
	})
	if err != nil {
		return s, err
	}
	s.cost = time.Since(now)
	f.sum = &s
	return s, nil
}

// New creates a folder engine. emit may be nil.
func New(cfg Config, filesystem fsys.FS, db *index.DB, me identity.DeviceID, now func() time.Time, emit func(Event)) *Folder {
	if emit == nil {
		emit = func(Event) {}
	}
	if now == nil {
		now = time.Now
	}
	excludes, badExclude := parsePatterns(cfg.Ignores)
	return &Folder{
		cfg:        cfg.WithDefaults(),
		excludes:   excludes,
		badExclude: badExclude,
		fs:         filesystem,
		db:         db,
		me:         me,
		short:      me.ShortID(),
		now:        now,
		emit:       emit,
		state:      StateIdle,
		scanErrors: map[string]FileError{},
		pullErrors: map[string]FileError{},
		notMoved:   map[string]bool{},
		lost:       lostBefore(db),
		partials:   map[string]partial{},
		refused:    map[string]refusal{},
		writing:    map[string]*writing{},
	}
}

// Config returns the folder configuration.
func (f *Folder) Config() Config { return f.cfg }

// DB returns the folder index.
func (f *Folder) DB() *index.DB { return f.db }

// FS returns the folder filesystem.
func (f *Folder) FS() fsys.FS { return f.fs }

func (f *Folder) event(t EventType, name, msg string, count int) {
	f.emit(Event{Type: t, Folder: f.cfg.ID, Name: name, Message: msg, Count: count, Time: f.now()})
}

// LastProgress is when the folder last moved towards having everything: an
// item applied or a block of one received, during a pull too (a long pull
// reports its statistics at its end, a large file is applied at its end,
// and both progress before), or nothing left to receive when a change came
// (what it brings has waited since then, not since the last pull).
func (f *Folder) LastProgress() time.Time {
	f.stMu.Lock()
	defer f.stMu.Unlock()
	return f.lastProgress
}

// Activity counts the work done to receive files: what makes progress, and
// the reading of what an unfinished download has left, which brings nothing
// new. As long as it moves, a pull is not stuck.
func (f *Folder) Activity() uint64 { return f.activity.Load() }

func (f *Folder) progressed() {
	f.activity.Add(1)
	f.stMu.Lock()
	f.lastProgress = f.now()
	f.stMu.Unlock()
}

func (f *Folder) setState(s State) {
	f.stMu.Lock()
	if s == StateIdle && f.folderErr != "" {
		s = StateError // found by the scan or the pull that ends
	}
	changed := f.state != s
	f.state = s
	f.stMu.Unlock()
	if changed {
		f.event(EventFolderState, "", string(s), 0)
	}
}

// setFolderError records why the folder cannot be synchronized, nil if it can.
func (f *Folder) setFolderError(err error) {
	msg := ""
	if err != nil {
		msg = err.Error()
	}
	f.stMu.Lock()
	changed := f.folderErr != msg
	f.folderErr = msg
	f.rootMissing = errors.Is(err, ErrRootMissing)
	if msg != "" {
		f.state = StateError
	} else if f.state == StateError {
		f.state = StateIdle
	}
	f.stMu.Unlock()
	if changed && msg != "" {
		f.event(EventFolderError, "", msg, 0)
	}
}

// scanError records a problem the current scan has met with a file. It stays
// until a complete scan does not meet it any more, because it is settled or
// because the file is gone.
func (f *Folder) scanError(name string, err error) { f.fileError(f.scanErrors, name, err) }

// pullError records why a file could not be brought in sync. It stays until
// the file is, or is not wanted any more.
func (f *Folder) pullError(name string, err error) { f.fileError(f.pullErrors, name, err) }

// fileError records a problem in errs, which stMu guards. One that is met
// again and again keeps the date it began and is told once.
func (f *Folder) fileError(errs map[string]FileError, name string, err error) {
	// Paths inside the folder are shown relative to it: the folder is
	// already named next to the message.
	msg := strings.ReplaceAll(errorText(err), strings.TrimSuffix(f.fs.Root(), "/")+"/", "")
	f.stMu.Lock()
	e, known := errs[name]
	known = known && e.Message == msg
	if !known {
		e = FileError{Name: name, Message: msg, Time: f.now()}
	}
	e.scan = f.scanGen
	errs[name] = e
	f.stMu.Unlock()
	if !known {
		f.event(EventFileError, name, msg, 0)
	}
}

// trashedAt is where the trash keeps what one pull has moved there.
var trashedAt = regexp.MustCompile(regexp.QuoteMeta(trashDir) + `/[0-9]{8}-[0-9]{6}(~[0-9]+)?/`)

// errorText returns the message of err. In the text of a system error, a path
// of the trash loses the date of the pull: the same problem always reads the
// same. The date stays where the message says where to find a file.
func errorText(err error) string {
	msg, inner := err.Error(), ""
	var link *os.LinkError
	var entry *fs.PathError
	switch {
	case errors.As(err, &link):
		inner = link.Error()
	case errors.As(err, &entry):
		inner = entry.Error()
	default:
		return msg
	}
	return strings.Replace(msg, inner, trashedAt.ReplaceAllString(inner, trashDir+"/"), 1)
}

// Refused lists the items that could not be brought in sync since the last
// scan began.
func (f *Folder) Refused() map[string]bool {
	f.stMu.Lock()
	defer f.stMu.Unlock()
	out := map[string]bool{}
	for _, errs := range []map[string]FileError{f.scanErrors, f.pullErrors} {
		for name, e := range errs {
			if e.scan == f.scanGen {
				out[name] = true
			}
		}
	}
	return out
}

// forgetOldScanErrors drops the errors earlier scans found and this one,
// complete, did not.
func (f *Folder) forgetOldScanErrors() {
	f.stMu.Lock()
	defer f.stMu.Unlock()
	maps.DeleteFunc(f.scanErrors, func(_ string, e FileError) bool { return e.scan != f.scanGen })
}

// forgetUnwanted drops the errors of the files that are not wanted any more.
func (f *Folder) forgetUnwanted(needs []index.Need) {
	f.stMu.Lock()
	defer f.stMu.Unlock()
	if len(f.pullErrors) == 0 {
		return
	}
	wanted := map[string]bool{}
	for _, n := range needs {
		if _, ok := f.pullErrors[n.Name]; ok {
			wanted[n.Name] = true
		}
	}
	maps.DeleteFunc(f.pullErrors, func(name string, _ FileError) bool { return !wanted[name] })
}

// clearErrors drops the errors of a file that now is as the others have it.
func (f *Folder) clearErrors(name string) {
	f.stMu.Lock()
	defer f.stMu.Unlock()
	delete(f.scanErrors, name)
	delete(f.pullErrors, name)
}

func (f *Folder) requestRescan() {
	f.stMu.Lock()
	f.rescanNeeded = true
	f.stMu.Unlock()
}

func (f *Folder) rescanRequested() bool {
	f.stMu.Lock()
	defer f.stMu.Unlock()
	return f.rescanNeeded
}

// RescanNeeded reports (and clears) whether the last pull found local
// changes that must be scanned before it can continue.
func (f *Folder) RescanNeeded() bool {
	f.stMu.Lock()
	defer f.stMu.Unlock()
	r := f.rescanNeeded
	f.rescanNeeded = false
	return r
}

// Status is a snapshot of the folder for the API.
type Status struct {
	ID    string `json:"id"`
	Label string `json:"label"`
	Type  string `json:"type"`
	Path  string `json:"path"`
	State State  `json:"state"`
	Error string `json:"error,omitempty"`
	// RootMissing: the error is that the folder's root, or the marker that
	// proves its storage is mounted, is not there.
	RootMissing        bool        `json:"rootMissing,omitempty"`
	LocalFiles         int         `json:"localFiles"`
	LocalDirectories   int         `json:"localDirectories"`
	LocalBytes         int64       `json:"localBytes"`
	NeedFiles          int         `json:"needFiles"`
	NeedDeletions      int         `json:"needDeletions"`
	NeedBytes          int64       `json:"needBytes"`
	PendingDeletions   int         `json:"pendingDeletions"`
	Errors             []FileError `json:"errors"`
	Conflicts          []string    `json:"conflicts"`
	ReceiveOnlyChanges int         `json:"receiveOnlyChanges"`
	LastScan           time.Time   `json:"lastScan,omitzero"`
	LastSync           time.Time   `json:"lastSync,omitzero"`
	Sequence           uint64      `json:"sequence"`
}

// Status returns the folder status.
func (f *Folder) Status() (Status, error) {
	st := Status{ID: f.cfg.ID, Label: f.cfg.Label, Type: f.cfg.Type.String(), Path: f.fs.Root()}
	sum, err := f.localSummary()
	if err != nil {
		return st, err
	}
	st.LocalFiles, st.LocalDirectories, st.LocalBytes = sum.counts.Files, sum.counts.Directories, sum.counts.Bytes
	st.Conflicts = slices.Clone(sum.conflicts)
	st.ReceiveOnlyChanges = sum.invalid
	if st.NeedFiles, st.NeedDeletions, st.NeedBytes, err = f.db.NeedTotals(); err != nil {
		return st, err
	}
	st.Sequence = f.db.Sequence()
	lost, err := f.lostFiles()
	if err != nil {
		return st, err
	}
	f.stMu.Lock()
	defer f.stMu.Unlock()
	st.State, st.Error = f.state, f.folderErr
	st.RootMissing = f.rootMissing
	st.PendingDeletions = f.pendingDeletions
	st.LastScan, st.LastSync = f.lastScan, f.lastSync
	for _, e := range f.scanErrors {
		st.Errors = append(st.Errors, e)
	}
	// One for each file: nothing can be received either in the place of a
	// file that cannot be read.
	for name, e := range f.pullErrors {
		if _, ok := f.scanErrors[name]; !ok {
			st.Errors = append(st.Errors, e)
		}
	}
	for _, e := range lost {
		if f.scanErrors[e.Name].Message == "" && f.pullErrors[e.Name].Message == "" {
			st.Errors = append(st.Errors, e)
		}
	}
	slices.SortFunc(st.Errors, func(a, b FileError) int { return strings.Compare(a.Name, b.Name) })
	if st.State == StateIdle && (st.NeedFiles > 0 || st.NeedDeletions > 0) {
		st.State = StateSyncing
	}
	return st, nil
}

func permOf(mode fs.FileMode) uint32 { return uint32(mode.Perm()) }
