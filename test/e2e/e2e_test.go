// Package e2e runs the phase 1 acceptance scenarios (SPEC.md §12) against
// the real binaries: two daemons on loopback, configured with hlekkrctl.
//
//	HLEKKR_E2E=1 go test ./test/e2e -v                 # quick sizes
//	HLEKKR_E2E=1 HLEKKR_E2E_BIG=1 HLEKKR_E2E_DIR=~/.cache go test ./test/e2e -v -timeout 60m
package e2e

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"math/rand/v2"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

var binDir string

func TestMain(m *testing.M) {
	if os.Getenv("HLEKKR_E2E") == "" {
		fmt.Println("skipping end-to-end tests (set HLEKKR_E2E=1)")
		os.Exit(0)
	}
	dir, err := os.MkdirTemp("", "hlekkr-e2e-bin-")
	if err != nil {
		panic(err)
	}
	binDir = dir
	cmd := exec.Command("go", "build", "-race", "-o", dir+"/", "hlekkr/cmd/hlekkrd", "hlekkr/cmd/hlekkrctl")
	if os.Getenv("HLEKKR_E2E_BIG") != "" {
		// The race detector slows hashing of gigabytes too much.
		cmd = exec.Command("go", "build", "-o", dir+"/", "hlekkr/cmd/hlekkrd", "hlekkr/cmd/hlekkrctl")
	}
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		panic(err)
	}
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

func baseDir(t *testing.T) string {
	t.Helper()
	base := os.Getenv("HLEKKR_E2E_DIR")
	if base == "" {
		base = os.TempDir()
	}
	if strings.HasPrefix(base, "~/") {
		home, _ := os.UserHomeDir()
		base = filepath.Join(home, base[2:])
	}
	dir, err := os.MkdirTemp(base, "hlekkr-e2e-")
	if err != nil {
		t.Fatal(err)
	}
	// Kept when the test fails: the daemons' logs and goroutine dumps are
	// the only trace of what went wrong.
	t.Cleanup(func() {
		if t.Failed() || os.Getenv("HLEKKR_E2E_KEEP") != "" {
			t.Logf("keeping %s", dir)
			return
		}
		os.RemoveAll(dir)
	})
	return dir
}

func freePort(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return ln.Addr().String()
}

type daemon struct {
	t      *testing.T
	name   string
	dir    string
	folder string
	addr   string
	cmd    *exec.Cmd
	log    *os.File
	id     string
	// exit is how the last run ended, to be read once exited is closed.
	exited chan struct{}
	exit   error
	// args are extra daemon flags.
	args []string
	// bin is the daemon binary (default: the native build).
	bin string
}

// notifications returns the desktop notifications the daemon sent, one per
// line, recorded by a stand-in for notify-send.
func (d *daemon) notifications() string {
	b, _ := os.ReadFile(filepath.Join(d.dir, "notifications"))
	return string(b)
}

func newDaemon(t *testing.T, base, name string, args ...string) *daemon {
	t.Helper()
	return newDaemonListen(t, base, name, false, args...)
}

// newDaemonListen starts a daemon; with everywhere it listens on every
// interface, which turns on local discovery announcements.
func newDaemonListen(t *testing.T, base, name string, everywhere bool, args ...string) *daemon {
	t.Helper()
	d := &daemon{t: t, name: name, dir: filepath.Join(base, name), addr: freePort(t), args: args}
	d.folder = filepath.Join(d.dir, "sync")
	os.MkdirAll(d.dir, 0o700)
	listen := d.addr
	if everywhere {
		_, port, _ := net.SplitHostPort(d.addr)
		listen = ":" + port
	}
	cfg := fmt.Sprintf("[device]\nname = %q\nlisten = [%q]\n\n[options]\nrescan_interval = \"10m\"\n", name, listen)
	if err := os.WriteFile(filepath.Join(d.dir, "config.toml"), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	d.start()
	t.Cleanup(d.stop)
	var out struct{ ID string }
	d.ctlJSON(&out, "id")
	d.id = out.ID
	return d
}

func (d *daemon) start() {
	d.t.Helper()
	log, err := os.OpenFile(filepath.Join(d.dir, "daemon.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		d.t.Fatal(err)
	}
	d.log = log
	notify := filepath.Join(d.dir, "notify.sh")
	os.WriteFile(notify, []byte("#!/bin/sh\nprintf '%s|' \"$@\" >> "+filepath.Join(d.dir, "notifications")+"\necho >> "+
		filepath.Join(d.dir, "notifications")+"\n"), 0o755)
	args := append([]string{
		"-config", filepath.Join(d.dir, "config.toml"),
		"-state", filepath.Join(d.dir, "state"),
		"-socket", filepath.Join(d.dir, "api.sock"),
		"-journal-socket=",
		"-notify-command", notify,
		"-notify-interval", "1s",
	}, d.args...)
	bin := d.bin
	if bin == "" {
		bin = filepath.Join(binDir, "hlekkrd")
	}
	d.cmd = exec.Command(bin, args...)
	d.cmd.Stdout, d.cmd.Stderr = log, log
	if err := d.cmd.Start(); err != nil {
		d.t.Fatal(err)
	}
	d.exited = make(chan struct{})
	go func(c *exec.Cmd, ch chan struct{}) { d.exit = c.Wait(); close(ch) }(d.cmd, d.exited)
	waitFor(d.t, d.name+" API", 20*time.Second, func() bool {
		_, err := d.ctl("status")
		return err == nil
	})
}

// stop ends the daemon as systemd does, and fails the test unless it ran until
// then, ends on its own in time and with the code of a success. The race
// detector, which the daemons are built with, changes that code.
func (d *daemon) stop() {
	d.t.Helper()
	if d.cmd == nil {
		return
	}
	select {
	case <-d.exited:
		d.t.Errorf("%s had ended by itself: %v", d.name, d.exit)
		d.ended()
		return
	default:
	}
	d.cmd.Process.Signal(syscall.SIGTERM)
	select {
	case <-d.exited:
		if d.exit != nil {
			d.t.Errorf("%s, asked to stop: %v", d.name, d.exit)
		}
	case <-time.After(time.Minute): // systemd gives it 90 s
		d.t.Errorf("%s, asked to stop, still runs a minute later", d.name)
		d.dump()
		return
	}
	d.ended()
}

// kill9 ends the daemon as a power cut does.
func (d *daemon) kill9() {
	d.t.Helper()
	d.cmd.Process.Signal(syscall.SIGKILL)
	<-d.exited
	if d.exit == nil || d.exit.Error() != "signal: killed" {
		d.t.Errorf("%s had ended by itself: %v", d.name, d.exit)
	}
	d.ended()
}

// dump ends the daemon with the stacks of its goroutines in its log.
func (d *daemon) dump() {
	d.t.Helper()
	d.cmd.Process.Signal(syscall.SIGQUIT)
	<-d.exited
	d.t.Logf("%s goroutines in %s", d.name, d.log.Name())
	d.ended()
}

// ended closes a run of the daemon, whose log must not tell of a fault: the
// daemon may well have survived it, and the log goes with a test that passes.
func (d *daemon) ended() {
	d.t.Helper()
	d.cmd = nil
	d.log.Close()
	b, err := os.ReadFile(d.log.Name())
	if err != nil {
		d.t.Error(err)
	} else if f := faultIn(string(b)); f != "" {
		d.t.Errorf("%s, in its log:\n%s", d.name, f)
	}
}

// faultIn returns what a program printed of its first fault: a data race, a
// panic (the API survives one, and says it is "serving"), an error of the
// runtime. It is empty when there is none.
func faultIn(out string) string {
	first := len(out)
	for _, mark := range []string{"WARNING: DATA RACE", "panic:", "panic serving", "fatal error:"} {
		if i := strings.Index(out, mark); i >= 0 {
			first = min(first, i)
		}
	}
	if first == len(out) {
		return ""
	}
	lines := strings.SplitN(out[strings.LastIndex(out[:first], "\n")+1:], "\n", 61)
	return strings.Join(lines[:min(len(lines), 60)], "\n")
}

func (d *daemon) ctl(args ...string) (string, error) {
	d.t.Helper()
	all := append([]string{"--socket", filepath.Join(d.dir, "api.sock")}, args...)
	out, err := exec.Command(filepath.Join(binDir, "hlekkrctl"), all...).CombinedOutput()
	if f := faultIn(string(out)); f != "" {
		// Not taken for a mere refusal.
		d.t.Errorf("%s: hlekkrctl %v:\n%s", d.name, args, f)
	}
	return string(out), err
}

func (d *daemon) mustCtl(args ...string) string {
	d.t.Helper()
	out, err := d.ctl(args...)
	if err != nil {
		d.t.Fatalf("%s: hlekkrctl %v: %v\n%s", d.name, args, err, out)
	}
	return out
}

func (d *daemon) ctlJSON(v any, args ...string) {
	d.t.Helper()
	out := d.mustCtl(append([]string{"--json"}, args...)...)
	if err := json.Unmarshal([]byte(out), v); err != nil {
		d.t.Fatalf("%s: %v: %s", d.name, err, out)
	}
}

// pairUp makes a and b share folder "f"; addrOfB overrides the address a
// uses to reach b (proxy). b never dials a when dialBack is false.
func pairUp(t *testing.T, a, b *daemon, addrOfB string, dialBack bool) {
	t.Helper()
	a.mustCtl("device", "add", b.id, "--name", b.name, "--addr", addrOfB)
	if dialBack {
		b.mustCtl("device", "add", a.id, "--name", a.name, "--addr", a.addr)
	} else {
		b.mustCtl("device", "add", a.id, "--name", a.name)
	}
	a.mustCtl("folder", "add", "f", a.folder, "--device", b.id)
	b.mustCtl("folder", "add", "f", b.folder, "--device", a.id)
	waitConnected(t, a, b)
}

func waitConnected(t *testing.T, a, b *daemon) {
	t.Helper()
	waitFor(t, "connection", 30*time.Second, func() bool {
		var ds []struct {
			ID        string
			Connected bool
		}
		a.ctlJSON(&ds, "devices")
		for _, d := range ds {
			if d.ID == b.id && d.Connected {
				return true
			}
		}
		return false
	})
}

func waitFor(t *testing.T, what string, timeout time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(200 * time.Millisecond)
	}
	t.Fatalf("timeout (%v) waiting for %s", timeout, what)
}

// ---------------------------------------------------------------- trees

type entry struct {
	kind string
	hash string
	mode fs.FileMode
}

func hashFile(p string) string {
	f, err := os.Open(p)
	if err != nil {
		return "<" + err.Error() + ">"
	}
	defer f.Close()
	h := sha256.New()
	io.Copy(h, f)
	return hex.EncodeToString(h.Sum(nil))
}

func tree(root string) map[string]entry {
	out := map[string]entry{}
	filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || p == root {
			return nil
		}
		rel, _ := filepath.Rel(root, p)
		if rel == ".hlekkr" {
			return filepath.SkipDir
		}
		info, err := d.Info()
		if err != nil {
			return nil
		}
		switch {
		case d.IsDir():
			out[rel] = entry{kind: "dir"}
		case info.Mode()&fs.ModeSymlink != 0:
			target, _ := os.Readlink(p)
			out[rel] = entry{kind: "link", hash: target}
		default:
			out[rel] = entry{kind: "file", hash: hashFile(p), mode: info.Mode().Perm()}
		}
		return nil
	})
	return out
}

func diff(a, b map[string]entry) []string {
	var out []string
	for k, v := range a {
		if w, ok := b[k]; !ok {
			out = append(out, "only on first: "+k)
		} else if v != w {
			out = append(out, fmt.Sprintf("differs: %s %v vs %v", k, v, w))
		}
	}
	for k := range b {
		if _, ok := a[k]; !ok {
			out = append(out, "only on second: "+k)
		}
	}
	sort.Strings(out)
	return out
}

func waitSame(t *testing.T, a, b *daemon, timeout time.Duration) {
	t.Helper()
	var last []string
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		last = diff(tree(a.folder), tree(b.folder))
		if len(last) == 0 {
			return
		}
		time.Sleep(500 * time.Millisecond)
	}
	if len(last) > 10 {
		last = append(last[:10], fmt.Sprintf("... %d more", len(last)-10))
	}
	for _, d := range []*daemon{a, b} {
		t.Logf("%s status:\n%s", d.name, d.mustCtl("status"))
		t.Logf("%s folder:\n%s", d.name, d.mustCtl("folder", "f"))
		t.Logf("%s events:\n%s", d.name, lastLines(d.mustCtl("events"), 40, "item-synced"))
	}
	for _, d := range []*daemon{a, b} {
		d.dump()
	}
	t.Fatalf("trees differ after %v:\n%s", timeout, strings.Join(last, "\n"))
}

// writeRandom writes size pseudo-random bytes (incompressible, fast) next
// to p, then moves the complete file to p in one rename, so that the folder
// never contains a partially written version.
func writeRandom(t *testing.T, p string, size int64, seed uint64) string {
	t.Helper()
	staging := filepath.Join(filepath.Dir(filepath.Dir(p)), "staging-"+filepath.Base(p))
	f, err := os.Create(staging)
	if err != nil {
		t.Fatal(err)
	}
	rng := rand.NewChaCha8([32]byte{byte(seed), byte(seed >> 8)})
	h := sha256.New()
	buf := make([]byte, 4<<20)
	for left := size; left > 0; {
		n := int64(len(buf))
		if left < n {
			n = left
		}
		rng.Read(buf[:n])
		if _, err := f.Write(buf[:n]); err != nil {
			t.Fatal(err)
		}
		h.Write(buf[:n])
		left -= n
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(staging, p); err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(h.Sum(nil))
}

func bigSize() int64 {
	if os.Getenv("HLEKKR_E2E_BIG") != "" {
		return 2 << 30
	}
	return 64 << 20
}

// tmpBytes is the size of the partial downloads in a folder.
func tmpBytes(folder string) int64 {
	var total int64
	filepath.WalkDir(filepath.Join(folder, ".hlekkr", "tmp"), func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			if info, err := d.Info(); err == nil {
				total += info.Size()
			}
		}
		return nil
	})
	return total
}

// waitPartial waits until a third of the file is downloaded but not complete
// yet.
func waitPartial(t *testing.T, folder, name string, size int64) {
	t.Helper()
	waitFor(t, "partial download of "+name, 10*time.Minute, func() bool {
		if st, err := os.Stat(filepath.Join(folder, name)); err == nil && st.Size() == size {
			t.Fatalf("%s was transferred before it could be interrupted", name)
		}
		return tmpBytes(folder) > size/3
	})
}

// checkResumed fails the test when more passed through the relay, once the
// transfer went on, than what was missing: received is the size of the
// partial download when it was interrupted. Up to eight blocks of 1 MiB are
// fetched at a time, each written once it is whole: those are asked again. A
// sixty-fourth of the size is for what goes around the blocks.
func checkResumed(t *testing.T, passed, size, received int64) {
	t.Helper()
	t.Logf("%d MiB passed again, %d of %d MiB were there", passed>>20, received>>20, size>>20)
	if limit := size - received + 8<<20 + size/64; passed > limit {
		t.Errorf("%d MiB passed, %d at most were expected: the transfer started over", passed>>20, limit>>20)
	}
}

// ---------------------------------------------------------------- tests

func TestBasicOperations(t *testing.T) {
	base := baseDir(t)
	a, b := newDaemon(t, base, "alpha"), newDaemon(t, base, "beta")
	pairUp(t, a, b, b.addr, true)

	os.MkdirAll(filepath.Join(a.folder, "docs/notes"), 0o755)
	os.WriteFile(filepath.Join(a.folder, "docs/notes/a.txt"), []byte("one"), 0o644)
	os.WriteFile(filepath.Join(a.folder, "script.sh"), []byte("#!/bin/sh\n"), 0o755)
	os.Symlink("docs/notes/a.txt", filepath.Join(a.folder, "link"))
	waitSame(t, a, b, 30*time.Second)

	os.WriteFile(filepath.Join(b.folder, "docs/notes/a.txt"), []byte("one, edited on beta"), 0o644)
	waitSame(t, a, b, 30*time.Second)
	os.Rename(filepath.Join(a.folder, "docs/notes"), filepath.Join(a.folder, "docs/renamed"))
	waitSame(t, a, b, 30*time.Second)
	os.Remove(filepath.Join(b.folder, "script.sh"))
	waitSame(t, a, b, 30*time.Second)
	if _, err := os.Stat(filepath.Join(a.folder, "script.sh")); !os.IsNotExist(err) {
		t.Fatal("deletion not propagated")
	}
	waitFor(t, "alpha saying that all is well", 30*time.Second, func() bool {
		var st struct{ State string }
		a.ctlJSON(&st, "status")
		return st.State == "ok"
	})

	// Beta no longer follows the folder: its files stay, here and on alpha,
	// whatever either does with its own.
	had := tree(b.folder)
	b.mustCtl("folder", "remove", "f")
	if d := diff(had, tree(b.folder)); len(had) == 0 || len(d) > 0 {
		t.Fatalf("beta's files, once the folder is removed: %v", d)
	}
	os.Remove(filepath.Join(b.folder, "link"))
	os.WriteFile(filepath.Join(b.folder, "docs/renamed/a.txt"), []byte("edited while apart"), 0o644)
	os.WriteFile(filepath.Join(a.folder, "later.txt"), []byte("written while apart"), 0o644)
	a.mustCtl("rescan", "f")
	b.stop() // whatever it was still doing with the folder is done
	b.start()
	waitConnected(t, a, b)
	mine, theirs := tree(a.folder), tree(b.folder)
	if len(theirs) != len(had)-1 || len(mine) != len(had)+1 || mine["docs/renamed/a.txt"] != had["docs/renamed/a.txt"] {
		t.Fatalf("beta has %v, alpha %v, both had %v", theirs, mine, had)
	}

	// Followed again, it brings together what each has: nothing is lost.
	b.mustCtl("folder", "add", "f", b.folder, "--device", a.id)
	waitSame(t, a, b, 60*time.Second)
	hashes := map[string]bool{}
	for _, e := range tree(a.folder) {
		hashes[e.hash] = true
	}
	for _, content := range []string{"edited while apart", "written while apart"} {
		if !hashes[hashOf(content)] {
			t.Errorf("%q is on neither device: %v", content, tree(a.folder))
		}
	}
}

func smallFilesTimeout() time.Duration {
	if v, err := time.ParseDuration(os.Getenv("HLEKKR_E2E_SMALL_TIMEOUT")); err == nil {
		return v
	}
	return 10 * time.Minute
}

func TestManySmallFiles(t *testing.T) {
	base := baseDir(t)
	a, b := newDaemon(t, base, "alpha"), newDaemon(t, base, "beta")
	pairUp(t, a, b, b.addr, true)
	const n = 10000
	start := time.Now()
	for i := range n {
		dir := filepath.Join(a.folder, fmt.Sprintf("d%02d", i%50))
		os.MkdirAll(dir, 0o755)
		os.WriteFile(filepath.Join(dir, fmt.Sprintf("f%05d.txt", i)), []byte(fmt.Sprintf("file %d\n", i)), 0o644)
	}
	waitSame(t, a, b, smallFilesTimeout())
	t.Logf("%d small files synchronized in %v", n, time.Since(start).Round(time.Second))
}

func TestConcurrentModification(t *testing.T) {
	base := baseDir(t)
	a, b := newDaemon(t, base, "alpha"), newDaemon(t, base, "beta")
	pairUp(t, a, b, b.addr, true)
	os.WriteFile(filepath.Join(a.folder, "doc.txt"), []byte("base"), 0o644)
	waitSame(t, a, b, 30*time.Second)

	b.stop()
	os.WriteFile(filepath.Join(a.folder, "doc.txt"), []byte("alpha version"), 0o644)
	a.mustCtl("rescan", "f")
	time.Sleep(1500 * time.Millisecond)
	os.WriteFile(filepath.Join(b.folder, "doc.txt"), []byte("beta version"), 0o644)
	b.start()
	waitSame(t, a, b, 60*time.Second)
	got := map[string]string{}
	for rel, e := range tree(a.folder) {
		if strings.HasPrefix(rel, "doc") {
			got[rel] = e.hash
		}
	}
	if len(got) != 2 {
		t.Fatalf("expected the file and one conflict copy, got %v", got)
	}
	want := map[string]bool{hashOf("alpha version"): true, hashOf("beta version"): true}
	for _, h := range got {
		if !want[h] {
			t.Fatalf("unexpected content %v", got)
		}
	}
	var conflictName string
	for rel := range got {
		if strings.Contains(rel, ".conflict-") {
			conflictName = rel
		}
	}
	for _, d := range []*daemon{a, b} {
		waitFor(t, d.name+" reporting the conflict", 30*time.Second, func() bool {
			return strings.Contains(d.mustCtl("status"), "conflit")
		})
		waitFor(t, d.name+" notifying the conflict", 30*time.Second, func() bool {
			return strings.Contains(d.notifications(), "conflit") && strings.Contains(d.notifications(), conflictName)
		})
	}
	// Keeping both versions settles the conflict on both devices.
	out := b.mustCtl("resolve", "f", conflictName, "--keep", "both")
	if !strings.Contains(out, "Conflit résolu") {
		t.Fatalf("resolve: %s", out)
	}
	for _, d := range []*daemon{a, b} {
		waitFor(t, d.name+" without conflict", 30*time.Second, func() bool {
			return !strings.Contains(d.mustCtl("status"), "conflit")
		})
	}
	waitSame(t, a, b, 30*time.Second)
	if n := len(tree(a.folder)); n != 2 {
		t.Fatalf("both versions must remain: %v", tree(a.folder))
	}
}

func lastLines(s string, n int, skip string) string {
	var keep []string
	for _, l := range strings.Split(s, "\n") {
		if skip == "" || !strings.Contains(l, skip) {
			keep = append(keep, l)
		}
	}
	if len(keep) > n {
		keep = keep[len(keep)-n:]
	}
	return strings.Join(keep, "\n")
}

func hashOf(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

func TestKill9DuringTransferResumes(t *testing.T) {
	base := baseDir(t)
	a, b := newDaemon(t, base, "alpha"), newDaemon(t, base, "beta")
	px := newProxy(t, b.addr)
	pairUp(t, a, b, px.ln.Addr().String(), false)
	size := bigSize()
	want := writeRandom(t, filepath.Join(a.folder, "big.bin"), size, 1)
	a.mustCtl("rescan", "f")
	waitPartial(t, b.folder, "big.bin", size)
	b.kill9()
	received, before := tmpBytes(b.folder), px.passed.Load()
	b.start()
	start := time.Now()
	waitFor(t, "big file on beta", 20*time.Minute, func() bool {
		st, err := os.Stat(filepath.Join(b.folder, "big.bin"))
		return err == nil && st.Size() == size
	})
	if got := hashFile(filepath.Join(b.folder, "big.bin")); got != want {
		t.Fatalf("corrupted after resume: %s != %s", got, want)
	}
	checkResumed(t, px.passed.Load()-before, size, received)
	t.Logf("completed %v after restart", time.Since(start).Round(time.Second))
	waitSame(t, a, b, time.Minute)
	if tmp := tmpBytes(b.folder); tmp != 0 {
		t.Fatalf("%d bytes of temporary files left", tmp)
	}
}

// proxy forwards TCP connections, limits their throughput (so that a
// transfer can be interrupted in the middle) and can cut them all.
type proxy struct {
	ln     net.Listener
	target string
	rate   int64        // bytes per second and direction, per connection
	passed atomic.Int64 // bytes, in both directions
	mu     sync.Mutex
	conns  []net.Conn
	up     bool
}

func throttle() int64 {
	if os.Getenv("HLEKKR_E2E_BIG") != "" {
		return 400 << 20
	}
	return 16 << 20
}

// forward copies at most rate bytes per second. No credit is kept for idle
// periods: an idle connection gets no burst afterwards.
func (p *proxy) forward(dst io.Writer, src io.Reader) {
	buf := make([]byte, 64<<10)
	for {
		n, err := src.Read(buf)
		if n > 0 {
			if _, werr := dst.Write(buf[:n]); werr != nil {
				return
			}
			p.passed.Add(int64(n))
			time.Sleep(time.Duration(float64(n) / float64(p.rate) * float64(time.Second)))
		}
		if err != nil {
			return
		}
	}
}

func newProxy(t *testing.T, target string) *proxy {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	p := &proxy{ln: ln, target: target, up: true, rate: throttle()}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			p.mu.Lock()
			up := p.up
			p.mu.Unlock()
			if !up {
				c.Close()
				continue
			}
			s, err := net.Dial("tcp", target)
			if err != nil {
				c.Close()
				continue
			}
			p.mu.Lock()
			p.conns = append(p.conns, c, s)
			p.mu.Unlock()
			go func() { p.forward(s, c); s.Close() }()
			go func() { p.forward(c, s); c.Close() }()
		}
	}()
	t.Cleanup(func() { ln.Close(); p.cut() })
	return p
}

func (p *proxy) cut() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.up = false
	for _, c := range p.conns {
		c.Close()
	}
	p.conns = nil
}

func (p *proxy) restore() {
	p.mu.Lock()
	p.up = true
	p.mu.Unlock()
}

func TestNetworkCutDuringTransferResumes(t *testing.T) {
	base := baseDir(t)
	a, b := newDaemon(t, base, "alpha"), newDaemon(t, base, "beta")
	px := newProxy(t, b.addr)
	pairUp(t, a, b, px.ln.Addr().String(), false)
	size := bigSize() / 2
	want := writeRandom(t, filepath.Join(a.folder, "cut.bin"), size, 2)
	a.mustCtl("rescan", "f")
	waitPartial(t, b.folder, "cut.bin", size)
	px.cut()
	time.Sleep(3 * time.Second)
	received, before := tmpBytes(b.folder), px.passed.Load()
	px.restore()
	waitFor(t, "file after reconnection", 20*time.Minute, func() bool {
		st, err := os.Stat(filepath.Join(b.folder, "cut.bin"))
		return err == nil && st.Size() == size
	})
	if got := hashFile(filepath.Join(b.folder, "cut.bin")); got != want {
		t.Fatal("corrupted after network cut")
	}
	checkResumed(t, px.passed.Load()-before, size, received)
}

func TestRefusals(t *testing.T) {
	base := baseDir(t)
	a, b := newDaemon(t, base, "alpha"), newDaemon(t, base, "beta")
	// b knows a, a does not know b: a must refuse and say so.
	b.mustCtl("device", "add", a.id, "--addr", a.addr)
	waitFor(t, "rejection event", 30*time.Second, func() bool {
		out, _ := a.ctl("--json", "events")
		return strings.Contains(out, `"device-rejected"`) && strings.Contains(out, b.id)
	})
	var ds []struct{ Connected bool }
	b.ctlJSON(&ds, "devices")
	if len(ds) != 1 || ds[0].Connected {
		t.Fatal("beta must not be connected")
	}
	// A classical-only TLS client is refused (transport tests cover the
	// details; this checks the daemon's listener uses the same config).
	out, err := exec.Command("openssl", "s_client", "-connect", a.addr, "-groups", "X25519", "-tls1_3", "-brief").CombinedOutput()
	if err == nil && !bytes.Contains(out, []byte("alert")) && bytes.Contains(out, []byte("CONNECTION ESTABLISHED")) {
		t.Fatalf("classical handshake accepted:\n%s", out)
	}
}
