package pairing

import (
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	"hlekkr/core/identity"
	"hlekkr/core/protocol/pb"
)

// inTheNameOf is a statement whose body says another issuer than the device
// that signed it.
func inTheNameOf(t *testing.T, issuer *identity.Identity, st *Statement) *Statement {
	t.Helper()
	var body pb.StatementBody
	if err := proto.Unmarshal(st.Signed.Body, &body); err != nil {
		t.Fatal(err)
	}
	body.Issuer = issuer.ID[:]
	raw, err := proto.MarshalOptions{Deterministic: true}.Marshal(&body)
	if err != nil {
		t.Fatal(err)
	}
	forged, err := Decode(&pb.SignedStatement{Body: raw, SigEd25519: st.Signed.SigEd25519, SigMldsa: st.Signed.SigMldsa})
	if err != nil {
		t.Fatal(err)
	}
	return forged
}

// Any device of the group, or an untrusted node that relays, could otherwise
// add a device to the group or have one removed in the name of another.
func TestGroupRefusesStatementSignedByAnother(t *testing.T) {
	member, evil := newID(t), newID(t)
	m := newMember(t, time.Unix(1_700_000_000, 0), member)
	m.g.AddKeys(KeysOf(evil)) // its keys are known, as those of a node that connected
	revocation, announcement := mustRevoke(t, evil, m.id.ID, m.now), announce(t, evil, evil, pb.TrustLevel_TRUSTED, m.now)
	for what, st := range map[string]*Statement{"revocation": revocation, "announcement": announcement} {
		forged := inTheNameOf(t, member, st)
		if v := m.receive(forged)[forged]; v != Invalid {
			t.Errorf("%s in the name of a member: %v", what, v)
		}
	}
	if m.g.Revoked(m.id.ID) || m.g.Announcement(evil.ID) != nil {
		t.Error("a forged statement took effect")
	}
	// The member itself is heard.
	for what, st := range map[string]*Statement{
		"revocation": mustRevoke(t, member, evil.ID, m.now), "announcement": announce(t, member, newID(t), pb.TrustLevel_TRUSTED, m.now)} {
		if v := m.receive(st)[st]; v != Accepted {
			t.Errorf("setup: %s by the member: %v", what, v)
		}
	}
}

// A revocation that the announcement of its subject names is over, also when
// it is no longer recorded: its issuer was revoked, then came back, and a
// device that was away sends it again. Taken for a new one, it would remove
// from the group a device that belongs to it.
func TestSettledRevocationIsNotTakenAgain(t *testing.T) {
	b, x := newID(t), newID(t)
	m := newMember(t, time.Unix(1_700_000_000, 0), b, x)
	accept := func(what string, st *Statement) *Statement {
		t.Helper()
		m.now = m.now.Add(time.Hour)
		if v := m.receive(st)[st]; v != Accepted {
			t.Fatalf("setup: %s: %v", what, v)
		}
		return st
	}
	old := accept("b revokes x", mustRevoke(t, b, x.ID, m.now))
	accept("x comes back", reintroduce(t, m.id, x, m.now, old))
	gone := accept("b is revoked", mustRevoke(t, m.id, b.ID, m.now))
	accept("b comes back", reintroduce(t, m.id, b, m.now, gone))
	if m.g.Revoked(x.ID) || m.g.Revoked(b.ID) {
		t.Fatal("setup: a device that came back is still revoked")
	}
	if v := m.receive(old)[old]; v == Accepted {
		t.Fatal("a revocation settled long ago was accepted as a new one")
	}
	if m.g.Revoked(x.ID) {
		t.Fatal("a device that came back is revoked again")
	}
}
