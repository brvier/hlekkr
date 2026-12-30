package tui

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/signal"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// slowAPI is a daemon that does not answer some requests before it is told
// to, or before the caller gives up.
type slowAPI struct {
	mu      sync.Mutex
	fake    *fakeAPI
	held    string         // "METHOD path" of the requests held
	waiting map[string]int // held now
	free    chan struct{}
}

func newSlowAPI() *slowAPI {
	return &slowAPI{fake: fixture(), waiting: map[string]int{}, free: make(chan struct{})}
}

func (s *slowAPI) hold(request string) { s.mu.Lock(); s.held = request; s.mu.Unlock() }

func (s *slowAPI) answers(request string, v any) {
	s.mu.Lock()
	s.fake.answer[request] = v
	s.mu.Unlock()
}

// holding tells whether a request of the kind now held waits.
func (s *slowAPI) holding() bool { s.mu.Lock(); defer s.mu.Unlock(); return s.waiting[s.held] > 0 }

func (s *slowAPI) calls() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.fake.calls)
}

func (s *slowAPI) Do(ctx context.Context, method, path string, body, out any) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if request := method + " " + path; s.held == request {
		s.waiting[request]++
		s.mu.Unlock()
		var err error
		select {
		case <-s.free:
		case <-ctx.Done():
			err = ctx.Err()
		}
		s.mu.Lock()
		s.waiting[request]--
		if err != nil {
			return err
		}
	}
	return s.fake.Do(ctx, method, path, body, out)
}

// pseudo is the interface running in a pseudo-terminal, seen from the
// keyboard and the screen.
type pseudo struct {
	t      *testing.T
	master *os.File
	slave  *os.File
	before unix.Termios
	api    *slowAPI
	done   chan error

	mu     sync.Mutex
	output bytes.Buffer
}

func runInTerminal(t *testing.T) *pseudo {
	t.Helper()
	master, err := os.OpenFile("/dev/ptmx", os.O_RDWR|unix.O_NOCTTY, 0)
	if err != nil {
		t.Skipf("no pseudo-terminal: %v", err)
	}
	p := &pseudo{t: t, master: master, done: make(chan error, 1), api: newSlowAPI()}
	if err := unix.IoctlSetPointerInt(int(master.Fd()), unix.TIOCSPTLCK, 0); err != nil {
		t.Fatal(err)
	}
	n, err := unix.IoctlGetInt(int(master.Fd()), unix.TIOCGPTN)
	if err != nil {
		t.Fatal(err)
	}
	if p.slave, err = os.OpenFile(fmt.Sprintf("/dev/pts/%d", n), os.O_RDWR|unix.O_NOCTTY, 0); err != nil {
		t.Fatal(err)
	}
	p.resize(80, 24)
	p.before = p.settings()
	// The signals of the test must not end it before Run listens to them, nor
	// after.
	own := make(chan os.Signal, 16)
	signal.Notify(own, syscall.SIGTERM, syscall.SIGHUP, syscall.SIGINT, syscall.SIGWINCH)
	go func() {
		buf := make([]byte, 4096)
		for {
			n, err := master.Read(buf)
			if err != nil {
				return
			}
			p.mu.Lock()
			p.output.Write(buf[:n])
			p.mu.Unlock()
		}
	}()
	go func() { p.done <- Run(p.api, p.slave, p.slave) }()
	t.Cleanup(func() {
		p.slave.Close()
		master.Close()
		signal.Stop(own)
	})
	return p
}

func (p *pseudo) resize(w, h uint16) {
	if err := unix.IoctlSetWinsize(int(p.master.Fd()), unix.TIOCSWINSZ, &unix.Winsize{Col: w, Row: h}); err != nil {
		p.t.Fatal(err)
	}
}

func (p *pseudo) settings() unix.Termios {
	s, err := unix.IoctlGetTermios(int(p.slave.Fd()), unix.TCGETS)
	if err != nil {
		p.t.Fatal(err)
	}
	return *s
}

func (p *pseudo) shown() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.output.String()
}

func (p *pseudo) until(what string, ok func() bool) {
	p.t.Helper()
	for deadline := time.Now().Add(30 * time.Second); !ok(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			s := p.shown()
			p.t.Fatalf("still waiting for %s; the end of the output: %q", what, s[max(0, len(s)-2000):])
		}
	}
}

// waitFor waits until text is drawn, after the first from bytes of output.
func (p *pseudo) waitFor(from int, text string) {
	p.t.Helper()
	p.until(fmt.Sprintf("%q", text), func() bool { return strings.Contains(csi.ReplaceAllString(p.shown()[from:], ""), text) })
}

// press sends keys, as a person who first waits for the screen: what they do
// is drawn, and time passes.
func (p *pseudo) press(keys, effect string) {
	p.t.Helper()
	from := len(p.shown())
	p.master.WriteString(keys)
	p.waitFor(from, effect)
	time.Sleep(2 * typing)
}

// ends expects the interface to leave, while the daemon still does not
// answer, and the terminal to be as before.
func (p *pseudo) ends(after string) {
	p.t.Helper()
	select {
	case err := <-p.done:
		if err != nil {
			p.t.Errorf("%s: %v", after, err)
		}
	case <-time.After(10 * time.Second):
		p.t.Fatalf("%s: still there", after)
	}
	if p.settings() != p.before {
		p.t.Errorf("%s: the terminal's settings are not restored", after)
	}
	p.until("the end of the output", func() bool { return strings.HasSuffix(p.shown(), "\x1b[?1049l") })
	if s := p.shown(); strings.LastIndex(s, "\x1b[?2004l") < strings.LastIndex(s, "\x1b[?2004h") {
		p.t.Errorf("%s: the terminal still marks what is pasted", after)
	}
}

// TestTerminalLeavesAtOnce: neither a daemon that does not answer nor a new
// size of the window stand between Ctrl-C, or a signal, and the end.
func TestTerminalLeavesAtOnce(t *testing.T) {
	kill := func(signals ...syscall.Signal) func(*pseudo) {
		return func(*pseudo) {
			for _, s := range signals {
				syscall.Kill(syscall.Getpid(), s)
			}
		}
	}
	for name, leave := range map[string]func(p *pseudo){
		"Ctrl-C":                   func(p *pseudo) { p.master.WriteString("\x03") },
		"SIGINT":                   kill(syscall.SIGINT),
		"SIGHUP":                   kill(syscall.SIGHUP),
		"SIGTERM after a new size": kill(syscall.SIGWINCH, syscall.SIGWINCH, syscall.SIGTERM),
	} {
		for _, held := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, during a request: %v", name, held), func(t *testing.T) {
				p := runInTerminal(t)
				p.waitFor(0, "Documents")
				if held {
					p.api.hold("POST /folders/docs-a1b2c/rescan")
					p.press("r", "En attente du démon")
				}
				leave(p)
				p.ends(name)
			})
		}
	}
}

// TestNewSizeDuringARequest: the screen follows its window.
func TestNewSizeDuringARequest(t *testing.T) {
	p := runInTerminal(t)
	p.waitFor(0, "Documents")
	p.api.hold("POST /folders/docs-a1b2c/rescan")
	p.press("r", "En attente du démon")
	from := len(p.shown())
	p.resize(100, 30)
	// The kernel tells the processes of the terminal, which is not the one of
	// this test.
	syscall.Kill(syscall.Getpid(), syscall.SIGWINCH)
	p.until("a screen of 30 lines", func() bool { return strings.Count(p.shown()[from:], "\r\n") >= 29 })
	close(p.api.free)
	p.waitFor(from, "Rescan demandé")
	p.press("q", "")
	p.ends("q")
}

// TestSlowDaemonHoldsUpNoKey: the state is read every two seconds. While a
// daemon takes its time to give it, what is typed still shows.
func TestSlowDaemonHoldsUpNoKey(t *testing.T) {
	p := runInTerminal(t)
	p.waitFor(0, "Documents")
	p.api.hold("GET /status")
	p.until("the reading of the state", p.api.holding)
	p.press("j", "/home/u/Notes")
	p.press("j", "choisir le chemin")
	p.press("\r", "Chemin du nouveau dossier")
	p.press("/srv", "> /srv")
	if !p.api.holding() {
		t.Error("the daemon answered meanwhile: nothing was tested")
	}
	p.master.WriteString("\x03")
	p.ends("Ctrl-C")
}

// TestKeysDuringARequestAreForgotten: they were meant for what the screen
// showed before. Here a second "x", "o" would remove another device.
func TestKeysDuringARequestAreForgotten(t *testing.T) {
	p := runInTerminal(t)
	p.waitFor(0, "Documents")
	p.press("\x1b[F", "Vous choisissez sa confiance")
	p.press("k", "PIHUB")
	p.api.hold("DELETE /devices/PIHUB")
	p.press("x", "Retirer pi du groupe")
	p.press("o", "En attente du démon")
	p.master.WriteString("k")
	p.master.WriteString("x")
	p.master.WriteString("o")
	p.until("the keys to be read", func() bool {
		n, err := unix.IoctlGetInt(int(p.slave.Fd()), unix.TIOCINQ)
		return err != nil || n == 0
	})
	time.Sleep(silence / 2)
	from := len(p.shown())
	close(p.api.free)
	p.waitFor(from, "pi est retiré du groupe")
	time.Sleep(2 * silence) // from now on a key counts
	p.press("x", "Retirer pi du groupe")
	if want := []string{"DELETE /devices/PIHUB"}; !slices.Equal(p.api.calls(), want) {
		t.Errorf("requests %q, want %q", p.api.calls(), want)
	}
	p.master.WriteString("\x03")
	p.ends("Ctrl-C")
}

// TestPasteInTheTerminal: the terminal is asked to mark what is pasted, and
// a text of several lines waits for Enter.
func TestPasteInTheTerminal(t *testing.T) {
	p := runInTerminal(t)
	p.waitFor(0, "Documents")
	if !strings.Contains(p.shown(), "\x1b[?2004h") {
		t.Error("the terminal is not asked to mark what is pasted")
	}
	p.press("j", "/home/u/Notes")
	p.press("j", "choisir le chemin")
	p.press("\r", "Chemin du nouveau dossier")
	p.master.WriteString(pasteStart + "/srv/ph")
	p.press("otos\r\nxo"+pasteEnd, "> /srv/photosxo")
	if len(p.api.calls()) != 0 {
		t.Errorf("requests %q", p.api.calls())
	}
	p.master.WriteString("\x03")
	p.ends("Ctrl-C")
}
