package mobile

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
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

func (e *events) has(typ string) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, j := range e.seen {
		if strings.Contains(j, `"type":"`+typ+`"`) {
			return true
		}
	}
	return false
}

// start runs a core listening on a free port (the default one would
// collide between tests).
func start(t *testing.T, name, listen string, ev EventListener) (*Core, string) {
	t.Helper()
	dir := t.TempDir()
	off := false
	cfg := &config.Config{Device: config.Device{Name: name, Listen: []string{listen}, LocalDiscovery: &off}}
	if err := cfg.Save(filepath.Join(dir, "config", "config.toml")); err != nil {
		t.Fatal(err)
	}
	c, err := Start(filepath.Join(dir, "config"), filepath.Join(dir, "state"), name, &memStore{m: map[string][]byte{}}, ev)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Stop)
	return c, dir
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
	if err := phone.SetNetwork("unmetered", `["192.168.1.23","::1"]`); err != nil {
		t.Fatal(err)
	}
	var offer struct{ Payload string }
	call(t, phone, "POST", "/pairing", map[string]any{"kind": "pair"}, &offer)
	if !strings.Contains(offer.Payload, "192.168.1.23") || strings.Contains(offer.Payload, "%3A%3A1") {
		t.Fatalf("pairing payload %s", offer.Payload)
	}
	call(t, phone, "DELETE", "/pairing", nil, nil)
	if err := phone.SetNetwork("unmetered", `["not an address"]`); err == nil {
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

	var res syncResult
	json.Unmarshal([]byte(phone.SyncOnce(60)), &res)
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

	// On mobile data the Wi-Fi only folder waits: SyncOnce ends at once.
	if err := phone.SetNetwork("metered", ""); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(camera, "IMG_0002.jpg"), []byte("another photo"), 0o644)
	t0 := time.Now()
	json.Unmarshal([]byte(phone.SyncOnce(60)), &res)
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
