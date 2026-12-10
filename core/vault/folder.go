package vault

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"hlekkr/core/identity"
	"hlekkr/core/protocol/pb"
)

// Source fetches encrypted blocks from the trusted devices sharing a folder,
// the given ones first.
type Source interface {
	FetchSealed(devices []identity.DeviceID, folder string, id []byte, size uint32) ([]byte, error)
}

// ErrNoSource means no connected device can provide a block now.
var ErrNoSource = errors.New("no device available for this block")

// Event reports node-side activity.
type Event struct {
	Type    string
	Device  identity.DeviceID
	Message string
	Count   int
}

// Folder is a folder kept by an untrusted node: it stores what trusted
// devices announce and moves to newer entries once their blocks are here.
// It never scans and decides nothing beyond version dominance (SPEC.md §8).
type Folder struct {
	id    string
	store *Store
	now   func() time.Time
	emit  func(Event)

	pullMu   sync.Mutex
	mu       sync.Mutex
	last     PullStats
	lastAt   time.Time
	progress time.Time // see LastProgress

	sources atomic.Pointer[SourceFilter]
}

// PullStats summarizes a pull. Held: entries whose devices exchange nothing
// that large for now (a phone on mobile data).
type PullStats struct {
	Applied, Deferred, Failed, Held int
	LastError                       string
}

// SourceFilter tells whether a device may be asked now for the blocks of an
// entry of this encrypted size.
type SourceFilter func(d identity.DeviceID, size int64) bool

// SetSourceFilter limits the devices asked for blocks by entry size; nil
// lifts the limit.
func (f *Folder) SetSourceFilter(fn SourceFilter) {
	if fn == nil {
		f.sources.Store(nil)
		return
	}
	f.sources.Store(&fn)
}

// NewFolder wraps a store.
func NewFolder(st *Store, now func() time.Time, emit func(Event)) *Folder {
	if emit == nil {
		emit = func(Event) {}
	}
	return &Folder{id: st.Folder(), store: st, now: now, emit: emit}
}

// ID is the folder ID.
func (f *Folder) ID() string { return f.id }

// Store returns the folder's store.
func (f *Folder) Store() *Store { return f.store }

// ApplyRemote stores entries announced by a trusted device.
func (f *Folder) ApplyRemote(dev identity.DeviceID, indexID []byte, files []*pb.SealedFile) error {
	// Nothing was needed until now: what these entries bring has waited
	// since now, however long ago the last pull was (LastProgress). Noted
	// before they are stored, so that no reader sees them with the older
	// time.
	has, err := f.store.HasNeeds()
	if err != nil {
		return err
	}
	if !has {
		f.progressed()
	}
	rejected, err := f.store.PutRemote(dev, indexID, files)
	if err != nil {
		return err
	}
	if len(rejected) > 0 {
		f.emit(Event{Type: "vault-entry-refused", Device: dev, Count: len(rejected),
			Message: fmt.Sprintf("%d entries refused, first: %s", len(rejected), rejected[0].Reason)})
	}
	return nil
}

// Pull fetches the blocks of newer entries and adopts them.
func (f *Folder) Pull(ctx context.Context, src Source) (PullStats, error) {
	f.pullMu.Lock()
	defer f.pullMu.Unlock()
	var st PullStats
	var after []byte
	for ctx.Err() == nil {
		needs, err := f.store.Needs(after, 100)
		if err != nil {
			return st, err
		}
		if len(needs) == 0 {
			break
		}
		for _, n := range needs {
			after = n.FileID
			if ctx.Err() != nil {
				break
			}
			f.pullOne(n, src, &st)
		}
	}
	f.mu.Lock()
	f.last, f.lastAt = st, f.now()
	f.mu.Unlock()
	if st.Applied > 0 {
		f.emit(Event{Type: "vault-updated", Count: st.Applied})
	}
	return st, ctx.Err()
}

func (f *Folder) pullOne(n Need, src Source, st *PullStats) {
	filter := f.sources.Load()
	allowed := func(d identity.DeviceID, env *pb.Envelope) bool {
		if filter == nil {
			return true
		}
		var size int64
		for _, b := range env.Blocks {
			size += int64(b.Size)
		}
		return (*filter)(d, size)
	}
	var devices []identity.DeviceID
	limited := false
	for _, c := range n.Candidates {
		if !allowed(c.Device, c.Envelope) {
			limited = true
			continue
		}
		if !slices.Contains(devices, c.Device) {
			devices = append(devices, c.Device)
		}
	}
	if len(devices) == 0 && limited {
		st.Held++
		return
	}
	var lastErr error
	for _, c := range n.Candidates {
		if !slices.Contains(devices, c.Device) {
			continue
		}
		// Devices announcing this very entry first, then the others.
		order := []identity.DeviceID{c.Device}
		for _, o := range n.Candidates {
			if o.Device != c.Device && slices.Contains(devices, o.Device) && bytes.Equal(o.File.Envelope, c.File.Envelope) {
				order = append(order, o.Device)
			}
		}
		for _, d := range devices {
			if !slices.Contains(order, d) {
				order = append(order, d)
			}
		}
		err := f.fetchBlocks(c.Envelope, order, src)
		if err == nil {
			if _, err = f.store.Commit(c.File, c.Envelope, f.now()); err == nil {
				st.Applied++
				f.progressed()
				return
			}
		}
		lastErr = err
	}
	if errors.Is(lastErr, ErrNoSource) {
		st.Deferred++
	} else {
		st.Failed++
	}
	if lastErr != nil {
		st.LastError = lastErr.Error()
	}
}

func (f *Folder) fetchBlocks(env *pb.Envelope, devices []identity.DeviceID, src Source) error {
	for _, b := range env.Blocks {
		ok, err := f.store.HasBlock(b.Id)
		if err != nil {
			return err
		}
		if ok {
			continue
		}
		if src == nil {
			return ErrNoSource
		}
		data, err := src.FetchSealed(devices, f.id, b.Id, b.Size)
		if err != nil {
			return err
		}
		if len(data) != int(b.Size) {
			return errors.New("encrypted block has the wrong size")
		}
		if err := f.store.PutBlock(b.Id, data, f.now()); err != nil {
			return err
		}
		// An entry of many gigabytes takes longer than any stall delay:
		// each block it gains counts, not only the entry once adopted.
		f.progressed()
	}
	return nil
}

// LastProgress is when the vault last moved towards having everything: an
// entry adopted or a block of one received, during a pull too (a long pull
// reports its statistics at its end, a large entry is adopted at its end,
// and both progress before), or nothing left to receive when entries came
// (what they bring has waited since then, not since the last pull).
func (f *Folder) LastProgress() time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.progress
}

func (f *Folder) progressed() {
	f.mu.Lock()
	f.progress = f.now()
	f.mu.Unlock()
}

// Status describes a vault folder.
type Status struct {
	Counts
	LastPull  time.Time
	LastStats PullStats
}

// Status returns the folder's state.
func (f *Folder) Status() (Status, error) {
	c, err := f.store.Counts()
	f.mu.Lock()
	defer f.mu.Unlock()
	return Status{Counts: c, LastPull: f.lastAt, LastStats: f.last}, err
}
