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
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"hlekkr/core/brand"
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
	// Ignores are simple globs (path.Match) tested against the relative path
	// and against the base name.
	Ignores []string
	// SyncPermissions applies and detects permission bits. Off on Android,
	// whose shared storage does not keep them.
	SyncPermissions bool
	// ModTimeWindow tolerates filesystems that round modification times.
	ModTimeWindow time.Duration
	// Mass deletion guard (SPEC.md §8): more than MassDeleteMax files, or
	// more than MassDeleteRatio of the folder's files when at least
	// MassDeleteRatioMin files would be deleted, need a confirmation.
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
		c.MassDeleteRatioMin = 10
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
	Time    time.Time `json:"time"`

	scan uint64 // the scan that found it, 0 if the pull did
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
// that announced it.
type BlockSource interface {
	Fetch(devices []identity.DeviceID, folder, name string, offset int64, size uint32, hash []byte) ([]byte, error)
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

	mu      sync.Mutex // serializes Scan and Pull
	scanGen uint64     // scans so far, under mu

	stMu             sync.Mutex
	state            State
	folderErr        string
	fileErrors       map[string]FileError
	pendingDeletions int
	confirmDeletions bool
	lastScan         time.Time
	lastSync         time.Time
	lastProgress     time.Time // see LastProgress
	rescanNeeded     bool

	sumMu sync.Mutex
	sum   *summary

	sources atomic.Pointer[SourceFilter]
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
		if fi.Invalid {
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
	return &Folder{
		cfg:        cfg.WithDefaults(),
		fs:         filesystem,
		db:         db,
		me:         me,
		short:      me.ShortID(),
		now:        now,
		emit:       emit,
		state:      StateIdle,
		fileErrors: map[string]FileError{},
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

func (f *Folder) progressed() {
	f.stMu.Lock()
	f.lastProgress = f.now()
	f.stMu.Unlock()
}

func (f *Folder) setState(s State) {
	f.stMu.Lock()
	changed := f.state != s
	f.state = s
	f.stMu.Unlock()
	if changed {
		f.event(EventFolderState, "", string(s), 0)
	}
}

func (f *Folder) setFolderError(msg string) {
	f.stMu.Lock()
	changed := f.folderErr != msg
	f.folderErr = msg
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

func (f *Folder) fileError(name string, err error) {
	// Paths inside the folder are shown relative to it: the folder is
	// already named next to the message.
	msg := strings.ReplaceAll(err.Error(), strings.TrimSuffix(f.fs.Root(), "/")+"/", "")
	f.stMu.Lock()
	prev, had := f.fileErrors[name]
	f.fileErrors[name] = FileError{Name: name, Message: msg, Time: f.now()}
	f.stMu.Unlock()
	if !had || prev.Message != msg {
		f.event(EventFileError, name, msg, 0)
	}
}

// scanFileError records a problem the current scan found: the next complete
// scan forgets it unless it finds it again, so that the error of a file that
// is gone does not stay.
func (f *Folder) scanFileError(name string, err error) {
	f.fileError(name, err)
	f.stMu.Lock()
	e := f.fileErrors[name]
	e.scan = f.scanGen
	f.fileErrors[name] = e
	f.stMu.Unlock()
}

// forgetOldScanErrors drops the errors earlier scans found and this one did not.
func (f *Folder) forgetOldScanErrors() {
	f.stMu.Lock()
	for name, e := range f.fileErrors {
		if e.scan != 0 && e.scan != f.scanGen {
			delete(f.fileErrors, name)
		}
	}
	f.stMu.Unlock()
}

func (f *Folder) clearFileError(name string) {
	f.stMu.Lock()
	delete(f.fileErrors, name)
	f.stMu.Unlock()
}

func (f *Folder) requestRescan() {
	f.stMu.Lock()
	f.rescanNeeded = true
	f.stMu.Unlock()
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

// ConfirmDeletions allows the next pull to apply a mass deletion that was
// held back.
func (f *Folder) ConfirmDeletions() {
	f.stMu.Lock()
	f.confirmDeletions = true
	f.stMu.Unlock()
}

// Status is a snapshot of the folder for the API.
type Status struct {
	ID                 string      `json:"id"`
	Label              string      `json:"label"`
	Type               string      `json:"type"`
	Path               string      `json:"path"`
	State              State       `json:"state"`
	Error              string      `json:"error,omitempty"`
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
	f.stMu.Lock()
	defer f.stMu.Unlock()
	st.State, st.Error = f.state, f.folderErr
	st.PendingDeletions = f.pendingDeletions
	st.LastScan, st.LastSync = f.lastScan, f.lastSync
	for _, e := range f.fileErrors {
		st.Errors = append(st.Errors, e)
	}
	slices.SortFunc(st.Errors, func(a, b FileError) int { return strings.Compare(a.Name, b.Name) })
	if st.State == StateIdle && (st.NeedFiles > 0 || st.NeedDeletions > 0) {
		st.State = StateSyncing
	}
	return st, nil
}

// IsConflictName reports whether name is a conflict copy.
func IsConflictName(name string) bool {
	return strings.Contains(path.Base(name), brand.ConflictMarker)
}

// ConflictName returns the deterministic name of the conflict copy of a
// losing version: name.conflict-<author>-<YYYYMMDD-HHMMSS>.ext, using the
// losing version's author and modification time, so that every device that
// resolves the same conflict produces the same file.
func ConflictName(name string, loser *pb.FileInfo) string {
	dir, base := path.Split(name)
	ext := path.Ext(base)
	stem := strings.TrimSuffix(base, ext)
	if stem == "" { // ".bashrc": no extension
		stem, ext = base, ""
	}
	ts := time.Unix(0, loser.ModifiedNs).UTC().Format("20060102-150405")
	return dir + stem + brand.ConflictMarker + identity.ShortString(loser.ModifiedBy) + "-" + ts + ext
}

// ---------------------------------------------------------------- root

// ErrRootMissing means the folder root or its marker is missing: the disk is
// probably not mounted, and nothing must be scanned or deleted.
var ErrRootMissing = errors.New("folder root or marker missing (storage not mounted?)")

// Init prepares a new folder: creates the reserved directory and the mount
// marker if the index is empty. On an existing folder it only checks them.
func (f *Folder) Init() error {
	st, err := f.fs.Lstat(".")
	if err != nil || !st.IsDir() {
		f.setFolderError(ErrRootMissing.Error())
		return ErrRootMissing
	}
	if _, err := f.fs.Lstat(brand.MountMarker); err == nil {
		f.setFolderError("")
		return nil
	}
	if f.db.Sequence() != 0 {
		f.setFolderError(ErrRootMissing.Error())
		return ErrRootMissing
	}
	if err := f.fs.MkdirAll(brand.ReservedDir, 0o755); err != nil {
		return err
	}
	if err := f.writeMarker(); err != nil {
		return err
	}
	f.setFolderError("")
	return nil
}

func (f *Folder) writeMarker() error {
	w, err := f.fs.OpenFile(brand.MountMarker, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	if _, err := w.Write([]byte("folder " + f.cfg.ID + "\n")); err != nil {
		w.Close()
		return err
	}
	if err := w.Sync(); err != nil {
		w.Close()
		return err
	}
	if err := w.Close(); err != nil {
		return err
	}
	return f.fs.SyncDir(brand.ReservedDir)
}

func (f *Folder) checkRoot() error {
	st, err := f.fs.Lstat(".")
	if err != nil || !st.IsDir() {
		f.setFolderError(ErrRootMissing.Error())
		return ErrRootMissing
	}
	if _, err := f.fs.Lstat(brand.MountMarker); err != nil {
		f.setFolderError(ErrRootMissing.Error())
		return ErrRootMissing
	}
	f.setFolderError("")
	return nil
}

// ---------------------------------------------------------------- names

func isReserved(name string) bool {
	return name == brand.ReservedDir || strings.HasPrefix(name, brand.ReservedDir+"/")
}

// isMediaStoreTemp reports whether base is a file Android's media store keeps
// out of sight: a photo still being written (".pending-<expiry>-<name>"),
// renamed once complete, or one in the trash (".trashed-<expiry>-<name>").
func isMediaStoreTemp(base string) bool {
	rest, ok := strings.CutPrefix(base, ".pending-")
	if !ok {
		rest, ok = strings.CutPrefix(base, ".trashed-")
	}
	if !ok {
		return false
	}
	digits, _, ok := strings.Cut(rest, "-")
	return ok && digits != "" && strings.Trim(digits, "0123456789") == ""
}

// macNames are the files and directories macOS leaves in the folders it shows
// and at the root of the disks it mounts: the view of a folder in the Finder,
// its translated name and its icon, the search index, the trash, the journal
// of changes, the versions of documents.
var macNames = map[string]bool{
	".DS_Store": true, ".localized": true, "Icon\r": true,
	".Spotlight-V100": true, ".Trashes": true, ".fseventsd": true,
	".TemporaryItems": true, ".DocumentRevisions-V100": true,
}

// isMacMetadata reports whether base is one of them, or the companion file
// ("._<name>") where macOS keeps a file's attributes on a disk that has no
// place for them.
func isMacMetadata(base string) bool {
	return macNames[base] || strings.HasPrefix(base, "._") && len(base) > 2
}

func (f *Folder) ignored(name string) bool {
	if isReserved(name) {
		return true
	}
	// Whole subtrees: what is in the trash of a disk is ignored with it.
	for part := range strings.SplitSeq(name, "/") {
		if isMacMetadata(part) {
			return true
		}
	}
	base := path.Base(name)
	if isMediaStoreTemp(base) {
		return true
	}
	for _, pat := range f.cfg.Ignores {
		if ok, _ := path.Match(pat, name); ok {
			return true
		}
		if ok, _ := path.Match(pat, base); ok {
			return true
		}
	}
	return false
}

func permOf(mode fs.FileMode) uint32 { return uint32(mode.Perm()) }

func sameMtime(a, b int64, window time.Duration) bool {
	d := a - b
	if d < 0 {
		d = -d
	}
	return d <= int64(window)
}
