package node

import (
	"errors"
	"fmt"
	"os"
	"sync"
	"time"

	"hlekkr/core/config"
	"hlekkr/core/fsys"
)

// storage watches over the disk that holds a folder. One that goes away
// without a word (the server of a network share is off, a disk fails) answers
// nothing, not even an error: whoever asks it something waits until it is
// back. The time it takes does not tell it from a slow one that has a lot to
// do: once it has been in use for long, it is asked a short question of its own.
type storage struct {
	wait time.Duration     // for the answer (Options.StorageWait)
	tell func(silent bool) // it stopped answering, or answers again

	mu     sync.Mutex
	fs     fsys.FS // what is asked, nil: nothing (a vault, beside the index)
	users  int     // those who may be waiting for it
	free   sync.Cond
	next   *time.Timer // the next question; nil: not in use, or being asked
	asking bool
	silent chan struct{} // closed while it does not answer
}

// errSilent is wrapped by what is given up, or put off, because a storage does
// not answer.
var errSilent = errors.New("does not answer: its server is off, or its disk fails")

func noAnswer(path string) error { return fmt.Errorf("%s %w", path, errSilent) }

func (s *storage) noAnswer() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return noAnswer(s.fs.Root())
}

func newStorage(wait time.Duration, tell func(silent bool)) *storage {
	s := &storage{wait: wait, tell: tell, silent: make(chan struct{})}
	s.free.L = &s.mu
	return s
}

// watch says which disk is put the questions.
func (s *storage) watch(fs fsys.FS) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.fs = fs
}

// enter is called before what may wait for the disk, leave after it.
func (s *storage) enter() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.users++
	s.planLocked()
}

func (s *storage) leave() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.users--; s.users > 0 {
		return
	}
	if s.next != nil {
		s.next.Stop()
		s.next = nil
	}
	s.free.Broadcast()
}

// using is enter, fn and leave.
func (s *storage) using(fn func()) {
	s.enter()
	defer s.leave()
	fn()
}

// left waits until nobody uses the disk.
func (s *storage) left() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for s.users > 0 {
		s.free.Wait()
	}
}

func (s *storage) planLocked() {
	if s.fs != nil && s.users > 0 && !s.asking && s.next == nil {
		s.next = time.AfterFunc(3*s.wait, s.ask)
	}
}

// ask puts a question to the disk and waits for the answer, however long it
// takes.
func (s *storage) ask() {
	s.mu.Lock()
	if s.users == 0 || s.asking {
		s.mu.Unlock()
		return
	}
	s.asking, s.next = true, nil
	fs := s.fs
	s.mu.Unlock()

	answered := make(chan struct{})
	go func() {
		fs.Space() // no cache answers this one in the place of the server
		close(answered)
	}()
	select {
	case <-answered:
	case <-time.After(s.wait):
		s.mu.Lock()
		close(s.silent)
		s.mu.Unlock()
		s.tell(true)
		<-answered
		s.mu.Lock()
		s.silent = make(chan struct{})
		s.mu.Unlock()
		s.tell(false)
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	s.asking = false
	s.planLocked()
}

// silence is closed while the disk does not answer.
func (s *storage) silence() <-chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.silent
}

// failure says that the disk does not answer, nil while it does.
func (s *storage) failure() error {
	select {
	case <-s.silence():
		return s.noAnswer()
	default:
		return nil
	}
}

// attempt runs fn, which uses the disk, for one who entered. It tells whether
// fn ended: when the disk does not answer, fn is left behind, or not even
// started. It leaves once fn has ended.
func (s *storage) attempt(fn func()) bool {
	silent := s.silence()
	select {
	case <-silent:
		s.leave()
		return false
	default:
	}
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		defer s.leave()
		fn()
	}()
	select {
	case <-ended:
		return true
	case <-silent:
		return false
	}
}

var errNotDirectory = errors.New("is not a directory")

// checkRoot looks at what is in the place of a folder. A directory that is not
// there says nothing against it: it is to be made, or its disk is away.
func checkRoot(fs fsys.FS) error {
	st, err := fs.Lstat(".")
	switch {
	case errors.Is(err, os.ErrNotExist):
		return nil
	case err == nil && !st.IsDir():
		return fmt.Errorf("%s %w", fs.Root(), errNotDirectory)
	}
	return err
}

// lookAt tells where a directory that is to be a folder lies on the disk, or
// why it cannot be one: it is made if there is none. The question goes on
// alone if the disk does not answer.
func (n *Node) lookAt(path string) (config.Place, error) {
	path, err := config.ExpandPath(path)
	if err != nil {
		return config.Place{}, err
	}
	fs, err := n.opts.FS(path)
	if err != nil {
		return config.Place{}, err
	}
	type answer struct {
		place config.Place
		err   error
	}
	answered := make(chan answer, 1)
	go func() {
		err := checkRoot(fs)
		place, refused := n.paths.Place(path)
		if refused != nil {
			err = refused
		}
		answered <- answer{place, err}
	}()
	select {
	case a := <-answered:
		return a.place, a.err
	case <-time.After(n.opts.StorageWait):
		return config.Place{}, noAnswer(path)
	}
}
