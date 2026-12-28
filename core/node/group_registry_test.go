package node

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"hlekkr/core/config"
	"hlekkr/core/identity"
	"hlekkr/core/pairing"
)

func TestStartupRevalidatesPersistedRegistryTrust(t *testing.T) {
	ids := generateRegistryIDs(t, 6)
	self, issuer, untrusted, unknown, victim, revoked := ids[0], ids[1], ids[2], ids[3], ids[4], ids[5]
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
			{ID: revoked.ID.String(), Name: "revoked", Trust: "trusted"},
		},
	}
	if err := cfg.Save(paths.ConfigFile); err != nil {
		t.Fatal(err)
	}
	secrets := identity.FileStore{Dir: paths.StateDir}
	if err := secrets.Save(identity.IdentityFile, self.Marshal()); err != nil {
		t.Fatal(err)
	}

	group := pairing.NewGroup(pairing.KeysOf(self))
	for _, id := range []*identity.Identity{issuer, untrusted, unknown, victim, revoked} {
		group.AddKeys(pairing.KeysOf(id))
	}
	// These statements were validly signed, but the first two issuers are not
	// trusted issuers for this node. A persisted registry must not turn them
	// into revocations merely because their signatures verify.
	badRevocation, err := pairing.Revoke(untrusted, victim.ID, now, nil)
	if err != nil {
		t.Fatal(err)
	}
	unknownRevocation, err := pairing.Revoke(unknown, victim.ID, now, nil)
	if err != nil {
		t.Fatal(err)
	}
	goodRevocation, err := pairing.Revoke(issuer, revoked.ID, now, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, st := range []*pairing.Statement{badRevocation, unknownRevocation, goodRevocation} {
		group.Record(st)
	}
	raw, err := group.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(paths.StateDir, "group.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}

	n, err := New(Options{Paths: paths, Log: quietLog(), Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	if err := n.Start(context.Background()); err != nil {
		n.Stop()
		t.Fatal(err)
	}
	defer n.Stop()
	if !n.Model().IsKnown(victim.ID) {
		t.Fatal("an untrusted or unknown issuer revoked a configured device at startup")
	}
	if n.group.Revoked(victim.ID) {
		t.Fatal("untrusted revocation remains in the revalidated registry")
	}
	if n.Model().IsKnown(revoked.ID) {
		t.Fatal("a valid revocation from a trusted issuer was discarded")
	}
	if _, ok := n.group.Keys(unknown.ID); ok {
		t.Fatal("unknown issuer key survived registry revalidation")
	}

	// revoked has now been removed from the configuration by the valid
	// revocation above. Its own revocation of victim is an orphan: it must
	// survive a second load so the group can take it over, rather than being
	// mistaken for an arbitrary unknown issuer.
	orphan, err := pairing.Revoke(revoked, victim.ID, now.Add(time.Second), nil)
	if err != nil {
		t.Fatal(err)
	}
	n.group.Record(orphan)
	n.saveGroup()
	n.Stop()
	restarted, err := New(Options{Paths: paths, Log: quietLog(), Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	if !restarted.group.Revoked(victim.ID) {
		t.Fatal("orphan revocation from a historically known issuer was discarded")
	}
	if _, ok := restarted.group.Keys(revoked.ID); !ok {
		t.Fatal("historical issuer key needed for takeover was discarded")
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
	a.forgetPeer(b.ID(), d)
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
	original := []byte("{not json")
	if err := os.WriteFile(path, original, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := New(Options{Paths: paths, Log: quietLog()}); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(original) {
		t.Fatalf("unreadable registry was overwritten: %q", got)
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
