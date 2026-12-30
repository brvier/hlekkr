package engine

import (
	"context"
	"errors"
	"io/fs"
	"time"

	"hlekkr/core/fsys"
	"hlekkr/core/protocol/pb"
)

// errBusy means the file changed while it was being hashed, or that it is too
// early to try again.
var errBusy = errors.New("file is being written")

// errStillWritten is shown for a file that has been so for long: until then
// it only is a file that somebody is about to finish.
var errStillWritten = errors.New("still being written after 10 minutes: not synchronized until it stops changing")

const (
	firstRetry = 2 * time.Second
	lastRetry  = 5 * time.Minute
	settling   = 3 * time.Second
	longWrite  = 10 * time.Minute
)

// writing is a file that changed while a scan read it. Reading it costs as
// much as sending it, and each of its changes starts a scan: the attempts get
// rarer as the file goes on changing, and the next one is made early once it
// has stopped.
type writing struct {
	since time.Time     // the first attempt
	delay time.Duration // between the last attempt and the next
	next  time.Time
	seen  fs.FileInfo // the file, as it was seen last
	moved time.Time   // when it was seen to have changed
	scan  uint64      // the last scan that met it
}

// settled is when the file will be read if it does not change until then:
// after a pause that is short for what lasted a moment, and that does not
// have a folder scanned every few seconds for a file that never stops.
func (w *writing) settled() time.Time { return w.moved.Add(max(settling, w.delay/8)) }

// look notes what the file is now and reports whether it is time to read it.
func (w *writing) look(st fs.FileInfo, now time.Time) bool {
	if !sameState(st, w.seen) {
		w.seen, w.moved = st, now
	}
	return !now.Before(w.next) || !now.Before(w.settled())
}

// wait is how long to leave the file alone.
func (w *writing) wait(now time.Time) time.Duration {
	next := w.next
	if s := w.settled(); s.Before(next) {
		next = s
	}
	return next.Sub(now)
}

// hashFile computes the block list of the regular file st describes, or
// returns errBusy if it is being written.
func (f *Folder) hashFile(ctx context.Context, name string, st fs.FileInfo) ([]*pb.BlockInfo, error) {
	w := f.writing[name]
	if w != nil {
		w.scan = f.scanGen
		if !w.look(st, f.now()) {
			return nil, errBusy
		}
	}
	blocks, err := f.hashSteady(ctx, name, st, func() {})
	switch {
	case err == nil:
		delete(f.writing, name)
	case errors.Is(err, errBusy):
		now := f.now()
		if w == nil {
			w = &writing{since: now, scan: f.scanGen}
			f.writing[name] = w
		}
		w.delay = min(max(2*w.delay, firstRetry), lastRetry)
		w.next = now.Add(w.delay)
		w.seen, w.moved = st, now
		if st, err := f.fs.Lstat(name); err == nil {
			w.seen = st
		}
	}
	return blocks, err
}

// scanFirst puts off what a pull was to do with name, which changed since the
// last scan: the next one records it first. A scan that already waits for the
// file to be written is not asked for.
func (f *Folder) scanFirst(name string) error {
	if f.writing[name] == nil {
		f.requestRescan()
	}
	return errDeferred
}

// hashSteady hashes a file and checks that it stays what st says from the
// first byte to the last. It gives up as soon as it does not. It calls tell
// for each block.
func (f *Folder) hashSteady(ctx context.Context, name string, st fs.FileInfo, tell func()) ([]*pb.BlockInfo, error) {
	if s := f.storage.Load(); s != nil {
		if age := f.now().Sub(st.ModTime()); age >= 0 && age < s.step {
			return nil, errBusy // changed again in the same step, its date would not tell
		}
	}
	r, err := f.fs.Open(name)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	opened, err := r.Stat()
	if err != nil {
		return nil, err
	}
	if opened.Size() != st.Size() {
		return nil, errBusy
	}
	blocks, size, err := hashBlocks(ctx, tellingReader{steadyReader{r, opened}, tell})
	if err != nil {
		return nil, err
	}
	after, err := f.fs.Lstat(name) // the file may have been replaced
	if err != nil {
		return nil, err
	}
	if size != st.Size() || !sameState(st, after) {
		return nil, errBusy
	}
	return blocks, nil
}

// steadyReader reads a file as long as it is what it was once opened.
type steadyReader struct {
	fsys.File
	opened fs.FileInfo
}

func (r steadyReader) Read(p []byte) (int, error) {
	now, err := r.File.Stat()
	if err != nil {
		return 0, err
	}
	if !sameState(r.opened, now) {
		return 0, errBusy
	}
	return r.File.Read(p)
}

// sameState reports whether a file has not changed between two looks.
func sameState(a, b fs.FileInfo) bool {
	return a.Size() == b.Size() && a.ModTime().Equal(b.ModTime()) && fsys.ChangeTime(a) == fsys.ChangeTime(b)
}
