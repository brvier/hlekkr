// Package mobile binds the core for the Android app with gomobile
// (SPEC.md §10): the local API's JSON contract through Call, the event
// stream through a listener. There is no second API: the app calls the same
// routes as hlekkrctl (docs/API.md).
package mobile

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"hlekkr/core/api"
	"hlekkr/core/brand"
	"hlekkr/core/config"
	"hlekkr/core/engine"
	"hlekkr/core/identity"
	"hlekkr/core/node"
)

// SecretStore keeps the device's secrets (identity, folder keys); the app
// backs it with the Android Keystore. Load returns nil or an empty array
// when the secret does not exist; saving an empty array deletes it.
type SecretStore interface {
	Load(name string) ([]byte, error)
	Save(name string, data []byte) error
}

// EventListener receives every event as one JSON object (docs/API.md).
type EventListener interface {
	OnEvent(json string)
}

type secrets struct{ s SecretStore }

func (s secrets) Load(name string) ([]byte, error) {
	b, err := s.s.Load(name)
	if err != nil {
		return nil, err
	}
	if len(b) == 0 {
		return nil, identity.ErrNotFound
	}
	return b, nil
}

func (s secrets) Save(name string, data []byte) error { return s.s.Save(name, data) }

// Core is the running device.
type Core struct {
	n        *node.Node
	h        http.Handler
	cancel   func()
	wg       sync.WaitGroup
	transfer atomic.Bool // set by SyncOnce
}

// Version returns the core's version.
func Version() string { return brand.Version }

// Brand returns the names the app shows and uses, from core/brand (the only
// place the project's name is written): {"name", "displayName",
// "urlScheme", "mdnsService", "port", "cli"}.
func Brand() string {
	b, _ := json.Marshal(map[string]any{
		"name": brand.Name, "displayName": brand.DisplayName, "urlScheme": brand.URLScheme,
		"mdnsService": brand.MDNSService, "port": brand.DefaultPort, "cli": brand.CLIName,
	})
	return string(b)
}

// Start opens the device whose configuration lives in configDir and state
// in stateDir, creating it on first use with the given name. A phone does
// not browse with Go's local discovery (the app uses NsdManager and reports
// what it finds with DeviceFound), but announces itself, so that a computer
// behind a firewall dials it (node.Options.Announce).
func Start(configDir, stateDir, name string, store SecretStore, events EventListener) (*Core, error) {
	if store == nil {
		return nil, errors.New("a secret store is required")
	}
	paths := config.Paths{ConfigFile: filepath.Join(configDir, "config.toml"), StateDir: stateDir}
	if _, err := os.Stat(paths.ConfigFile); errors.Is(err, os.ErrNotExist) {
		if err := os.MkdirAll(configDir, 0o700); err != nil {
			return nil, err
		}
		off := false
		c := &config.Config{Device: config.Device{Name: name, LocalDiscovery: &off}}
		c.Defaults()
		if err := c.Save(paths.ConfigFile); err != nil {
			return nil, err
		}
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))
	n, err := node.New(node.Options{Paths: paths, Log: log, Secrets: secrets{store}, Announce: true})
	if err != nil {
		return nil, err
	}
	if err := n.Start(context.Background()); err != nil {
		return nil, err
	}
	c := &Core{n: n, h: api.Handler(n)}
	_, ch, cancel := n.Events().Subscribe(1 << 62) // no replay
	c.cancel = cancel
	if events != nil {
		c.wg.Add(1)
		go func() {
			defer c.wg.Done()
			for e := range ch {
				if b, err := json.Marshal(e); err == nil {
					events.OnEvent(string(b))
				}
			}
		}()
	}
	return c, nil
}

// Stop ends every activity.
func (c *Core) Stop() {
	c.n.Stop()
	c.cancel()
	c.wg.Wait()
}

// Call performs a local API request (docs/API.md) and returns the JSON
// response; an error carries the API's error message. GET /events with
// follow is not available here: use the listener.
func (c *Core) Call(method, path, body string) (string, error) {
	if strings.HasPrefix(path, "/events") && strings.Contains(path, "follow") {
		return "", errors.New("follow events with the listener")
	}
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	rec := httptest.NewRecorder()
	c.h.ServeHTTP(rec, req)
	if rec.Code >= 400 {
		var e api.Error
		if json.Unmarshal(rec.Body.Bytes(), &e) == nil && e.Error != "" {
			return "", errors.New(e.Error)
		}
		return "", errors.New(http.StatusText(rec.Code))
	}
	return rec.Body.String(), nil
}

// SetNetwork reports the current network (unmetered, metered, none) and
// this device's addresses on it, as a JSON array of IP strings.
func (c *Core) SetNetwork(kind, addressesJSON string) error {
	var addrs []string
	if addressesJSON != "" {
		if err := json.Unmarshal([]byte(addressesJSON), &addrs); err != nil {
			return err
		}
	}
	return c.n.SetNetwork(kind, addrs)
}

// DeviceFound reports a device announced on the local network.
func (c *Core) DeviceFound(id, host string, port int) error { return c.n.DeviceFound(id, host, port) }

// SyncOnce is a background synchronization (WorkManager): it dials every
// device, rescans every folder, and waits until what can be exchanged with
// the devices reached is settled, until nothing moves for idleExit, or
// until the timeout. It returns {"done", "reason", "connected", "seconds"}.
// While it runs, Transferring tells whether files are moving.
func (c *Core) SyncOnce(timeoutSeconds int) string {
	start := time.Now()
	deadline := start.Add(time.Duration(timeoutSeconds) * time.Second)
	c.n.Reconnect()
	for _, f := range c.n.Folders() {
		if f.Type != engine.Vault.String() {
			c.n.Rescan(f.ID)
		}
	}
	defer c.transfer.Store(false)
	res := syncResult{}
	// Devices dial in parallel; give those not reached yet a moment.
	connectBy := start.Add(connectGrace)
	settledOnce := false
	activity, moved := c.n.Model().Activity(), start
	for {
		now := time.Now()
		res.Connected = c.connected()
		ex := node.Exchange{Reason: "scanning"}
		if c.scannedSince(start) {
			ex = c.n.Exchanged()
		}
		c.transfer.Store(ex.Transfer)
		if ex.Done && c.unreached() > 0 && now.Before(connectBy) {
			ex = node.Exchange{Reason: "connecting"}
		}
		// Settled twice in a row: a change may just have been scanned.
		res.Done = ex.Done && settledOnce
		settledOnce = ex.Done
		res.Reason = ex.Reason
		if a := c.n.Model().Activity(); a != activity || ex.Reason == "scanning" {
			activity, moved = a, now
		}
		if res.Done || now.After(deadline) {
			if res.Done {
				res.Reason = ""
			}
			break
		}
		// Connected, scanned, and nothing exchanged for a while: what is
		// left will not move now (a device that refuses a file, a file
		// being written). The next run tries again.
		if now.After(connectBy) && now.Sub(moved) > idleExit {
			res.Reason = "no progress: " + res.Reason
			break
		}
		time.Sleep(time.Second)
	}
	res.Seconds = int(time.Since(start).Seconds())
	b, _ := json.Marshal(res)
	return string(b)
}

// Transferring reports whether a running SyncOnce has files to receive or
// to send to connected devices (the app then shows its notification).
func (c *Core) Transferring() bool { return c.transfer.Load() }

type syncResult struct {
	Done      bool   `json:"done"`
	Reason    string `json:"reason,omitempty"`
	Connected int    `json:"connected"`
	Seconds   int    `json:"seconds"`
}

// connectGrace is how long SyncOnce waits for devices not reached yet;
// idleExit, how long it waits once nothing moves (variables for tests).
var (
	connectGrace = 15 * time.Second
	idleExit     = 60 * time.Second
)

// unreached counts the devices sharing an active folder that are not
// connected.
func (c *Core) unreached() int {
	missing := map[string]bool{}
	for _, f := range c.n.Folders() {
		if f.Paused || f.WaitingNetwork {
			continue
		}
		for _, d := range f.Devices {
			if id, err := identity.ParseDeviceID(d); err == nil && !c.n.Model().Connected(id) {
				missing[d] = true
			}
		}
	}
	return len(missing)
}

func (c *Core) connected() int {
	n := 0
	for _, d := range c.n.Model().Devices() {
		if c.n.Model().Connected(d.ID) {
			n++
		}
	}
	return n
}

// scannedSince reports whether every folder that scans has finished a scan
// started after t.
func (c *Core) scannedSince(t time.Time) bool {
	for _, f := range c.n.Folders() {
		if f.Type == engine.Vault.String() || f.Paused || f.State == engine.StateError {
			continue
		}
		if f.LastScan.Before(t) || f.State == engine.StateScanning {
			return false
		}
	}
	return true
}
