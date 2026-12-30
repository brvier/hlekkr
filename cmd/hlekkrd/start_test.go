package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"hlekkr/core/api"
	"hlekkr/core/config"
	"hlekkr/core/identity"
	"hlekkr/core/node"
)

// The daemon is this test binary, started again: its exit code, its standard
// error and its signals are what is tested.
func TestMain(m *testing.M) {
	if os.Getenv("RUN_MAIN") != "" {
		main()
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func waitUntil(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(30 * time.Second); !ok(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("still waiting for %s", what)
		}
	}
}

// output is what a daemon wrote so far.
type output struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (o *output) Write(p []byte) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.b.Write(p)
}

func (o *output) String() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.b.String()
}

// private is a configuration that stays on this machine: no other address
// than the loopback one, no announcement on the network.
func private(name string) *config.Config {
	off := false
	return &config.Config{Device: config.Device{Name: name, Listen: []string{"127.0.0.1:0"}, LocalDiscovery: &off}}
}

func nodeOptions(paths config.Paths) node.Options {
	return node.Options{Paths: paths, Log: slog.New(slog.DiscardHandler), DialBackoffMax: 200 * time.Millisecond}
}

// newNode starts a node on the loopback address only.
func newNode(t *testing.T, folders ...config.Folder) *node.Node {
	t.Helper()
	dir := t.TempDir()
	paths := config.Paths{ConfigFile: filepath.Join(dir, "config.toml"), StateDir: filepath.Join(dir, "state")}
	cfg := private("other")
	cfg.Folders = folders
	if err := cfg.Save(paths.ConfigFile); err != nil {
		t.Fatal(err)
	}
	n, err := node.New(nodeOptions(paths))
	if err != nil {
		t.Fatal(err)
	}
	if err := n.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(n.Stop)
	return n
}

// shortDir returns a directory for a socket. Not t.TempDir: with the test's
// name in it, a socket's path gets too long, on a Mac first.
func shortDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "hd")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return dir
}

// home is where a daemon under test finds everything: its configuration, its
// state and its runtime directory, none of them the user's.
type home string

func newHome(t *testing.T, cfg *config.Config) home {
	t.Helper()
	h := home(shortDir(t))
	if err := os.Mkdir(h.runtime(), 0o700); err != nil {
		t.Fatal(err)
	}
	if cfg != nil {
		if err := cfg.Save(h.config()); err != nil {
			t.Fatal(err)
		}
	}
	return h
}

func (h home) config() string  { return filepath.Join(string(h), "config", "hlekkr", "config.toml") }
func (h home) state() string   { return filepath.Join(string(h), "state", "hlekkr") }
func (h home) runtime() string { return filepath.Join(string(h), "run") }
func (h home) client() *api.Client {
	return api.NewClient(filepath.Join(h.runtime(), "hlekkr.sock"))
}

type process struct {
	*exec.Cmd
	out  *output
	done chan error
}

func (h home) start(t *testing.T, args ...string) *process {
	t.Helper()
	p := &process{Cmd: exec.Command(os.Args[0], append([]string{"-notify-command", ""}, args...)...), out: &output{}, done: make(chan error, 1)}
	p.Env = []string{"RUN_MAIN=1", "PATH=" + os.Getenv("PATH"), "HOME=" + string(h), "XDG_CONFIG_HOME=" + filepath.Join(string(h), "config"),
		"XDG_STATE_HOME=" + filepath.Join(string(h), "state"), "XDG_RUNTIME_DIR=" + h.runtime()}
	p.Stderr = p.out
	if err := p.Start(); err != nil {
		t.Fatal(err)
	}
	go func() { p.done <- p.Wait() }()
	t.Cleanup(func() { p.Process.Kill() })
	return p
}

// answers waits until the daemon answers on its socket.
func (p *process) answers(t *testing.T, c *api.Client) {
	t.Helper()
	waitUntil(t, "an answer of the daemon", func() bool {
		select {
		case err := <-p.done:
			t.Fatalf("the daemon stopped (%v):\n%s", err, p.out)
		default:
		}
		return c.Do(t.Context(), "GET", "/status", nil, nil) == nil
	})
}

// stop asks the daemon to end, and expects it to end well.
func (p *process) stop(t *testing.T) {
	t.Helper()
	p.Process.Signal(syscall.SIGTERM)
	select {
	case err := <-p.done:
		if err != nil {
			t.Errorf("stopped with %v:\n%s", err, p.out)
		}
	case <-time.After(30 * time.Second):
		t.Fatalf("still running after SIGTERM:\n%s", p.out)
	}
}

// refused waits for a daemon that must not run, and returns what it wrote.
func (p *process) refused(t *testing.T) string {
	t.Helper()
	select {
	case err := <-p.done:
		if err == nil {
			t.Errorf("exit code 0:\n%s", p.out)
		}
	case <-time.After(30 * time.Second):
		t.Fatalf("still running:\n%s", p.out)
	}
	return p.out.String()
}

// TestStartsWhereItsDirectoriesAre: a runtime directory that others may list,
// as in a container, and a state or a configuration moved to another disk by
// a link are usual places, not dangerous ones.
func TestStartsWhereItsDirectoriesAre(t *testing.T) {
	moved := func(t *testing.T, dir string) {
		target := filepath.Join(shortDir(t), "disk")
		if _, err := os.Stat(dir); err == nil {
			if err := os.Rename(dir, target); err != nil {
				t.Fatal(err)
			}
		} else if err := os.MkdirAll(target, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Dir(dir), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, dir); err != nil {
			t.Fatal(err)
		}
	}
	for name, prepare := range map[string]func(t *testing.T, h home){
		"runtime directory in mode 0755": func(t *testing.T, h home) { os.Chmod(h.runtime(), 0o755) },
		"runtime directory by a link":    func(t *testing.T, h home) { moved(t, h.runtime()) },
		"state by a link":                func(t *testing.T, h home) { moved(t, h.state()) },
		"configuration by a link":        func(t *testing.T, h home) { moved(t, filepath.Dir(h.config())) },
	} {
		t.Run(name, func(t *testing.T) {
			h := newHome(t, private("alpha"))
			prepare(t, h)
			p := h.start(t)
			p.answers(t, h.client())
			p.stop(t)
		})
	}
}

// TestLinkToNothingIsNotAFirstStart: the disk that holds the state or the
// configuration is not mounted. A new identity or an empty configuration in
// its place would make this device forget its group.
func TestLinkToNothingIsNotAFirstStart(t *testing.T) {
	for name, path := range map[string]func(h home) string{
		"state":                   home.state,
		"parent of the state":     func(h home) string { return filepath.Dir(h.state()) },
		"configuration":           home.config,
		"configuration directory": func(h home) string { return filepath.Dir(h.config()) },
	} {
		t.Run(name, func(t *testing.T) {
			h := newHome(t, private("alpha"))
			link, disk := path(h), filepath.Join(t.TempDir(), "disk")
			os.RemoveAll(link)
			os.MkdirAll(filepath.Dir(link), 0o700)
			if err := os.Symlink(filepath.Join(disk, "hlekkr"), link); err != nil {
				t.Fatal(err)
			}
			// Only the paths are followed here: a daemon that started all the
			// same would listen as the default configuration has it.
			paths := config.Paths{ConfigFile: h.config(), StateDir: h.state()}
			if err := realPaths(&paths); err == nil || !strings.Contains(err.Error(), link) {
				t.Errorf("link that leads nowhere: %v, want an error naming %s", err, link)
			}
			if _, err := os.Lstat(disk); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("something was created where the disk goes: %v", err)
			}
		})
	}
}

// TestFirstConfig: the first start leaves a file to edit, as README.md and
// docs/HUB.md say. A device that is not new but lost its configuration gets
// none, which would hide that it is missing: the node reports it.
func TestFirstConfig(t *testing.T) {
	h := newHome(t, nil)
	paths := config.Paths{ConfigFile: h.config(), StateDir: h.state()}
	if err := writeFirstConfig(paths); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(paths.ConfigFile)
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("no private configuration file after the first start: %v, %v", st, err)
	}
	cfg, err := config.Load(paths.ConfigFile)
	if err != nil {
		t.Fatal(err)
	}
	var defaults config.Config
	defaults.Defaults()
	if cfg.Device.Name != defaults.Device.Name || len(cfg.Device.Listen) != 1 || cfg.Device.Listen[0] != defaults.Device.Listen[0] {
		t.Errorf("first configuration %+v, want the defaults %+v", cfg.Device, defaults.Device)
	}

	// Edited, it stays as it is.
	edited := []byte("[device]\nname = \"mine\"\n")
	if err := os.WriteFile(paths.ConfigFile, edited, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := writeFirstConfig(paths); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(paths.ConfigFile); !bytes.Equal(b, edited) {
		t.Errorf("the configuration was written over: %s", b)
	}

	// Lost.
	if _, _, err := identity.LoadOrCreate(identity.FileStore{Dir: paths.StateDir}); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(paths.ConfigFile); err != nil {
		t.Fatal(err)
	}
	if err := writeFirstConfig(paths); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(paths.ConfigFile); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a configuration was made up for a device that had one: %v", err)
	}
}

// TestNoAPIStillSynchronizes: a socket that cannot be opened takes away the
// interfaces, not the synchronization, and is said on the standard error.
func TestNoAPIStillSynchronizes(t *testing.T) {
	folder := filepath.Join(t.TempDir(), "f")
	other := newNode(t, config.Folder{ID: "f", Path: folder})
	h := newHome(t, nil)
	id, _, err := identity.LoadOrCreate(identity.FileStore{Dir: h.state()})
	if err != nil {
		t.Fatal(err)
	}
	if err := other.AddPeer(config.Peer{ID: id.ID.String()}); err != nil {
		t.Fatal(err)
	}
	if err := other.ShareFolder("f", id.ID); err != nil {
		t.Fatal(err)
	}
	source := filepath.Join(t.TempDir(), "f")
	if err := os.MkdirAll(source, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(source, "a.txt"), []byte("hello"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := private("alpha")
	cfg.Peers = []config.Peer{{ID: other.ID().String(), Addresses: other.ListenAddrs()}}
	cfg.Folders = []config.Folder{{ID: "f", Path: source, Devices: []string{other.ID().String()}}}
	if err := cfg.Save(h.config()); err != nil {
		t.Fatal(err)
	}
	// Anybody may put a socket there.
	if err := os.Chmod(h.runtime(), 0o777); err != nil {
		t.Fatal(err)
	}
	p := h.start(t, "-journal-socket", "")
	waitUntil(t, "the file on the other device", func() bool {
		b, err := os.ReadFile(filepath.Join(folder, "a.txt"))
		return err == nil && string(b) == "hello"
	})
	waitUntil(t, "the error", func() bool { return strings.Contains(p.out.String(), "no local API") })
	if err := h.client().Do(t.Context(), "GET", "/status", nil, nil); err == nil {
		t.Error("the API answers from a directory open to everybody")
	}
	p.stop(t)
}

// TestAPIOpensLater: what kept the socket from opening may pass, a directory
// that is not there yet at login for instance. The same reason is said once.
func TestAPIOpensLater(t *testing.T) {
	n := newNode(t)
	dir := filepath.Join(shortDir(t), "run")
	if err := os.WriteFile(dir, nil, 0o600); err != nil { // a file in its place
		t.Fatal(err)
	}
	socket := filepath.Join(dir, "hlekkr.sock")
	var out output
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- serveAPI(ctx, n, socket, slog.New(slog.NewTextHandler(&out, nil)), time.Millisecond) }()
	waitUntil(t, "the error", func() bool { return strings.Contains(out.String(), "no local API") })
	time.Sleep(50 * time.Millisecond) // more attempts
	if err := os.Remove(dir); err != nil {
		t.Fatal(err)
	}
	c := api.NewClient(socket)
	waitUntil(t, "the API", func() bool { return c.Do(t.Context(), "GET", "/status", nil, nil) == nil })
	if got := strings.Count(out.String(), "no local API"); got != 1 {
		t.Errorf("the same error said %d times:\n%s", got, &out)
	}
	cancel()
	if err := <-done; err != nil {
		t.Errorf("stopped with %v", err)
	}
}

// TestSecondDaemonStops: two daemons would work on the same folders.
func TestSecondDaemonStops(t *testing.T) {
	h := newHome(t, private("alpha"))
	first := h.start(t)
	first.answers(t, h.client())
	// The same state, then only the same socket.
	for name, state := range map[string]string{"state": h.state(), "socket": filepath.Join(t.TempDir(), "state")} {
		out := h.start(t, "-state", state, "-journal-socket", "").refused(t)
		if !strings.Contains(out, "another") {
			t.Errorf("same %s: %s", name, out)
		}
	}
	first.answers(t, h.client())
	first.stop(t)
}

// TestFatalErrorIsSeen: whoever starts the daemon by hand reads why it does
// not run, even when its log goes to the journal.
func TestFatalErrorIsSeen(t *testing.T) {
	h := newHome(t, nil)
	if err := os.MkdirAll(filepath.Dir(h.config()), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(h.config(), []byte("[[folders]]\nid = \"docs\"\npath = \"Documents\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	journal := filepath.Join(shortDir(t), "journal")
	srv, err := net.ListenUnixgram("unixgram", &net.UnixAddr{Name: journal, Net: "unixgram"})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	for name, socket := range map[string]string{"journal": journal, "standard error": ""} {
		out := h.start(t, "-journal-socket", socket).refused(t)
		if !strings.Contains(out, "must be absolute") {
			t.Errorf("log on the %s: nothing says why on the standard error: %q", name, out)
		}
	}
	buf := make([]byte, 64<<10)
	srv.SetReadDeadline(time.Now().Add(30 * time.Second))
	if n, err := srv.Read(buf); err != nil || !strings.Contains(string(buf[:n]), "MESSAGE=fatal") {
		t.Errorf("in the journal: %q, %v", buf[:n], err)
	}
}

// TestOptionsAreChecked: a period of zero is a mistake, not a busy loop nor a
// daemon that stops at its first notification.
func TestOptionsAreChecked(t *testing.T) {
	h := newHome(t, private("alpha"))
	for _, args := range [][]string{{"-notify-interval", "0"}, {"-notify-interval", "-1s"}, {"-hub-check-interval", "-1s"}} {
		out := h.start(t, append(args, "-notify-command", "true")...).refused(t)
		if strings.Contains(out, "panic") || !strings.Contains(out, "interval") {
			t.Errorf("%v: %s", args, out)
		}
	}
}

// TestUnderJournal: JOURNAL_STREAM is inherited by everything a session
// starts. Only the daemon whose standard error is that stream writes to the
// journal.
func TestUnderJournal(t *testing.T) {
	f, err := os.Create(filepath.Join(t.TempDir(), "stream"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	defer func(old *os.File) { os.Stderr = old }(os.Stderr)
	os.Stderr = f
	t.Setenv("JOURNAL_STREAM", "1:2")
	if h := newJournalHandler(slog.LevelInfo, journalSocket); h != nil {
		h.conn.Close()
		t.Error("the log of a daemon started in a terminal goes to the journal")
	}
	if underJournal() {
		t.Error("another stream passes for the journal")
	}
	st, err := f.Stat()
	if err != nil {
		t.Fatal(err)
	}
	sys := st.Sys().(*syscall.Stat_t)
	t.Setenv("JOURNAL_STREAM", fmt.Sprintf("%d:%d", sys.Dev, sys.Ino))
	if !underJournal() {
		t.Error("the journal's stream is not recognized")
	}
}

// TestJournalKeepsEveryField: the attributes given to a logger are fields of
// each of its entries.
func TestJournalKeepsEveryField(t *testing.T) {
	journal := filepath.Join(shortDir(t), "journal")
	srv, err := net.ListenUnixgram("unixgram", &net.UnixAddr{Name: journal, Net: "unixgram"})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	log := slog.New(newJournalHandler(slog.LevelInfo, journal)).With("folder", "docs", "device", "ABC").WithGroup("scan").With("files", 3)
	log.Info("done", "errors", 0)
	buf := make([]byte, 64<<10)
	n, err := srv.Read(buf)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"\nFOLDER=docs\n", "\nDEVICE=ABC\n", "\nSCAN_FILES=3\n", "\nSCAN_ERRORS=0\n"} {
		if !strings.Contains(string(buf[:n]), want) {
			t.Errorf("no %q in %q", want, buf[:n])
		}
	}
}
