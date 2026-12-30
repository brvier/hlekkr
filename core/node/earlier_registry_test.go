package node

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"hlekkr/core/config"
	"hlekkr/core/identity"
	"hlekkr/core/model"
	"hlekkr/core/pairing"
	"hlekkr/core/protocol/pb"
)

// TestMemberLeftOutByAnEarlierVersion: alpha removed xi, beta paired it again,
// and quebec, off meanwhile, removed alpha and took its revocations over by
// itself, in the form of 0.14.4: "supersedes" and no "restates". That version
// then held xi out everywhere, and dropped it from the configuration. Read by
// this one, the registry has xi as a member: it is one here too.
func TestMemberLeftOutByAnEarlierVersion(t *testing.T) {
	ids := generateRegistryIDs(t, 5)
	self, alpha, beta, quebec, xi := ids[0], ids[1], ids[2], ids[3], ids[4]
	now := time.Now()
	at := func(h int) time.Time { return now.Add(time.Duration(h-48) * time.Hour) }
	must := func(st *pairing.Statement, err error) *pairing.Statement {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return st
	}
	r1 := must(pairing.Revoke(alpha, xi.ID, at(1), nil))
	a1 := must(pairing.Announce(beta, pairing.AnnounceInfo{Keys: pairing.KeysOf(xi), Name: "xi", Trust: pb.TrustLevel_TRUSTED, Supersedes: [][]byte{r1.Hash[:]}}, at(2)))
	r2 := must(pairing.Revoke(quebec, alpha.ID, at(3), nil))
	r3 := must(pairing.Revoke(quebec, xi.ID, at(3), [][]byte{r1.Hash[:]}))

	dir := t.TempDir()
	paths := config.Paths{ConfigFile: filepath.Join(dir, "config.toml"), StateDir: filepath.Join(dir, "state")}
	off := false
	cfg := &config.Config{
		Device: config.Device{Name: "oscar", Listen: []string{"127.0.0.1:0"}, LocalDiscovery: &off},
		Peers:  []config.Peer{{ID: beta.ID.String(), Name: "beta", Trust: "trusted"}, {ID: quebec.ID.String(), Name: "quebec", Trust: "trusted"}},
	}
	// The registry as 0.14.4 writes it, r3 included.
	type signed struct {
		Body []byte `json:"body"`
		Ed   []byte `json:"ed25519"`
		ML   []byte `json:"mldsa"`
	}
	keys, sts := map[string]pairing.Keys{}, []signed{}
	for _, id := range []*identity.Identity{alpha, beta, quebec, xi} {
		keys[id.ID.String()] = pairing.KeysOf(id)
	}
	for _, st := range []*pairing.Statement{r2, r3, a1} {
		sts = append(sts, signed{st.Signed.Body, st.Signed.SigEd25519, st.Signed.SigMldsa})
	}
	raw, err := json.Marshal(map[string]any{"version": 1, "keys": keys, "statements": sts})
	if err != nil {
		t.Fatal(err)
	}
	if err := cfg.Save(paths.ConfigFile); err != nil {
		t.Fatal(err)
	}
	if err := (identity.FileStore{Dir: paths.StateDir}).Save(identity.IdentityFile, self.Marshal()); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(paths.StateDir, "group.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	// What 0.14.4 keeps of the devices it ever had, xi included.
	first := map[string]time.Time{}
	for _, id := range []*identity.Identity{alpha, beta, quebec, xi} {
		first[id.ID.String()] = at(0)
	}
	if raw, err = json.Marshal(map[string]any{"lastSeen": map[string]time.Time{}, "firstKnown": first}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(paths.StateDir, "state.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}

	n, err := New(Options{Paths: paths, Log: quietLog()})
	if err != nil {
		t.Fatal(err)
	}
	if err := n.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer n.Stop()
	if n.group.Revoked(xi.ID) {
		t.Fatal("xi is out of the group")
	}
	waitFor(t, "xi in the configuration", 10*time.Second, func() bool {
		d, ok := n.Model().Device(xi.ID)
		return ok && d.Trust == model.Trusted
	})
	if again := n.group.Cleared(); len(again) != 1 {
		t.Errorf("cleared: %v", again)
	}
	// Told once: taken out by hand afterwards, it stays out.
	saved, err := os.ReadFile(n.groupPath())
	if err != nil {
		t.Fatal(err)
	}
	g := pairing.NewGroup(pairing.KeysOf(self))
	if err := g.Unmarshal(saved); err != nil || len(g.Cleared()) != 0 {
		t.Errorf("read again: %v, cleared %v", err, g.Cleared())
	}
}
