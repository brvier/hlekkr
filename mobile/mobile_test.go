package mobile

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"hlekkr/core/config"
)

type memStore struct {
	mu sync.Mutex
	m  map[string][]byte
}

func (s *memStore) Load(name string) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.m[name], nil
}

func (s *memStore) Save(name string, data []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(data) == 0 {
		delete(s.m, name)
		return nil
	}
	s.m[name] = append([]byte(nil), data...)
	return nil
}

type events struct {
	mu   sync.Mutex
	seen []string
}

func (e *events) OnEvent(j string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.seen = append(e.seen, j)
}

func (e *events) has(typ string) bool { return e.count(typ) > 0 }

func (e *events) count(typ string) int {
	e.mu.Lock()
	defer e.mu.Unlock()
	n := 0
	for _, j := range e.seen {
		if strings.Contains(j, `"type":"`+typ+`"`) {
			n++
		}
	}
	return n
}

// start runs a core listening on a free port (the default one would
// collide between tests).
func start(t *testing.T, name, listen string, ev EventListener) (*Core, string) {
	t.Helper()
	dir := t.TempDir()
	return startIn(t, dir, name, listen, nil, ev), dir
}

// secretsOf keeps the secrets of the devices of the tests, by directory.
var secretsOf sync.Map

// startIn is start in a given directory, with the access to the storage. A
// second call there starts the same device again.
func startIn(t *testing.T, dir, name, listen string, access StorageAccess, ev EventListener) *Core {
	t.Helper()
	file := filepath.Join(dir, "config", "config.toml")
	if _, err := os.Stat(file); err != nil {
		off := false
		cfg := &config.Config{Device: config.Device{Name: name, Listen: []string{listen}, LocalDiscovery: &off}}
		if err := cfg.Save(file); err != nil {
			t.Fatal(err)
		}
	}
	store, _ := secretsOf.LoadOrStore(dir, &memStore{m: map[string][]byte{}})
	c, err := Start(filepath.Join(dir, "config"), filepath.Join(dir, "state"), name, store.(*memStore), access, ev)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Stop)
	return c
}

func call(t *testing.T, c *Core, method, path string, body any, out any) {
	t.Helper()
	var b []byte
	if body != nil {
		b, _ = json.Marshal(body)
	}
	resp, err := c.Call(method, path, string(b))
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	if out != nil {
		if err := json.Unmarshal([]byte(resp), out); err != nil {
			t.Fatalf("%s %s: %v in %s", method, path, err, resp)
		}
	}
}

// TestCore: the app's view of the core: the local API's JSON contract, its
// errors, the event listener, the network report and a background
// synchronization that sends a photo and counts its copy.
func TestCore(t *testing.T) {
	ev := &events{}
	// The phone listens on every interface, as on Android: its pairing
	// codes advertise the addresses the app reports.
	phone, dir := start(t, "phone", ":0", ev)
	desktop, ddir := start(t, "desktop", "127.0.0.1:0", nil)

	var st struct {
		DeviceID, Name string
		Listen         []string
	}
	call(t, phone, "GET", "/status", nil, &st)
	var dst struct {
		DeviceID string
		Listen   []string
	}
	call(t, desktop, "GET", "/status", nil, &dst)
	if st.Name != "phone" || st.DeviceID == "" {
		t.Fatalf("status %+v", st)
	}
	if _, err := phone.Call("GET", "/folders/nope", ""); err == nil || !strings.Contains(err.Error(), "nope") {
		t.Fatalf("unknown folder: %v", err)
	}
	if _, err := phone.Call("GET", "/events?follow=1", ""); err == nil {
		t.Fatal("following events through Call")
	}

	// The phone reports Wi-Fi and its address: a pairing code carries it.
	onNetwork(t, phone, "unmetered", "192.168.1.23", "::1")
	var offer struct{ Payload string }
	call(t, phone, "POST", "/pairing", map[string]any{"kind": "pair"}, &offer)
	if !strings.Contains(offer.Payload, "192.168.1.23") || strings.Contains(offer.Payload, "%3A%3A1") {
		t.Fatalf("pairing payload %s", offer.Payload)
	}
	call(t, phone, "DELETE", "/pairing", nil, nil)
	if err := phone.SetNetworks(`{"networks": [{"default": true, "internet": true, "addresses": ["not an address"]}]}`); err == nil {
		t.Fatal("invalid address accepted")
	}

	// The desktop is found on the local network, as NsdManager would.
	call(t, phone, "POST", "/devices", map[string]any{"id": dst.DeviceID, "name": "desktop"}, nil)
	call(t, desktop, "POST", "/devices", map[string]any{"id": st.DeviceID, "name": "phone"}, nil)
	host, port := splitPort(t, dst.Listen[0])
	if err := phone.DeviceFound(dst.DeviceID, host, port); err != nil {
		t.Fatal(err)
	}
	if err := phone.DeviceFound("not-an-id", host, port); err == nil {
		t.Fatal("invalid device ID accepted")
	}

	camera := filepath.Join(dir, "DCIM", "Camera")
	call(t, phone, "POST", "/folders", map[string]any{"id": "camera", "path": camera, "type": "sendonly",
		"network": "wifi-only", "devices": []string{dst.DeviceID}}, nil)
	call(t, desktop, "POST", "/folders", map[string]any{"id": "camera", "path": filepath.Join(ddir, "photos"),
		"type": "receiveonly", "devices": []string{st.DeviceID}}, nil)
	os.WriteFile(filepath.Join(camera, "IMG_0001.jpg"), []byte("a photo"), 0o644)

	res := syncNow(t, phone)
	if !res.Done || res.Connected != 1 {
		t.Fatalf("sync %+v", res)
	}
	if b, err := os.ReadFile(filepath.Join(ddir, "photos", "IMG_0001.jpg")); err != nil || string(b) != "a photo" {
		t.Fatalf("photo on the desktop: %q %v", b, err)
	}
	var page struct {
		Files []struct {
			Name    string
			Trusted []string
		}
	}
	call(t, phone, "GET", "/folders/camera/files", nil, &page)
	if len(page.Files) != 1 || len(page.Files[0].Trusted) != 1 {
		t.Fatalf("copies %+v", page)
	}

	// On mobile data the Wi-Fi only folder waits: the synchronization ends
	// at once.
	onNetwork(t, phone, "metered")
	os.WriteFile(filepath.Join(camera, "IMG_0002.jpg"), []byte("another photo"), 0o644)
	t0 := time.Now()
	res = syncNow(t, phone)
	if !res.Done || time.Since(t0) > 20*time.Second {
		t.Fatalf("sync on mobile data %+v after %s", res, time.Since(t0))
	}
	if _, err := os.Stat(filepath.Join(ddir, "photos", "IMG_0002.jpg")); err == nil {
		t.Fatal("photo sent on mobile data")
	}
	var f struct{ WaitingNetwork bool }
	call(t, phone, "GET", "/folders/camera", nil, &f)
	if !f.WaitingNetwork {
		t.Fatal("folder not waiting for Wi-Fi")
	}
	if !ev.has("network-changed") || !ev.has("folder-added") {
		t.Fatalf("events: %v", ev.seen)
	}
}

func splitPort(t *testing.T, addr string) (string, int) {
	t.Helper()
	i := strings.LastIndex(addr, ":")
	port, err := strconv.Atoi(addr[i+1:])
	if err != nil {
		t.Fatal(err)
	}
	return addr[:i], port
}

// TestSyncOnceEndsWithoutProgress: a device that never takes a file (its
// folder is paused) does not keep a background synchronization running
// until its timeout; while the file is due, the app sees a transfer.
func TestSyncOnceEndsWithoutProgress(t *testing.T) {
	oldGrace, oldIdle := connectGrace, idleExit
	connectGrace, idleExit = 2*time.Second, 3*time.Second
	t.Cleanup(func() { connectGrace, idleExit = oldGrace, oldIdle })
	phone, dir := start(t, "phone", ":0", nil)
	desktop, ddir := start(t, "desktop", "127.0.0.1:0", nil)
	var st, dst struct {
		DeviceID string
		Listen   []string
	}
	call(t, phone, "GET", "/status", nil, &st)
	call(t, desktop, "GET", "/status", nil, &dst)
	call(t, phone, "POST", "/devices", map[string]any{"id": dst.DeviceID, "name": "desktop", "addresses": dst.Listen}, nil)
	call(t, desktop, "POST", "/devices", map[string]any{"id": st.DeviceID, "name": "phone"}, nil)
	docs := filepath.Join(dir, "docs")
	call(t, phone, "POST", "/folders", map[string]any{"id": "docs", "path": docs, "devices": []string{dst.DeviceID}}, nil)
	call(t, desktop, "POST", "/folders", map[string]any{"id": "docs", "path": filepath.Join(ddir, "docs"),
		"devices": []string{st.DeviceID}}, nil)
	call(t, desktop, "POST", "/folders/docs/pause", nil, nil)
	os.WriteFile(filepath.Join(docs, "note.txt"), []byte("never taken"), 0o644)

	run := phone.NewSync()
	var seen sync.WaitGroup
	stop := make(chan struct{})
	var transfer atomic.Bool
	seen.Go(func() {
		for {
			select {
			case <-stop:
				return
			case <-time.After(100 * time.Millisecond):
				if run.Transferring() {
					transfer.Store(true)
				}
			}
		}
	})
	t0 := time.Now()
	res := runSync(t, run)
	close(stop)
	seen.Wait()
	if res.Done || !strings.HasPrefix(res.Reason, "no progress") || time.Since(t0) > 20*time.Second {
		t.Fatalf("sync %+v after %s", res, time.Since(t0))
	}
	if !transfer.Load() || run.Transferring() {
		t.Fatalf("transfer seen %v, after the run %v", transfer.Load(), run.Transferring())
	}
}

// TestMobileSettings: the mobile data cap and a folder's size limit through
// the API, the policy left unchanged.
func TestMobileSettings(t *testing.T) {
	phone, dir := start(t, "phone", ":0", nil)
	onNetwork(t, phone, "metered")
	var md struct {
		Cap  int64
		Used int64
	}
	call(t, phone, "POST", "/mobile-data", map[string]any{"cap": 1 << 30}, &md)
	if md.Cap != 1<<30 {
		t.Fatalf("cap %+v", md)
	}
	call(t, phone, "POST", "/folders", map[string]any{"id": "docs", "path": filepath.Join(dir, "docs"),
		"network": "wifi-only", "mobileMaxFileSize": 1 << 20}, nil)
	call(t, phone, "POST", "/folders/docs/network", map[string]any{"mobileMaxFileSize": 5 << 20}, nil)
	var f struct {
		Network           string
		MobileMaxFileSize int64
	}
	call(t, phone, "GET", "/folders/docs", nil, &f)
	if f.Network != "wifi-only" || f.MobileMaxFileSize != 5<<20 {
		t.Fatalf("folder %+v", f)
	}
	var s struct {
		MobileData struct{ Cap int64 }
	}
	call(t, phone, "GET", "/status", nil, &s)
	if s.MobileData.Cap != 1<<30 {
		t.Fatalf("status %+v", s)
	}
	var conflicts []any
	call(t, phone, "GET", "/folders/docs/conflicts", nil, &conflicts)
	if conflicts == nil || len(conflicts) != 0 {
		t.Fatalf("conflicts %v", conflicts)
	}
}
