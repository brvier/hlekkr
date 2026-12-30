package node

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"hlekkr/core/config"
	"hlekkr/core/identity"
	"hlekkr/core/pairing"
)

// The registry read at startup keeps every revocation that is correctly
// signed: the devices it names are removed, whatever became of the issuer
// since. A signature that does not verify removes nobody.
func TestStartupAppliesPersistedRevocations(t *testing.T) {
	ids := generateRegistryIDs(t, 8)
	self, issuer, untrusted, unknown := ids[0], ids[1], ids[2], ids[3]
	revoked, victim := ids[4:7], ids[7]
	now := time.Now()
	dir := t.TempDir()
	paths := config.Paths{ConfigFile: filepath.Join(dir, "config.toml"), StateDir: filepath.Join(dir, "state")}
	off := false
	cfg := &config.Config{
		Device: config.Device{Name: "registry-test", Listen: []string{"127.0.0.1:0"}, LocalDiscovery: &off},
		Peers: []config.Peer{
			{ID: issuer.ID.String(), Name: "issuer", Trust: "trusted"},
			{ID: untrusted.ID.String(), Name: "untrusted", Trust: "untrusted"},
			{ID: victim.ID.String(), Name: "victim", Trust: "trusted"},
		},
	}
	group := pairing.NewGroup(pairing.KeysOf(self))
	for i, by := range []*identity.Identity{issuer, untrusted, unknown} {
		cfg.Peers = append(cfg.Peers, config.Peer{ID: revoked[i].ID.String(), Name: "revoked", Trust: "trusted"})
		group.AddKeys(pairing.KeysOf(by))
		group.AddKeys(pairing.KeysOf(revoked[i]))
		st, err := pairing.Revoke(by, revoked[i].ID, now, nil)
		if err != nil {
			t.Fatal(err)
		}
		group.Record(st)
	}
	group.AddKeys(pairing.KeysOf(victim))
	forged, err := pairing.Revoke(issuer, victim.ID, now, nil)
	if err != nil {
		t.Fatal(err)
	}
	forged.Signed.SigEd25519[0] ^= 1
	group.Record(forged)
	if err := cfg.Save(paths.ConfigFile); err != nil {
		t.Fatal(err)
	}
	secrets := identity.FileStore{Dir: paths.StateDir}
	if err := secrets.Save(identity.IdentityFile, self.Marshal()); err != nil {
		t.Fatal(err)
	}
	raw, err := group.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(paths.StateDir, "group.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}

	for start := range 2 {
		n, err := New(Options{Paths: paths, Log: quietLog(), Now: func() time.Time { return now }})
		if err != nil {
			t.Fatal(err)
		}
		if err := n.Start(context.Background()); err != nil {
			t.Fatal(err)
		}
		for i, by := range []string{"trusted", "untrusted", "unknown"} {
			if n.Model().IsKnown(revoked[i].ID) || !n.group.Revoked(revoked[i].ID) {
				t.Errorf("start %d: the device revoked by the %s issuer is back", start, by)
			}
		}
		if !n.Model().IsKnown(victim.ID) || n.group.Revoked(victim.ID) {
			t.Errorf("start %d: a revocation with a wrong signature removed a device", start)
		}
		n.Stop()
	}
}

func TestForgetPeerDoesNotSplitStateWhenStopping(t *testing.T) {
	a, b := newTestNode(t, "stop-forget-a"), newTestNode(t, "stop-forget-b")
	if err := a.AddPeer(config.Peer{ID: b.ID().String(), Name: b.Name(), Addresses: b.ListenAddrs()}); err != nil {
		t.Fatal(err)
	}
	d, ok := a.model.Device(b.ID())
	if !ok {
		t.Fatal("test peer is not in the model")
	}
	a.stopping.Store(true)
	defer a.stopping.Store(false)
	if err := a.forgetPeer(b.ID(), d); !errors.Is(err, errNodeStopped) {
		t.Fatalf("removal while the node stops: %v", err)
	}
	if !a.model.IsKnown(b.ID()) {
		t.Fatal("model entry was removed without a configuration update")
	}
	if _, ok := a.Config().Peer(b.ID()); !ok {
		t.Fatal("configuration entry was removed without a model update")
	}
}

func TestUnreadableGroupRegistryIsPreserved(t *testing.T) {
	dir := t.TempDir()
	paths := config.Paths{ConfigFile: filepath.Join(dir, "config.toml"), StateDir: filepath.Join(dir, "state")}
	cfg := &config.Config{Device: config.Device{Name: "unreadable-registry"}}
	if err := cfg.Save(paths.ConfigFile); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(paths.StateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(paths.StateDir, "group.json")
	// Set aside, each time under another name, and reported.
	for i, kept := range []string{"group.json.bad", "group.json.bad.1"} {
		original := fmt.Sprintf("{not json %d", i)
		if err := os.WriteFile(path, []byte(original), 0o600); err != nil {
			t.Fatal(err)
		}
		n, err := New(Options{Paths: paths, Log: quietLog()})
		if err != nil {
			t.Fatal(err)
		}
		if got := readFile(filepath.Join(paths.StateDir, kept)); got != original {
			t.Fatalf("%s holds %q, want %q", kept, got, original)
		}
		if !slices.ContainsFunc(n.Status().Problems, func(p Problem) bool { return p.Kind == "state-unreadable" && p.Name == kept }) {
			t.Fatalf("nothing tells of %s: %+v", kept, n.Status().Problems)
		}
	}
}

func generateRegistryIDs(t *testing.T, count int) []*identity.Identity {
	t.Helper()
	ids := make([]*identity.Identity, count)
	for i := range ids {
		id, err := identity.Generate()
		if err != nil {
			t.Fatal(err)
		}
		ids[i] = id
	}
	return ids
}
