package vault

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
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

	pullMu sync.Mutex
	mu     sync.Mutex
	last   PullStats
	lastAt time.Time
}

// PullStats summarizes a pull.
type PullStats struct {
	Applied, Deferred, Failed int
	LastError                 string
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
	var devices []identity.DeviceID
	for _, c := range n.Candidates {
		if !slices.Contains(devices, c.Device) {
			devices = append(devices, c.Device)
		}
	}
	var lastErr error
	for _, c := range n.Candidates {
		// Devices announcing this very entry first, then the others.
		order := []identity.DeviceID{c.Device}
		for _, o := range n.Candidates {
			if o.Device != c.Device && bytes.Equal(o.File.Envelope, c.File.Envelope) {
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
	}
	return nil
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
