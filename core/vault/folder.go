package vault

import (
	"bytes"
	"cmp"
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
	FetchSealed(ctx context.Context, devices []identity.DeviceID, folder string, id []byte, size uint32) ([]byte, error)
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

	tallyMu sync.Mutex
	tally   *tally

	sources atomic.Pointer[SourceFilter]
}

// PullStats summarizes a pull. Held: entries whose devices exchange nothing
// that large for now (a phone on mobile data). Refused: why the disk took
// nothing more, nil when it took everything.
type PullStats struct {
	Applied, Deferred, Failed, Held int
	LastError                       string
	Refused                         error
}

// SourceFilter tells whether a device may be asked now for the blocks of a
// file of this size.
type SourceFilter func(d identity.DeviceID, size int64) bool

// SetSourceFilter limits the devices asked for blocks by file size; nil
// lifts the limit.
func (f *Folder) SetSourceFilter(fn SourceFilter) {
	if fn == nil {
		f.sources.Store(nil)
		return
	}
	f.sources.Store(&fn)
}

// allowed reports whether the device that announced c may be asked for its
// blocks now.
func (f *Folder) allowed(c Candidate) bool {
	fn := f.sources.Load()
	if fn == nil {
		return true
	}
	var size int64
	for _, b := range c.Envelope.Blocks {
		size += int64(b.Size) - Overhead
	}
	return (*fn)(c.Device, size)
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

// ApplyRemote stores entries announced by a trusted device, and forgets those
// it withdraws. It reports whether an earlier update was missed
// (Store.PutRemote).
func (f *Folder) ApplyRemote(dev identity.DeviceID, indexID []byte, prev *uint64, files []*pb.SealedFile, withdrawn ...*pb.WithdrawnFile) (missed bool, err error) {
	// Nothing was needed until now: what these entries bring has waited
	// since now, however long ago the last pull was (LastProgress). Noted
	// before they are stored, so that no reader sees them with the older
	// time.
	has, err := f.store.HasNeeds()
	if err != nil {
		return false, err
	}
	if !has {
		f.progressed()
	}
	rejected, missed, err := f.store.PutRemote(dev, indexID, prev, files, withdrawn...)
	if err != nil {
		return false, err
	}
	if len(rejected) > 0 {
		f.emit(Event{Type: "vault-entry-refused", Device: dev, Count: len(rejected),
			Message: fmt.Sprintf("%d entries refused, first: %s", len(rejected), rejected[0].Reason)})
	}
	return missed, nil
}

// announceEvery is how often a long pull lets the other devices know of what
// it already adopted.
const announceEvery = 5 * time.Second

// Pull fetches the blocks of newer entries and adopts them, then the blocks
// that the disk lost. What it receives is recorded by batches. It stops at the
// first write the disk refuses: every other entry would fetch its blocks for
// nothing.
func (f *Folder) Pull(ctx context.Context, src Source) (PullStats, error) {
	f.pullMu.Lock()
	defer f.pullMu.Unlock()
	var st PullStats
	b := newBatch(f.store, f.now())
	announced, at := 0, f.now()
	announce := func() {
		if st.Applied > announced {
			f.emit(Event{Type: "vault-updated", Count: st.Applied - announced})
			announced = st.Applied
		}
		at = f.now()
	}
	record := func() error {
		entries := len(b.entries)
		adopted, err := b.record(f.now())
		st.Applied += adopted
		st.Failed += entries - adopted
		if err != nil {
			st.LastError = err.Error()
		}
		if errors.Is(err, ErrStorage) {
			return err
		}
		return nil // an entry refused is asked for again, if it is still needed
	}
	// received follows each block and each entry: one of many gigabytes does
	// not hold back what came before it.
	received := func() (err error) {
		f.progressed()
		if b.due(f.now()) {
			err = record()
		}
		if f.now().Sub(at) >= announceEvery {
			announce()
		}
		return err
	}
	var after []byte
	var storage error
	for ctx.Err() == nil && storage == nil {
		needs, err := f.store.Needs(after, needPage)
		if err != nil {
			record()
			announce()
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
			if err := f.pullOne(ctx, n, src, b, &st, received); errors.Is(err, ErrStorage) {
				storage = err
				break
			}
		}
	}
	storage = cmp.Or(storage, record()) // stopped or not, what came is kept
	if storage == nil && ctx.Err() == nil {
		storage = f.repair(ctx, src, b, &st, received, record)
	}
	st.Refused = storage
	announce()
	f.mu.Lock()
	f.last, f.lastAt = st, f.now()
	f.mu.Unlock()
	return st, ctx.Err()
}

// repair asks again for the blocks that the disk lost or altered. It returns
// an error when the disk refuses them.
func (f *Folder) repair(ctx context.Context, src Source, b *batch, st *PullStats, received, record func() error) (storage error) {
	damaged, err := f.store.Damaged()
	if err != nil || len(damaged) == 0 || src == nil {
		return err
	}
	before := b.stored
	for _, l := range damaged {
		if ctx.Err() != nil || storage != nil {
			break
		}
		data, err := src.FetchSealed(ctx, nil, f.id, l.ID, l.Size)
		if err == nil {
			err = b.putBlock(l.ID, data, nil)
		}
		switch {
		case err == nil:
			storage = received()
			continue
		case errors.Is(err, ErrStorage):
			storage = err
		default:
			st.Deferred++ // no device has it for now
		}
		st.LastError = err.Error()
	}
	if storage = cmp.Or(storage, record()); storage != nil {
		st.Failed++
	}
	if repaired := b.stored - before; repaired > 0 {
		f.emit(Event{Type: "vault-block-repaired", Count: repaired})
	}
	return storage
}

// pullOne adds to a batch the best candidate whose blocks can be fetched. The
// error, also counted, is why none was.
func (f *Folder) pullOne(ctx context.Context, n Need, src Source, b *batch, st *PullStats, received func() error) error {
	var devices []identity.DeviceID
	limited := false
	for _, c := range n.Candidates {
		if !f.allowed(c) {
			limited = true
			continue
		}
		if !slices.Contains(devices, c.Device) {
			devices = append(devices, c.Device)
		}
	}
	if len(devices) == 0 && limited {
		st.Held++
		return nil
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
		err := f.fetchBlocks(ctx, c.Envelope, order, src, b, received)
		if err == nil {
			b.entries = append(b.entries, c)
			return received()
		}
		lastErr = err
		if errors.Is(err, ErrStorage) {
			break
		}
	}
	if errors.Is(lastErr, ErrNoSource) || ctx.Err() != nil {
		st.Deferred++
	} else {
		st.Failed++
	}
	if lastErr != nil {
		st.LastError = lastErr.Error()
	}
	return lastErr
}

func (f *Folder) fetchBlocks(ctx context.Context, env *pb.Envelope, devices []identity.DeviceID, src Source, b *batch, received func() error) error {
	for _, l := range env.Blocks {
		if err := ctx.Err(); err != nil {
			return err
		}
		ok, err := b.hasBlock(l.Id)
		if err != nil {
			return err
		}
		if ok {
			continue
		}
		if src == nil {
			return ErrNoSource
		}
		data, err := src.FetchSealed(ctx, devices, f.id, l.Id, l.Size)
		if err != nil {
			return err
		}
		if len(data) != int(l.Size) {
			return errors.New("encrypted block has the wrong size")
		}
		if err := b.putBlock(l.Id, data, env); err != nil {
			return err
		}
		// An entry of many gigabytes takes longer than any stall delay:
		// each block it gains counts, not only the entry once adopted.
		if err := received(); err != nil {
			return err
		}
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

// tally is the last count of a store.
type tally struct {
	Counts
	changes uint64
	at      time.Time
	cost    time.Duration
}

// counts is Store.Counts, which reads three tables whole while the state is
// asked for every few seconds: a count is good as long as the store does not
// change and, while it does, for ten times what it took.
func (f *Folder) counts() (Counts, error) {
	f.tallyMu.Lock()
	defer f.tallyMu.Unlock()
	now := time.Now() // the cost is real, whatever the folder's clock
	changes := f.store.changes.Load()
	if t := f.tally; t != nil && (t.changes == changes || now.Sub(t.at) < 10*t.cost) {
		return t.Counts, nil
	}
	c, err := f.store.Counts()
	if err != nil {
		return c, err
	}
	f.tally = &tally{Counts: c, changes: changes, at: now, cost: time.Since(now)}
	return c, nil
}

// Status describes a vault folder.
type Status struct {
	Counts
	// Error is why the vault receives nothing, when that is not the lack of
	// a device to ask (a full disk); empty otherwise.
	Error     string
	LastPull  time.Time
	LastStats PullStats
}

// Status returns the folder's state.
func (f *Folder) Status() (Status, error) {
	c, err := f.counts()
	f.mu.Lock()
	defer f.mu.Unlock()
	st := Status{Counts: c, LastPull: f.lastAt, LastStats: f.last}
	if f.last.Refused != nil {
		st.Error = f.last.Refused.Error()
	}
	return st, err
}
