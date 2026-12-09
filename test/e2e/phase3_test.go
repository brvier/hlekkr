package e2e

// Phase 3 acceptance (SPEC.md §12): a device outside the LAN syncs through
// the hub; a port scan and an arbitrary TLS client learn nothing, not even
// the handshake without the hub's ID (docs/CRYPTO.md §2).

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/BurntSushi/toml"

	"hlekkr/core/brand"
	"hlekkr/core/identity"
)

var (
	arm64Once sync.Once
	arm64Bin  string
)

// arm64Daemon builds the linux/arm64 daemon (the hub's target, SPEC.md §6)
// when this machine runs arm64 binaries through qemu-user; "" otherwise.
func arm64Daemon(t *testing.T) string {
	arm64Once.Do(func() {
		if runtime.GOARCH == "arm64" {
			return
		}
		if _, err := os.Stat("/proc/sys/fs/binfmt_misc/qemu-aarch64"); err != nil {
			return
		}
		dir := filepath.Join(binDir, "linux-arm64")
		cmd := exec.Command("go", "build", "-o", dir+"/", "hlekkr/cmd/hlekkrd")
		cmd.Env = append(os.Environ(), "GOOS=linux", "GOARCH=arm64", "CGO_ENABLED=0")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Logf("arm64 build failed, the hub runs natively: %v\n%s", err, out)
			return
		}
		arm64Bin = filepath.Join(dir, "hlekkrd")
	})
	return arm64Bin
}

// newDaemonWith starts a daemon with a given configuration file.
func newDaemonWith(t *testing.T, base, name, config, bin string, args ...string) *daemon {
	t.Helper()
	d := &daemon{t: t, name: name, dir: filepath.Join(base, name), args: args, bin: bin}
	d.folder = filepath.Join(d.dir, "sync")
	os.MkdirAll(d.dir, 0o700)
	if err := os.WriteFile(filepath.Join(d.dir, "config.toml"), []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	d.start()
	t.Cleanup(d.stop)
	var out struct{ ID string }
	d.ctlJSON(&out, "id")
	d.id = out.ID
	return d
}

func hubConfig(name, port, public string, extra string) string {
	return fmt.Sprintf("[device]\nname = %q\nlisten = [\":%s\"]\nhub = true\npublic_address = %q\nlocal_discovery = false\n%s\n[options]\nrescan_interval = \"10m\"\n",
		name, port, public, extra)
}

// phoneConfig: a device that never listens and finds nobody on the LAN.
func phoneConfig(name string) string {
	return fmt.Sprintf("[device]\nname = %q\nlisten = []\nlocal_discovery = false\n\n[options]\nrescan_interval = \"10m\"\n", name)
}

func editConfig(t *testing.T, d *daemon, edit func(map[string]any)) {
	t.Helper()
	p := filepath.Join(d.dir, "config.toml")
	cfg := map[string]any{}
	if _, err := toml.DecodeFile(p, &cfg); err != nil {
		t.Fatal(err)
	}
	edit(cfg)
	f, err := os.Create(p)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := toml.NewEncoder(f).Encode(cfg); err != nil {
		t.Fatal(err)
	}
}

func portOf(t *testing.T) string {
	_, port, _ := net.SplitHostPort(freePort(t))
	return port
}

// TestHubRelay: two devices that do not listen (phones) are paired with
// the hub at home, then leave: the hub's LAN addresses no longer answer.
// They reach it through its public address only and sync through it,
// without ever connecting to each other.
func TestHubRelay(t *testing.T) {
	base := baseDir(t)
	port := portOf(t)
	public := "localhost:" + port
	bin := arm64Daemon(t)
	if bin != "" {
		t.Log("the hub runs the linux/arm64 build, emulated by qemu-user")
	}
	h := newDaemonWith(t, base, "pivot", hubConfig("pivot", port, public, ""), bin, "-hub-check-interval", "2s")
	if bin != "" {
		if out, err := exec.Command("file", "-L", bin).CombinedOutput(); err == nil && !strings.Contains(string(out), "aarch64") {
			t.Fatalf("hub executable: %s", out)
		}
	}
	a := newDaemonWith(t, base, "telephone", phoneConfig("telephone"), "")
	b := newDaemonWith(t, base, "portable", phoneConfig("portable"), "")
	os.MkdirAll(h.folder, 0o755)
	os.WriteFile(filepath.Join(h.folder, "depuis-le-pivot.txt"), []byte("pivot"), 0o644)
	h.mustCtl("folder", "add", "f", h.folder)

	for _, c := range []*daemon{a, b} {
		var offer offerJSON
		h.ctlJSON(&offer, "pair", "--folder", "f")
		if !strings.Contains(offer.Payload, "hub=") {
			t.Fatalf("payload without the hub address: %s", offer.Payload)
		}
		c.mustCtl("pair", offer.Payload)
		waitFor(t, c.name+" offered folder f", 60*time.Second, func() bool {
			for _, o := range c.status().Offered {
				if o.ID == "f" {
					return true
				}
			}
			return false
		})
		c.mustCtl("folder", "add", "f", c.folder)
		waitSame(t, h, c, 120*time.Second)
	}

	// The devices leave home: the hub's LAN addresses stop answering
	// (an unreachable private address stands for them).
	away := "[fd00:dead::1]:" + port
	for _, c := range []*daemon{a, b} {
		waitFor(t, c.name+" keeping the hub's public address", 30*time.Second, func() bool {
			s, _ := os.ReadFile(filepath.Join(c.dir, "state", "state.json"))
			return strings.Contains(string(s), public)
		})
		c.stop()
		editConfig(t, c, func(cfg map[string]any) {
			for _, p := range cfg["peers"].([]map[string]any) {
				if p["id"] == h.id {
					p["addresses"] = []string{away}
					if p["hub"] != true {
						t.Fatalf("%s does not know that the hub is one: %v", c.name, p)
					}
				}
			}
		})
		c.start()
	}
	for _, c := range []*daemon{a, b} {
		waitFor(t, c.name+" connected through the public address", 60*time.Second, func() bool {
			d, ok := c.device(h.id)
			return ok && d.Connected
		})
		var ds []struct {
			ID, Address string
			Connected   bool
		}
		c.ctlJSON(&ds, "devices")
		for _, d := range ds {
			if d.ID == h.id && strings.Contains(d.Address, "fd00") {
				t.Fatalf("%s connected through %s", c.name, d.Address)
			}
		}
	}

	os.WriteFile(filepath.Join(a.folder, "photo.jpg"), []byte("prise en 4G"), 0o644)
	a.mustCtl("rescan", "f")
	waitSame(t, a, b, 120*time.Second)
	os.WriteFile(filepath.Join(b.folder, "notes.txt"), []byte("réponse"), 0o644)
	b.mustCtl("rescan", "f")
	waitSame(t, b, a, 120*time.Second)
	waitSame(t, a, h, 60*time.Second)

	// The two devices know each other (announced by the hub) and never met.
	for _, p := range [][2]*daemon{{a, b}, {b, a}} {
		d, ok := p[0].device(p[1].id)
		if !ok || d.Connected {
			t.Fatalf("%s sees %s: known %v, connected %v", p[0].name, p[1].name, ok, d.Connected)
		}
	}
	// The hub found itself at its public address.
	if out := h.mustCtl("status"); !strings.Contains(out, "auto-test : réussi") {
		t.Fatalf("hub status:\n%s", out)
	}
	if p, bad := h.problem("hub-unreachable", ""); bad {
		t.Fatalf("hub-unreachable: %+v", p)
	}
}

// TestHubProblems: a public address that leads nowhere and a failing
// dynamic DNS command are reported; both clear once fixed.
func TestHubProblems(t *testing.T) {
	base := baseDir(t)
	port, closed := portOf(t), portOf(t)
	ddns := "ddns_command = \"echo 'zone refusée' >&2; exit 1\"\nddns_interval = \"1s\"\n"
	h := newDaemonWith(t, base, "pivot", hubConfig("pivot", port, "localhost:"+closed, ddns), "", "-hub-check-interval", "1s")
	p := waitProblem(t, h, "hub-unreachable", "", "pivot injoignable à son adresse publique")
	if !strings.Contains(p.Message, closed) {
		t.Fatalf("message does not name the address: %+v", p)
	}
	p = waitProblem(t, h, "ddns-failed", "", "mise à jour du DNS dynamique en échec")
	if !strings.Contains(p.Message, "zone refusée") {
		t.Fatalf("message lacks the command's output: %+v", p)
	}
	if out := h.mustCtl("status"); !strings.Contains(out, "auto-test : échec") || !strings.Contains(out, "DNS dynamique : échec") {
		t.Fatalf("status:\n%s", out)
	}

	h.stop()
	mark := filepath.Join(h.dir, "ddns-ran")
	editConfig(t, h, func(cfg map[string]any) {
		dev := cfg["device"].(map[string]any)
		dev["public_address"] = "localhost:" + port
		dev["ddns_command"] = "date >> " + mark
	})
	h.start()
	waitFor(t, "a dynamic DNS run", 30*time.Second, func() bool { _, err := os.Stat(mark); return err == nil })
	waitFor(t, "a passed self-test", 60*time.Second, func() bool {
		return strings.Contains(h.mustCtl("status"), "auto-test : réussi")
	})
	waitNoProblem(t, h, "hub-unreachable", "")
	waitNoProblem(t, h, "ddns-failed", "")
}

// TestHubProblemsSeenElsewhere: the problems of a hub, which has no screen,
// show on the devices connected to it, in the status and as a desktop
// notification naming the hub (docs/DECISIONS.md D38).
func TestHubProblemsSeenElsewhere(t *testing.T) {
	base := baseDir(t)
	port, closed := portOf(t), portOf(t)
	h := newDaemonWith(t, base, "pivot", hubConfig("pivot", port, "localhost:"+closed, ""), "", "-hub-check-interval", "1s")
	laptop := newDaemon(t, base, "laptop")
	waitFor(t, "hub-unreachable on the hub", 60*time.Second, func() bool { _, ok := h.problem("hub-unreachable", ""); return ok })

	laptop.mustCtl("device", "add", h.id, "--name", "pivot", "--addr", "127.0.0.1:"+port)
	h.mustCtl("device", "add", laptop.id, "--name", "laptop")
	waitConnected(t, laptop, h)
	label := "pivot injoignable à son adresse publique"
	var p problemJSON
	waitFor(t, "the hub's problem on the laptop", 30*time.Second, func() bool {
		for _, q := range laptop.status().Problems {
			if q.Kind == "hub-unreachable" && q.Source == h.id {
				p = q
				return true
			}
		}
		return false
	})
	if p.SourceName != "pivot" || p.Level != "warning" || !strings.Contains(p.Message, closed) {
		t.Fatalf("problem on the laptop: %+v", p)
	}
	if out := laptop.mustCtl("status"); !strings.Contains(out, "(pivot) "+label) || !strings.Contains(out, "signalé par pivot") {
		t.Fatalf("laptop status:\n%s", out)
	}
	waitFor(t, "a notification on the laptop", 30*time.Second, func() bool {
		return strings.Contains(laptop.notifications(), label+" (pivot)")
	})
	// Only notices are dismissed from afar: this one is a state, which stays.
	if out := laptop.mustCtl("dismiss", "hub-unreachable", "--source", "pivot"); !strings.Contains(out, "0 avertissement") {
		t.Fatalf("dismiss: %s", out)
	}
	t.Logf("laptop status:\n%s", laptop.mustCtl("status"))

	// Fixed on the hub, gone on the laptop.
	h.stop()
	editConfig(t, h, func(cfg map[string]any) {
		cfg["device"].(map[string]any)["public_address"] = "localhost:" + port
	})
	h.start()
	waitFor(t, "the hub's problem gone on the laptop", 90*time.Second, func() bool {
		for _, q := range laptop.status().Problems {
			if q.Source == h.id {
				return false
			}
		}
		return true
	})
}

func selfSigned(t *testing.T, cn string) tls.Certificate {
	t.Helper()
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: cn},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, pub, priv)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: priv}
}

// dialPreamble is what a device dialing id sends before TLS, computed here
// from docs/CRYPTO.md §2 rather than taken from core/transport.
func dialPreamble(t *testing.T, id string) []byte {
	t.Helper()
	dev, err := identity.ParseDeviceID(id)
	if err != nil {
		t.Fatal(err)
	}
	nonce := make([]byte, 16)
	rand.Read(nonce)
	msg := append([]byte(brand.PreambleLabel), 0)
	msg = append(msg, "dial"...)
	msg = append(msg, 0)
	msg = append(msg, dev[:]...)
	msg = append(msg, nonce...)
	sum := sha256.Sum256(msg)
	return append(nonce, sum[:16]...)
}

// preambled dials addr from src and exchanges the preamble with device id.
func preambled(t *testing.T, src, addr, id string) net.Conn {
	t.Helper()
	raw, err := from(src).Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	raw.SetDeadline(time.Now().Add(10 * time.Second))
	raw.Write(dialPreamble(t, id))
	if _, err := io.ReadFull(raw, make([]byte, 32)); err != nil {
		t.Fatalf("no answer to a valid preamble: %v", err)
	}
	raw.SetDeadline(time.Time{})
	return raw
}

// from dials addr from a given loopback source, so that each probe has
// its own credit with the hub's limiter.
func from(src string) *net.Dialer {
	return &net.Dialer{Timeout: 5 * time.Second, LocalAddr: &net.TCPAddr{IP: net.ParseIP(src)}}
}

// readAll reads until the server closes or the deadline.
func readAll(c net.Conn, d time.Duration) ([]byte, error, time.Duration) {
	start := time.Now()
	c.SetReadDeadline(start.Add(d))
	b, err := io.ReadAll(c)
	return b, err, time.Since(start)
}

// TestHubExposure: what an arbitrary client of the public port obtains.
func TestHubExposure(t *testing.T) {
	base := baseDir(t)
	// The scanners below come from several addresses, as from several
	// machines. Linux answers on all of 127.0.0.0/8; macOS on 127.0.0.1
	// alone until lo0 is given the others (e2e.yml does).
	if ln, err := net.Listen("tcp", "127.0.0.2:0"); err != nil {
		t.Skipf("no second loopback address: %v", err)
	} else {
		ln.Close()
	}
	port := portOf(t)
	h := newDaemonWith(t, base, "pivot", hubConfig("pivot", port, "localhost:"+port, ""), "")
	addr := "127.0.0.1:" + port
	name := strings.ToLower(brand.Name)

	// Both address families answer.
	if c, err := net.DialTimeout("tcp", "[::1]:"+port, 5*time.Second); err != nil {
		t.Fatalf("IPv6: %v", err)
	} else {
		c.Close()
	}

	// A TLS client with the right group and some certificate does not know
	// the hub's ID, hence its preamble (docs/CRYPTO.md §2): it gets not a
	// byte, not even the handshake.
	cfg := &tls.Config{InsecureSkipVerify: true, MinVersion: tls.VersionTLS13,
		CurvePreferences: []tls.CurveID{tls.X25519MLKEM768}, Certificates: []tls.Certificate{selfSigned(t, "scanner")}}
	if c, err := tls.DialWithDialer(from("127.0.0.2"), "tcp", addr, cfg); err == nil {
		c.Close()
		t.Fatal("handshake without the preamble")
	} else {
		t.Logf("TLS client without the preamble: %v", err)
	}

	// One that knows the ID completes the handshake, then gets nothing and
	// is dropped.
	c := tls.Client(preambled(t, "127.0.0.6", addr, h.id), cfg)
	if err := c.Handshake(); err != nil {
		t.Fatalf("handshake: %v", err)
	}
	cert := c.ConnectionState().PeerCertificates[0]
	if cert.Subject.String() != "" || cert.Issuer.String() != "" || len(cert.DNSNames) != 0 ||
		strings.Contains(strings.ToLower(string(cert.Raw)), name) {
		t.Fatalf("certificate says something: subject %q issuer %q names %v", cert.Subject, cert.Issuer, cert.DNSNames)
	}
	got, _, took := readAll(c, 30*time.Second)
	c.Close()
	if len(got) != 0 || took > 15*time.Second {
		t.Fatalf("after the handshake: %d bytes, closed after %s", len(got), took)
	}
	t.Logf("TLS client with a certificate: certificate without names, %d bytes, dropped after %s", len(got), took.Round(time.Second))

	// Even with the preamble, without a client certificate or without the
	// hybrid group, the handshake fails.
	cfg2 := &tls.Config{InsecureSkipVerify: true, MinVersion: tls.VersionTLS13, CurvePreferences: []tls.CurveID{tls.X25519MLKEM768}}
	if c := tls.Client(preambled(t, "127.0.0.3", addr, h.id), cfg2); c.Handshake() == nil {
		got, err, _ := readAll(c, 15*time.Second)
		c.Close()
		if len(got) != 0 || err == nil || errors.Is(err, os.ErrDeadlineExceeded) {
			t.Fatalf("without a client certificate: %d bytes, %v", len(got), err)
		}
		t.Logf("TLS client without a certificate: refused on first read (%v)", err)
	}
	cfg3 := &tls.Config{InsecureSkipVerify: true, MinVersion: tls.VersionTLS13,
		CurvePreferences: []tls.CurveID{tls.X25519}, Certificates: []tls.Certificate{selfSigned(t, "scanner")}}
	if c := tls.Client(preambled(t, "127.0.0.4", addr, h.id), cfg3); c.Handshake() == nil {
		c.Close()
		t.Fatal("handshake without the post-quantum group")
	} else {
		t.Logf("TLS client without X25519MLKEM768: %v", c.Handshake())
	}

	// Something else than TLS gets nothing either.
	raw, err := from("127.0.0.5").Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	raw.Write([]byte("GET / HTTP/1.1\r\nHost: x\r\n\r\n"))
	got, _, _ = readAll(raw, 15*time.Second)
	raw.Close()
	if len(got) != 0 {
		t.Fatalf("answer to HTTP: %q", got)
	}
	t.Logf("HTTP request: %d bytes back (%x)", len(got), got)

	// A port scan with service detection.
	if nmap, err := exec.LookPath("nmap"); err == nil {
		out, err := exec.Command(nmap, "-Pn", "-sV", "--version-all", "-p", port, "127.0.0.1").CombinedOutput()
		if err != nil {
			t.Fatalf("nmap: %v\n%s", err, out)
		}
		if strings.Contains(strings.ToLower(string(out)), name) {
			t.Fatalf("nmap identified the software:\n%s", out)
		}
		for _, l := range strings.Split(string(out), "\n") {
			if strings.HasPrefix(l, port+"/tcp") {
				t.Logf("nmap -sV: %s", l)
			}
		}
	}

	// Beyond its credit, a source gets its connections closed at once.
	var held []net.Conn
	refused := 0
	for range 14 {
		c, err := from("127.0.0.9").Dial("tcp", addr)
		if err != nil {
			t.Fatal(err)
		}
		c.SetReadDeadline(time.Now().Add(300 * time.Millisecond))
		n, err := c.Read(make([]byte, 1))
		if n == 0 && errors.Is(err, io.EOF) {
			refused++
			c.Close()
			continue
		}
		held = append(held, c)
	}
	for _, c := range held {
		c.Close()
	}
	if refused == 0 {
		t.Fatal("no connection refused")
	}
	var st struct{ RefusedConnections int }
	h.ctlJSON(&st, "status")
	if st.RefusedConnections < refused {
		t.Fatalf("refused %d, counted %d", refused, st.RefusedConnections)
	}
	t.Logf("14 connections from one address: %d closed before the handshake", refused)
}
