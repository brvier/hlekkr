//go:build linux || darwin

package tui

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"slices"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// escWait is how long a lone escape waits for the rest of a sequence (a
// key cut in two reads, over SSH) before it counts as the Escape key.
const escWait = 50 * time.Millisecond

// screenOn: the alternate screen, the cursor hidden, pasted texts marked as
// such. screenOff undoes them.
const (
	screenOn  = "\x1b[?1049h\x1b[?25l\x1b[?2004h"
	screenOff = "\x1b[?2004l\x1b[0m\x1b[?25h\x1b[?1049l"
)

// terminal connects the interface to a real one, and to the daemon.
type terminal struct {
	api    API
	app    *App
	out    *os.File
	input  chan chunk
	keys   keyReader
	resize chan os.Signal
	stop   chan os.Signal
	frame  string // on the screen now
}

// chunk is what the terminal sent at once, and when.
type chunk struct {
	b  []byte
	at time.Time
}

// Run drives the interface on the terminal in and out until the user
// quits: raw mode, the alternate screen, a refresh every two seconds.
func Run(c API, in, out *os.File) (err error) {
	fd := int(in.Fd())
	saved, err := unix.IoctlGetTermios(fd, getTermios)
	if err != nil {
		return errors.New("ui : l'entrée n'est pas un terminal")
	}
	t := &terminal{api: c, out: out, input: make(chan chunk, 64), resize: make(chan os.Signal, 1), stop: make(chan os.Signal, 1)}
	// Apart: a new size, still to be drawn, must not hide a signal to stop.
	signal.Notify(t.resize, syscall.SIGWINCH)
	defer signal.Stop(t.resize)
	signal.Notify(t.stop, syscall.SIGTERM, syscall.SIGHUP, syscall.SIGINT)
	defer signal.Stop(t.stop)

	raw := *saved
	raw.Iflag &^= unix.IGNBRK | unix.BRKINT | unix.PARMRK | unix.ISTRIP | unix.INLCR | unix.IGNCR | unix.ICRNL | unix.IXON
	raw.Oflag &^= unix.OPOST
	raw.Lflag &^= unix.ECHO | unix.ECHONL | unix.ICANON | unix.ISIG | unix.IEXTEN
	raw.Cflag &^= unix.CSIZE | unix.PARENB
	raw.Cflag |= unix.CS8
	raw.Cc[unix.VMIN], raw.Cc[unix.VTIME] = 1, 0
	if err := unix.IoctlSetTermios(fd, setTermios, &raw); err != nil {
		return err
	}
	t.app = New(t, time.Now)
	// Last: the terminal is itself again without waiting for the daemon.
	defer func() { err = t.cancelCode() }()
	// Undone whatever happens.
	io.WriteString(out, screenOn)
	defer func() {
		io.WriteString(out, screenOff)
		unix.IoctlSetTermios(fd, setTermios, saved)
	}()

	go func(input chan<- chunk) {
		defer close(input)
		for {
			buf := make([]byte, 256)
			n, err := in.Read(buf)
			if err != nil {
				return
			}
			input <- chunk{buf[:n], time.Now()}
		}
	}(t.input)
	t.loop()
	return nil
}

// cancelCode cancels the pairing code that was shown, if it may still be good
// when the interface ends: it opens the group to whoever has seen it.
func (t *terminal) cancelCode() error {
	code := t.app.code
	if code == nil || time.Now().After(code.Expires) {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := t.api.Do(ctx, "DELETE", "/pairing", nil, nil); err != nil {
		return fmt.Errorf("le code d'appairage n'a pas pu être annulé, il peut rester valable jusqu'à %s : %w",
			code.Expires.Local().Format(time.TimeOnly), err)
	}
	return nil
}

// loop serves the terminal until the user quits, a signal stops it or the
// terminal is gone.
func (t *terminal) loop() {
	// The state is read in the background: a daemon that takes its time holds
	// up no key.
	type state struct {
		overview
		err      error
		requests int // of the interface, when the reading began
	}
	states := make(chan state, 1)
	reading := false
	refresh := func() {
		if reading {
			return
		}
		reading = true
		go func(requests int) {
			o, err := fetch(t.api)
			states <- state{o, err, requests}
		}(t.app.requests)
	}
	refresh()
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for ticks := 0; !t.app.Quit(); {
		t.draw()
		var escape <-chan time.Time
		if t.keys.escaped() {
			escape = time.After(escWait)
		}
		select {
		case c, ok := <-t.input:
			if !ok {
				return
			}
			t.app.Input(t.keys.read(c.b), c.at)
		case <-escape:
			t.app.Input(t.keys.escape(), time.Now())
		case <-t.stop:
			return
		case <-t.resize:
			t.frame = ""
		case s := <-states:
			reading = false
			// Begun before the last request, it may not hold what that one
			// changed.
			if s.requests == t.app.requests {
				t.app.show(s.overview, s.err)
			}
		case <-tick.C:
			if ticks++; ticks%2 == 0 {
				refresh()
			}
		}
	}
}

// Do sends a request of the interface. Until the daemon answers, the terminal
// is still served: Ctrl-C, a signal and a new size do not wait for it.
func (t *terminal) Do(ctx context.Context, method, path string, body, out any) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	if t.app.quit {
		return context.Canceled
	}
	done := make(chan error, 1)
	go func() { done <- t.api.Do(ctx, method, path, body, out) }()
	quit := func() {
		t.app.quit = true
		cancel()
	}
	slow := time.After(200 * time.Millisecond)
	for {
		select {
		case err := <-done:
			t.app.busy, t.app.answered = false, time.Now()
			return err
		case <-slow:
			t.app.busy = true
			t.draw()
		case <-t.resize:
			t.frame = ""
			t.draw()
		case <-t.stop:
			quit()
		case c, ok := <-t.input:
			if !ok {
				t.input = nil
				quit()
				continue
			}
			// Only Ctrl-C counts now: the others are about what the screen
			// showed before.
			keys := t.keys.read(c.b)
			if slices.ContainsFunc(keys, func(k Key) bool { return k.Code == KeyCtrlC }) {
				quit()
			}
			if len(keys) > 0 {
				t.app.at, t.app.deaf = c.at, true
			}
		}
	}
}

// draw writes the screen again if it changed.
func (t *terminal) draw() {
	w, h := 80, 24
	if ws, err := unix.IoctlGetWinsize(int(t.out.Fd()), unix.TIOCGWINSZ); err == nil && ws.Col > 0 && ws.Row > 0 {
		w, h = int(ws.Col), int(ws.Row)
	}
	if f := t.app.Frame(w, h); f != t.frame {
		io.WriteString(t.out, f)
		t.frame = f
	}
}
