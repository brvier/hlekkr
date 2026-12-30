// Package mobile binds the core for the Android app with gomobile
// (SPEC.md §10): the local API's JSON contract through Call, the event
// stream through a listener. There is no second API: the app calls the same
// routes as hlekkrctl (docs/API.md).
package mobile

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"hlekkr/core/api"
	"hlekkr/core/brand"
	"hlekkr/core/config"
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

// EventListener receives every event as one JSON object (docs/API.md), and
// one that the API does not have, for the gallery: the files a folder has
// just received, replaced or deleted, {"type": "files-applied", "root",
// "names"}. It must not call the core before it returns.
type EventListener interface {
	OnEvent(json string)
}

// defaultMobileMax is DEFAULT_MOBILE_MAX of the app (ui/Common.kt): photos go
// over mobile data, videos wait for Wi-Fi.
const defaultMobileMax = 25_000_000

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
	n      *node.Node
	log    *slog.Logger
	access StorageAccess
	h      http.Handler
	cancel func()
	wg     sync.WaitGroup
	// gaveUp is where the last background synchronization stopped for want
	// of progress; nil if it did not.
	gaveUp atomic.Pointer[exchangeState]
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

// SetTimeZone gives the phone's time zone by its name, to be called before
// Start, then when it changes: Go only knows UTC on Android. The month of the
// mobile data and the dates in the messages follow it.
func SetTimeZone(name string) error {
	zone, err := time.LoadLocation(name)
	if err != nil {
		return err
	}
	node.SetZone(zone)
	return nil
}

// Start opens the device whose configuration lives in configDir and state
// in stateDir, creating it on first use with the given name: it keeps that
// name until another one is chosen, or its first change is saved. A phone does
// not browse with Go's local discovery (the app uses NsdManager and reports
// what it finds with DeviceFound), but announces itself, so that a computer
// behind a firewall dials it (node.Options.Announce). Without access, every
// file is taken to be shown; without events, none is reported.
func Start(configDir, stateDir, name string, store SecretStore, access StorageAccess, events EventListener) (*Core, error) {
	if store == nil {
		return nil, errors.New("a secret store is required")
	}
	paths := config.Paths{ConfigFile: filepath.Join(configDir, "config.toml"), StateDir: stateDir}
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))
	// Nothing is written here in place of a configuration that is gone: the
	// node tells whether this device had one.
	off := false
	opts := node.Options{Paths: paths, Log: log, Secrets: secrets{store}, Announce: true, FreePort: true, MobileMaxFileSize: defaultMobileMax,
		NewDevice: &config.Device{Name: name, LocalDiscovery: &off}}
	if access != nil {
		opts.Access = access.Granted
	}
	if events != nil {
		opts.Applied = func(root string, names []string) {
			b, _ := json.Marshal(map[string]any{"type": "files-applied", "root": root, "names": names})
			events.OnEvent(string(b))
		}
	}
	n, err := node.New(opts)
	if err != nil {
		return nil, err
	}
	if err := n.Start(context.Background()); err != nil {
		return nil, err
	}
	c := &Core{n: n, log: log, access: access, h: api.Handler(n)}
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
func (c *Core) Call(method, path, body string) (resp string, err error) {
	if strings.HasPrefix(path, "/events") && strings.Contains(path, "follow") {
		return "", errors.New("follow events with the listener")
	}
	if !strings.HasPrefix(path, "/") {
		return "", fmt.Errorf("invalid path %q", path)
	}
	req, err := http.NewRequest(method, path, strings.NewReader(body))
	if err != nil {
		return "", err
	}
	defer func() {
		// A request that panics fails alone, as in the daemon's HTTP server:
		// here it would take the whole app with it.
		if p := recover(); p != nil {
			c.log.Error("request failed", "method", method, "path", path, "panic", p, "stack", string(debug.Stack()))
			resp, err = "", fmt.Errorf("internal error: %v", p)
		}
	}()
	rec := httptest.NewRecorder()
	c.h.ServeHTTP(rec, req)
	// No route answers with a redirection: the path was not a clean one.
	if rec.Code >= 300 {
		var e api.Error
		if json.Unmarshal(rec.Body.Bytes(), &e) == nil && e.Error != "" {
			return "", errors.New(e.Error)
		}
		return "", errors.New(http.StatusText(rec.Code))
	}
	return rec.Body.String(), nil
}

// DeviceFound reports a device announced on the local network.
func (c *Core) DeviceFound(id, host string, port int) error { return c.n.DeviceFound(id, host, port) }
