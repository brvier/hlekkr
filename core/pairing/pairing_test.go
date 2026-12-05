package pairing

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	"hlekkr/core/identity"
	"hlekkr/core/protocol/pb"
)

func newID(t testing.TB) *identity.Identity {
	t.Helper()
	id, err := identity.Generate()
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func TestPayloadRoundTrip(t *testing.T) {
	id := newID(t)
	tok := bytes.Repeat([]byte{7}, TokenSize)
	for _, p := range []Payload{
		{Kind: KindPair, ID: id.ID, Token: tok, Addresses: []string{"192.168.1.10:22100", "[fe80::1%eth0]:22100"}, Hubs: []string{"home.example.net:22100"}},
		{Kind: KindJoin, ID: id.ID, Token: tok},
	} {
		s := p.String()
		if !strings.HasPrefix(s, "hlekkr://"+string(p.Kind)+"?") {
			t.Fatalf("unexpected form %s", s)
		}
		got, err := Parse("  " + s + "\n")
		if err != nil {
			t.Fatal(err)
		}
		if got.Kind != p.Kind || got.ID != p.ID || !bytes.Equal(got.Token, p.Token) ||
			strings.Join(got.Addresses, " ") != strings.Join(p.Addresses, " ") || strings.Join(got.Hubs, " ") != strings.Join(p.Hubs, " ") {
			t.Fatalf("round trip: %+v != %+v", got, p)
		}
	}
}

func TestPayloadRejects(t *testing.T) {
	id := newID(t)
	good := Payload{Kind: KindPair, ID: id.ID, Token: bytes.Repeat([]byte{1}, TokenSize), Addresses: []string{"10.0.0.1:1"}}.String()
	cases := map[string]string{
		"scheme":  strings.Replace(good, "hlekkr://", "https://", 1),
		"kind":    strings.Replace(good, "://pair", "://steal", 1),
		"id":      strings.Replace(good, "id=", "id=X", 1),
		"token":   strings.Replace(good, "token=", "token=AA", 1),
		"address": strings.Replace(good, "addr=", "addr=nohostport%2C", 1),
		"long":    good + "&x=" + strings.Repeat("a", 3000),
	}
	for name, s := range cases {
		if _, err := Parse(s); err == nil {
			t.Errorf("%s: accepted %s", name, s)
		}
	}
}

func TestTokens(t *testing.T) {
	now := time.Unix(1_000_000, 0)
	tk := NewTokens(func() time.Time { return now })
	if tk.Active() {
		t.Fatal("active without tokens")
	}
	a, _, err := tk.Create(KindPair, Grant{Trust: "untrusted", Folders: []string{"docs"}})
	if err != nil {
		t.Fatal(err)
	}
	b, _, _ := tk.Create(KindJoin, Grant{})
	if !tk.Active() {
		t.Fatal("not active")
	}
	if _, _, ok := tk.Redeem(bytes.Repeat([]byte{0}, TokenSize)); ok {
		t.Fatal("wrong token accepted")
	}
	kind, g, ok := tk.Redeem(a)
	if !ok || kind != KindPair || g.Trust != "untrusted" || g.Folders[0] != "docs" {
		t.Fatalf("redeem: %v %+v %v", kind, g, ok)
	}
	if _, _, ok := tk.Redeem(a); ok {
		t.Fatal("token used twice")
	}
	now = now.Add(TokenTTL)
	if _, _, ok := tk.Redeem(b); ok {
		t.Fatal("expired token accepted")
	}
	if tk.Active() {
		t.Fatal("expired tokens still active")
	}
}

func announce(t testing.TB, issuer, subject *identity.Identity, trust pb.TrustLevel, at time.Time) *Statement {
	t.Helper()
	st, err := Announce(issuer, AnnounceInfo{Keys: KeysOf(subject), Name: "dev", Trust: trust, Addresses: []string{"10.0.0.2:22100"}}, at)
	if err != nil {
		t.Fatal(err)
	}
	return st
}

func TestStatementTampering(t *testing.T) {
	a, b := newID(t), newID(t)
	st := announce(t, a, b, pb.TrustLevel_TRUSTED, time.Now())
	if err := st.Verify(KeysOf(a)); err != nil {
		t.Fatal(err)
	}
	if st.Verify(KeysOf(b)) == nil {
		t.Fatal("verified with another device's keys")
	}
	// Change the trust level inside the signed body.
	var body pb.StatementBody
	proto.Unmarshal(st.Signed.Body, &body)
	body.Trust = pb.TrustLevel_UNTRUSTED
	raw, _ := proto.Marshal(&body)
	forged, err := Decode(&pb.SignedStatement{Body: raw, SigEd25519: st.Signed.SigEd25519, SigMldsa: st.Signed.SigMldsa})
	if err != nil {
		t.Fatal(err)
	}
	if forged.Verify(KeysOf(a)) == nil {
		t.Fatal("modified statement verified")
	}
	// Keys of another device under the subject's ID.
	body.Trust = pb.TrustLevel_TRUSTED
	body.SubjectMldsa = a.MLPublic()
	raw, _ = proto.Marshal(&body)
	if _, err := Decode(&pb.SignedStatement{Body: raw}); err == nil {
		t.Fatal("announcement with mismatched keys decoded")
	}
	// Only one of the two signatures.
	half := &pb.SignedStatement{Body: st.Signed.Body, SigEd25519: st.Signed.SigEd25519}
	if s, _ := Decode(half); s == nil || s.Verify(KeysOf(a)) == nil {
		t.Fatal("statement with one signature verified")
	}
}

type trustMap map[identity.DeviceID]bool

func (m trustMap) fn(id identity.DeviceID) (bool, bool) {
	t, ok := m[id]
	return t, ok
}

func TestGroupRules(t *testing.T) {
	me, a, u, x := newID(t), newID(t), newID(t), newID(t)
	g := NewGroup(KeysOf(me))
	trust := trustMap{a.ID: true, u.ID: false}
	t0 := time.Unix(1_700_000_000, 0)

	annX := announce(t, a, x, pb.TrustLevel_TRUSTED, t0)
	if v := g.Evaluate(annX, trust.fn); v != UnknownIssuer {
		t.Fatalf("issuer keys unknown: %v", v)
	}
	g.AddKeys(KeysOf(a))
	g.AddKeys(KeysOf(u))
	if v := g.Evaluate(annX, trust.fn); v != Accepted {
		t.Fatalf("valid announcement: %v", v)
	}
	g.Record(annX)
	if v := g.Evaluate(annX, trust.fn); v != Known {
		t.Fatalf("duplicate: %v", v)
	}
	if k, ok := g.Keys(x.ID); !ok || k.ID() != x.ID {
		t.Fatal("announced keys not registered")
	}
	// The untrusted node can neither revoke nor announce anyone.
	if v := g.Evaluate(mustRevoke(t, u, a.ID, t0), trust.fn); v != UntrustedIssuer {
		t.Fatalf("revocation by untrusted node: %v", v)
	}
	if v := g.Evaluate(announce(t, u, newID(t), pb.TrustLevel_TRUSTED, t0), trust.fn); v != UntrustedIssuer {
		t.Fatalf("announcement by untrusted node: %v", v)
	}
	// The newly known device is not trusted yet (not in the trust map).
	if v := g.Evaluate(mustRevoke(t, x, a.ID, t0), trust.fn); v != UnknownIssuer {
		t.Fatalf("issuer not in the local configuration: %v", v)
	}
	// Revocation, then replay of the old announcement.
	rev := mustRevoke(t, a, x.ID, t0.Add(time.Hour))
	if v := g.Evaluate(rev, trust.fn); v != Accepted {
		t.Fatalf("revocation: %v", v)
	}
	g.Record(rev)
	if !g.Revoked(x.ID) {
		t.Fatal("not revoked")
	}
	if v := g.Evaluate(announce(t, a, x, pb.TrustLevel_TRUSTED, t0.Add(time.Hour)), trust.fn); v != Stale {
		t.Fatalf("announcement not newer than the revocation: %v", v)
	}
	// A new pairing, later, re-introduces the device.
	again := announce(t, a, x, pb.TrustLevel_TRUSTED, t0.Add(2*time.Hour))
	if v := g.Evaluate(again, trust.fn); v != Accepted {
		t.Fatalf("re-introduction: %v", v)
	}
	g.Record(again)
	if g.Revoked(x.ID) {
		t.Fatal("still revoked after re-introduction")
	}
	// An older revocation arriving late does not undo it.
	if v := g.Evaluate(mustRevoke(t, a, x.ID, t0.Add(90*time.Minute)), trust.fn); v != Known && v != Stale {
		t.Fatalf("late old revocation: %v", v)
	}

	// Persistence keeps keys and statements.
	b, err := g.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	g2 := NewGroup(KeysOf(me))
	if err := g2.Unmarshal(b); err != nil {
		t.Fatal(err)
	}
	if g2.Revoked(x.ID) || g2.Announcement(x.ID) == nil || len(g2.Statements()) != 2 {
		t.Fatalf("reloaded registry differs: %d statements", len(g2.Statements()))
	}
	if _, ok := g2.Keys(a.ID); !ok {
		t.Fatal("keys not reloaded")
	}
}

func mustRevoke(t testing.TB, issuer *identity.Identity, subject identity.DeviceID, at time.Time) *Statement {
	t.Helper()
	st, err := Revoke(issuer, subject, at)
	if err != nil {
		t.Fatal(err)
	}
	return st
}

func TestQRDecodes(t *testing.T) {
	id := newID(t)
	text := Payload{Kind: KindPair, ID: id.ID, Token: bytes.Repeat([]byte{9}, TokenSize),
		Addresses: []string{"192.168.1.10:22100", "[2001:db8:1:2:3:4:5:6]:22100"}}.String()
	q, err := EncodeQR(text)
	if err != nil {
		t.Fatal(err)
	}
	if q.Size != len(q.Rows) || q.Size != len(q.Rows[0]) || strings.Trim(q.Rows[0], "0") != "" {
		t.Fatal("matrix is not square or has no quiet zone")
	}
	if !strings.HasPrefix(q.SVG(), "<svg") {
		t.Fatal("bad SVG")
	}
	if _, err := exec.LookPath("zbarimg"); err != nil {
		t.Skip("zbarimg not installed: decoding not checked")
	}
	// Render a grayscale image, 8x8 pixels per module.
	dir := t.TempDir()
	f := filepath.Join(dir, "qr.pgm")
	var pgm bytes.Buffer
	scale := 8
	pgm.WriteString("P5\n")
	pgm.WriteString(fmt.Sprintf("%d %d 255", q.Size*scale, q.Size*scale) + "\n")
	for y := 0; y < q.Size*scale; y++ {
		for x := 0; x < q.Size*scale; x++ {
			if q.dark(x/scale, y/scale) {
				pgm.WriteByte(0)
			} else {
				pgm.WriteByte(255)
			}
		}
	}
	os.WriteFile(f, pgm.Bytes(), 0o600)
	out, err := exec.Command("zbarimg", "--quiet", "--raw", f).Output()
	if err != nil {
		t.Fatalf("zbarimg: %v", err)
	}
	if got := strings.TrimSpace(string(out)); got != text {
		t.Fatalf("decoded %q, want %q", got, text)
	}
}

func FuzzParsePayload(f *testing.F) {
	id, _ := identity.Generate()
	f.Add(Payload{Kind: KindPair, ID: id.ID, Token: make([]byte, TokenSize), Addresses: []string{"1.2.3.4:5"}}.String())
	f.Add("hlekkr://join?id=&token=")
	f.Fuzz(func(t *testing.T, s string) {
		p, err := Parse(s)
		if err != nil {
			return
		}
		if _, err := Parse(p.String()); err != nil {
			t.Fatalf("re-parse of %q: %v", p.String(), err)
		}
	})
}

func FuzzDecodeStatement(f *testing.F) {
	a, _ := identity.Generate()
	b, _ := identity.Generate()
	st, _ := Announce(a, AnnounceInfo{Keys: KeysOf(b), Trust: pb.TrustLevel_TRUSTED}, time.Now())
	f.Add(st.Signed.Body, st.Signed.SigEd25519)
	f.Fuzz(func(t *testing.T, body, sig []byte) {
		s, err := Decode(&pb.SignedStatement{Body: body, SigEd25519: sig, SigMldsa: sig})
		if err != nil {
			return
		}
		if s.Verify(KeysOf(a)) == nil && !bytes.Equal(body, st.Signed.Body) {
			t.Fatal("forged statement verified")
		}
	})
}
