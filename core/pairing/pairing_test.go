package pairing

import (
	"bytes"
	"encoding/json"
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

func mustPayload(t testing.TB, p Payload) string {
	t.Helper()
	s, err := p.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestPayloadRoundTrip(t *testing.T) {
	id := newID(t)
	tok := bytes.Repeat([]byte{7}, TokenSize)
	for _, p := range []Payload{
		{Kind: KindPair, ID: id.ID, Token: tok, Addresses: []string{"192.168.1.10:22100", "[fe80::1%eth0]:22100"}, Hubs: []string{"home.example.net:22100"}},
		{Kind: KindJoin, ID: id.ID, Token: tok},
	} {
		s := mustPayload(t, p)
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
	good := mustPayload(t, Payload{Kind: KindPair, ID: id.ID, Token: bytes.Repeat([]byte{1}, TokenSize), Addresses: []string{"10.0.0.1:1"}})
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

func TestValidAddress(t *testing.T) {
	for _, address := range []string{"192.168.1.10:22100", "[fe80::1%eth0]:22100", "home.example.net:22100", "host:00080",
		"hub.example.net:https", "host:kerberos_master"} {
		if err := ValidAddress(address); err != nil {
			t.Errorf("valid address %q rejected: %v", address, err)
		}
	}
	for _, address := range []string{"host:a.b", "a,b:80", "host:0", "host:65536", "host:80\n", "host: 80", "host:+80", "host:-80", "host:"} {
		if err := ValidAddress(address); err == nil {
			t.Errorf("invalid address %q accepted", address)
		}
	}
}

func TestPayloadValidateRejectsOversized(t *testing.T) {
	p := Payload{Kind: KindPair, ID: newID(t).ID, Token: bytes.Repeat([]byte{1}, TokenSize), Addresses: make([]string, maxAddresses)}
	for i := range p.Addresses {
		p.Addresses[i] = strings.Repeat("a", 240) + ":80"
	}
	if err := p.Validate(); err == nil {
		t.Fatal("oversized payload accepted by Validate")
	}
	if _, err := p.Marshal(); err == nil {
		t.Fatal("oversized payload accepted by Marshal")
	}
	if _, err := Parse(p.encode()); err == nil {
		t.Fatal("oversized payload accepted by Parse")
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
	dev := identity.DeviceID{1}
	if _, _, ok := tk.Redeem(bytes.Repeat([]byte{0}, TokenSize), dev); ok {
		t.Fatal("wrong token accepted")
	}
	kind, g, ok := tk.Redeem(a, dev)
	if !ok || kind != KindPair || g.Trust != "untrusted" || g.Folders[0] != "docs" {
		t.Fatalf("redeem: %v %+v %v", kind, g, ok)
	}
	if _, _, ok := tk.Redeem(a, dev); ok {
		t.Fatal("token used twice")
	}
	now = now.Add(TokenTTL)
	if _, _, ok := tk.Redeem(b, dev); ok {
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
	now := t0.Add(3 * time.Hour)
	eval := func(st *Statement) Verdict { return g.Evaluate(st, trust.fn, now) }

	annX := announce(t, a, x, pb.TrustLevel_TRUSTED, t0)
	if v := eval(annX); v != UnknownIssuer {
		t.Fatalf("issuer keys unknown: %v", v)
	}
	g.AddKeys(KeysOf(a))
	g.AddKeys(KeysOf(u))
	if v := eval(annX); v != Accepted {
		t.Fatalf("valid announcement: %v", v)
	}
	g.Record(annX)
	if v := eval(annX); v != Known {
		t.Fatalf("duplicate: %v", v)
	}
	if k, ok := g.Keys(x.ID); !ok || k.ID() != x.ID {
		t.Fatal("announced keys not registered")
	}
	// The untrusted node can neither revoke nor announce anyone.
	if v := eval(mustRevoke(t, u, a.ID, t0)); v != UntrustedIssuer {
		t.Fatalf("revocation by untrusted node: %v", v)
	}
	if v := eval(announce(t, u, newID(t), pb.TrustLevel_TRUSTED, t0)); v != UntrustedIssuer {
		t.Fatalf("announcement by untrusted node: %v", v)
	}
	// The newly known device is not trusted yet (not in the trust map).
	if v := eval(mustRevoke(t, x, a.ID, t0)); v != UnknownIssuer {
		t.Fatalf("issuer not in the local configuration: %v", v)
	}
	// Revocation, then an announcement that does not name it: a replay, or
	// one made later without knowing the revocation.
	rev := mustRevoke(t, a, x.ID, t0.Add(time.Hour))
	if v := eval(rev); v != Accepted {
		t.Fatalf("revocation: %v", v)
	}
	g.Record(rev)
	if !g.Revoked(x.ID) {
		t.Fatal("not revoked")
	}
	if v := eval(announce(t, a, x, pb.TrustLevel_TRUSTED, t0.Add(2*time.Hour))); v != Stale {
		t.Fatalf("later announcement that does not name the revocation: %v", v)
	}
	// A new pairing, which names the revocation, re-introduces the device.
	again := reintroduce(t, a, x, t0.Add(2*time.Hour), rev)
	if v := eval(again); v != Accepted {
		t.Fatalf("re-introduction: %v", v)
	}
	g.Record(again)
	if g.Revoked(x.ID) {
		t.Fatal("still revoked after re-introduction")
	}
	// Neither the overridden revocation nor an older one of its issuer
	// undoes it.
	if v := eval(rev); v != Known {
		t.Fatalf("overridden revocation replayed: %v", v)
	}
	if v := eval(mustRevoke(t, a, x.ID, t0.Add(30*time.Minute))); v != Known {
		t.Fatalf("older revocation of the same issuer: %v", v)
	}
	// A new revocation does.
	rev2 := mustRevoke(t, a, x.ID, t0.Add(150*time.Minute))
	if v := eval(rev2); v != Accepted {
		t.Fatalf("new revocation: %v", v)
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

// reintroduce signs an announcement of subject that overrides revocations.
func reintroduce(t testing.TB, issuer, subject *identity.Identity, at time.Time, revs ...*Statement) *Statement {
	t.Helper()
	info := AnnounceInfo{Keys: KeysOf(subject), Name: "again", Trust: pb.TrustLevel_TRUSTED}
	for _, r := range revs {
		info.Supersedes = append(info.Supersedes, r.Hash[:])
	}
	st, err := Announce(issuer, info, at)
	if err != nil {
		t.Fatal(err)
	}
	return st
}

// A trusted device that was compromised signs, before it is revoked, an
// announcement of itself dated as far ahead as allowed. It must neither
// override the revocation nor move its date (docs/CRYPTO.md §4): a
// revocation dated after it would be refused by every peer as postdated.
func TestPostdatedAnnouncementDoesNotBlockRevocation(t *testing.T) {
	me, a, evil := newID(t), newID(t), newID(t)
	g := NewGroup(KeysOf(me))
	g.AddKeys(KeysOf(a))
	g.AddKeys(KeysOf(evil))
	trust := trustMap{a.ID: true, evil.ID: true}
	now := time.Unix(1_700_000_000, 0)
	eval := func(st *Statement) Verdict { return g.Evaluate(st, trust.fn, now) }

	// Far in the future: refused outright.
	if v := eval(announce(t, evil, evil, pb.TrustLevel_TRUSTED, now.Add(10*365*24*time.Hour))); v != Postdated {
		t.Fatalf("announcement dated in ten years: %v", v)
	}
	// A revocation counts whatever its date: this clock may be the one that
	// is wrong.
	if v := eval(mustRevoke(t, a, newID(t).ID, now.Add(10*365*24*time.Hour))); v != Accepted {
		t.Fatalf("revocation dated in ten years: %v", v)
	}
	// Within the tolerance it is recorded, by the revoker as well.
	ahead := announce(t, evil, evil, pb.TrustLevel_TRUSTED, now.Add(MaxClockSkew))
	ga := NewGroup(KeysOf(a))
	ga.AddKeys(KeysOf(evil))
	for _, r := range []*Group{g, ga} {
		if v := r.Evaluate(ahead, trust.fn, now); v != Accepted {
			t.Fatalf("announcement dated ahead: %v", v)
		}
		r.Record(ahead)
	}
	// The honest revocation, as the revoker's registry dates it: now, not
	// after the announcement.
	rev, err := ga.Revoke(a, evil.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	if rev.Body.IssuedAt != now.Unix() {
		t.Fatalf("revocation dated %d, now is %d", rev.Body.IssuedAt, now.Unix())
	}
	ga.Record(rev)
	// Accepted by a peer, also by one whose clock is behind.
	if v := g.Evaluate(rev, trust.fn, now.Add(-time.Hour)); v != Accepted {
		t.Fatalf("revocation after a postdated announcement: %v", v)
	}
	g.Record(rev)
	if !g.Revoked(evil.ID) {
		t.Fatal("the postdated announcement cancelled the revocation")
	}
	// The revoked device is no issuer any more, whatever it dates; an
	// accomplice still trusted cannot name a revocation it has not seen,
	// and a later date alone does not reintroduce.
	if v := eval(announce(t, evil, evil, pb.TrustLevel_TRUSTED, now.Add(MaxClockSkew))); v != UnknownIssuer {
		t.Fatalf("announcement by the revoked device: %v", v)
	}
	if v := eval(announce(t, a, evil, pb.TrustLevel_TRUSTED, now.Add(MaxClockSkew))); v != Stale {
		t.Fatalf("announcement that names no revocation: %v", v)
	}
	// A new pairing is accepted at once although the recorded announcement
	// is dated a day ahead: naming decides for a revoked device.
	again, err := ga.Announce(a, AnnounceInfo{Keys: KeysOf(evil), Trust: pb.TrustLevel_TRUSTED}, now)
	if err == nil && again.Body.IssuedAt != now.Unix() {
		err = fmt.Errorf("dated %d, now is %d", again.Body.IssuedAt, now.Unix())
	}
	if err != nil {
		t.Fatal(err)
	}
	if v := eval(again); v != Accepted {
		t.Fatalf("new pairing after a postdated announcement: %v", v)
	}
	// The registry reloads to the same answer.
	b, err := g.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	g2 := NewGroup(KeysOf(me))
	if err := g2.Unmarshal(b); err != nil {
		t.Fatal(err)
	}
	if !g2.Revoked(evil.ID) || len(g2.Statements()) != 2 {
		t.Fatalf("reloaded registry: revoked=%v, %d statements", g2.Revoked(evil.ID), len(g2.Statements()))
	}
}

// Reintroduction names every recorded revocation, and waits for the ones it
// names that are not recorded yet.
func TestReintroductionNamesRevocations(t *testing.T) {
	me, a, b, x := newID(t), newID(t), newID(t), newID(t)
	g := NewGroup(KeysOf(me))
	g.AddKeys(KeysOf(a))
	g.AddKeys(KeysOf(b))
	trust := trustMap{a.ID: true, b.ID: true}
	t0 := time.Unix(1_700_000_000, 0)
	eval := func(st *Statement) Verdict { return g.Evaluate(st, trust.fn, t0.Add(time.Hour)) }

	revA, revB := mustRevoke(t, a, x.ID, t0), mustRevoke(t, b, x.ID, t0.Add(time.Second))
	// The announcement arrives before the revocation it overrides.
	ann := reintroduce(t, a, x, t0.Add(time.Minute), revA)
	if v := eval(ann); v != Incomplete {
		t.Fatalf("names an unknown revocation: %v", v)
	}
	g.Record(revA)
	if v := eval(ann); v != Accepted {
		t.Fatalf("names the only recorded revocation: %v", v)
	}
	// Another device revoked it too, which the pairing did not know.
	g.Record(revB)
	if v := eval(ann); v != Stale {
		t.Fatalf("leaves a recorded revocation out: %v", v)
	}
	both := reintroduce(t, a, x, t0.Add(2*time.Minute), revA, revB)
	if v := eval(both); v != Accepted {
		t.Fatalf("names both: %v", v)
	}
	g.Record(both)
	if g.Revoked(x.ID) {
		t.Fatal("revoked after a full reintroduction")
	}
	// On a device that received the pairing first, the revocation the
	// pairing did not know arrives late: it applies.
	l := NewGroup(KeysOf(me))
	l.AddKeys(KeysOf(a))
	l.AddKeys(KeysOf(b))
	l.Record(revA)
	l.Record(ann)
	if l.Revoked(x.ID) {
		t.Fatal("revoked after the reintroduction")
	}
	if v := l.Evaluate(revB, trust.fn, t0.Add(time.Hour)); v != Accepted {
		t.Fatalf("revocation the announcement does not name: %v", v)
	}
	l.Record(revB)
	if !l.Revoked(x.ID) {
		t.Fatal("an announcement that leaves a revocation out keeps the device")
	}

	// The registry's own statements name every revocation, and no date
	// stands in their way: neither a revocation dated ahead, for the
	// pairing, nor an announcement dated ahead, for the revocation.
	h := NewGroup(KeysOf(me))
	h.AddKeys(KeysOf(a))
	late := mustRevoke(t, a, x.ID, t0.Add(10*time.Hour))
	h.Record(late)
	st, err := h.Announce(me, AnnounceInfo{Keys: KeysOf(x), Trust: pb.TrustLevel_TRUSTED}, t0)
	if err != nil {
		t.Fatal(err)
	}
	if !st.Names(late.Hash) || st.Body.IssuedAt != t0.Unix() {
		t.Fatalf("own announcement: names=%v, dated %d, now %d", st.Names(late.Hash), st.Body.IssuedAt, t0.Unix())
	}
	h.Record(st)
	if h.Revoked(x.ID) {
		t.Fatal("own announcement not effective")
	}
	h.Record(announce(t, a, x, pb.TrustLevel_TRUSTED, t0.Add(20*time.Hour)))
	own, err := h.Revoke(me, x.ID, t0)
	if err != nil {
		t.Fatal(err)
	}
	if own.Body.IssuedAt != t0.Unix() {
		t.Fatal("own revocation dated after an announcement")
	}
	h.Record(own)
	if !h.Revoked(x.ID) {
		t.Fatal("own revocation not effective")
	}
	// A second revocation by the same device replaces the first.
	h.Record(reintroduce(t, a, x, t0.Add(21*time.Hour), late, own))
	second, err := h.Revoke(me, x.ID, t0.Add(-time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if v := h.Evaluate(second, trust.fn, t0); v != Accepted {
		t.Fatalf("second revocation by the same device, clock set back: %v", v)
	}
}

func TestStatementSupersedesChecked(t *testing.T) {
	a, x := newID(t), newID(t)
	now := time.Unix(1_700_000_000, 0)
	short, err := Announce(a, AnnounceInfo{Keys: KeysOf(x), Trust: pb.TrustLevel_TRUSTED, Supersedes: [][]byte{{1, 2, 3}}}, now)
	if err == nil {
		t.Fatalf("truncated revocation hash accepted: %+v", short.Body)
	}
	many := make([][]byte, MaxSupersedes+1)
	for i := range many {
		many[i] = bytes.Repeat([]byte{byte(i)}, 32)
	}
	if _, err := Announce(a, AnnounceInfo{Keys: KeysOf(x), Trust: pb.TrustLevel_TRUSTED, Supersedes: many}, now); err == nil {
		t.Fatal("too many overridden revocations accepted")
	}
	// A revocation names the revocations it takes over, under the same
	// checks.
	if st, err := Revoke(a, x.ID, now, many[:MaxSupersedes]); err != nil || !st.Names([32]byte(many[3])) {
		t.Fatalf("revocation that takes others over: %v", err)
	}
	if _, err := Revoke(a, x.ID, now, many); err == nil {
		t.Fatal("too many revocations taken over accepted")
	}
	if _, err := Revoke(a, x.ID, now, [][]byte{{1}}); err == nil {
		t.Fatal("truncated hash accepted in a revocation")
	}
}

func mustRevoke(t testing.TB, issuer *identity.Identity, subject identity.DeviceID, at time.Time, takesOver ...*Statement) *Statement {
	t.Helper()
	var names [][]byte
	for _, r := range takesOver {
		names = append(names, r.Hash[:])
	}
	st, err := Revoke(issuer, subject, at, names)
	if err != nil {
		t.Fatal(err)
	}
	return st
}

func TestQRDecodes(t *testing.T) {
	id := newID(t)
	text := mustPayload(t, Payload{Kind: KindPair, ID: id.ID, Token: bytes.Repeat([]byte{9}, TokenSize),
		Addresses: []string{"192.168.1.10:22100", "[2001:db8:1:2:3:4:5:6]:22100"}})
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

func TestGroupUnmarshalRejectsBadSignature(t *testing.T) {
	issuer, subject := newID(t), newID(t)
	g := NewGroup(KeysOf(issuer))
	st, err := Announce(issuer, AnnounceInfo{Keys: KeysOf(subject), Trust: pb.TrustLevel_TRUSTED}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	g.Record(st)
	raw, err := g.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	var saved stored
	if err := json.Unmarshal(raw, &saved); err != nil {
		t.Fatal(err)
	}
	if len(saved.Statements) != 1 || len(saved.Statements[0].Ed) == 0 {
		t.Fatalf("unexpected stored statements: %+v", saved.Statements)
	}
	saved.Statements[0].Ed[0] ^= 1
	tampered, err := json.Marshal(saved)
	if err != nil {
		t.Fatal(err)
	}
	reloaded := NewGroup(KeysOf(issuer))
	if err := reloaded.Unmarshal(tampered); err == nil {
		t.Fatal("registry with a bad statement signature loaded")
	}
	if reloaded.Announcement(subject.ID) != nil {
		t.Fatal("statement with a bad signature was recorded")
	}
}

// A registry read from disk keeps what is correctly signed, whoever signed
// it: an issuer that is untrusted or unknown since does not count any more,
// but the devices it revoked stay out and those it brought back stay in.
func TestGroupRevalidateKeepsSignedStatements(t *testing.T) {
	me, trusted, untrusted, unknown := newID(t), newID(t), newID(t), newID(t)
	now := time.Unix(1_700_000_000, 0)
	g := NewGroup(KeysOf(me))
	stray := newID(t)
	g.AddKeys(KeysOf(stray)) // nothing recorded is about it
	var out, back []*identity.Identity
	for _, issuer := range []*identity.Identity{trusted, untrusted, unknown} {
		g.AddKeys(KeysOf(issuer))
		x, y := newID(t), newID(t)
		out, back = append(out, x), append(back, y)
		g.Record(announce(t, me, x, pb.TrustLevel_TRUSTED, now))
		g.Record(mustRevoke(t, issuer, x.ID, now))
		rev := mustRevoke(t, trusted, y.ID, now)
		g.Record(rev)
		g.Record(reintroduce(t, issuer, y, now.Add(MaxClockSkew+time.Hour), rev))
	}
	raw, err := g.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	reloaded := NewGroup(KeysOf(me))
	if err := reloaded.Unmarshal(raw); err != nil {
		t.Fatal(err)
	}
	trust := trustMap{trusted.ID: true, untrusted.ID: false}
	for range 2 {
		if _, err := reloaded.Revalidate(trust.fn); err != nil {
			t.Fatal(err)
		}
		for i, issuer := range []string{"trusted", "untrusted", "unknown"} {
			if !reloaded.Revoked(out[i].ID) {
				t.Errorf("%s issuer: the device it revoked is back", issuer)
			}
			if reloaded.Revoked(back[i].ID) || reloaded.Announcement(back[i].ID) == nil {
				t.Errorf("%s issuer: the device it brought back is out", issuer)
			}
		}
	}
	for name, id := range map[string]identity.DeviceID{"trusted": trusted.ID, "untrusted": untrusted.ID, "unknown": unknown.ID, "revoked": out[2].ID} {
		if _, ok := reloaded.Keys(id); !ok {
			t.Errorf("the keys of the %s device are gone", name)
		}
	}
	if _, ok := reloaded.Keys(stray.ID); ok {
		t.Error("keys that nothing needs are kept")
	}
	// This device states again what the lost issuers had, and that is all
	// a newcomer needs.
	made, err := reloaded.TakeOver(me, identity.DeviceID{}, now)
	if err != nil || len(made) != 2 {
		t.Fatalf("%d revocations taken over, want those of the untrusted and the unknown issuer: %v", len(made), err)
	}
}

func TestGroupRevalidateRejectsBadSignature(t *testing.T) {
	me, issuer, subject := newID(t), newID(t), newID(t)
	g := NewGroup(KeysOf(me))
	g.AddKeys(KeysOf(issuer))
	st := announce(t, issuer, subject, pb.TrustLevel_TRUSTED, time.Unix(1_700_000_000, 0))
	st.Signed.SigEd25519[0] ^= 1
	g.Record(st)
	changed, err := g.Revalidate(trustMap{issuer.ID: true}.fn)
	if err == nil {
		t.Fatal("bad signature was accepted during revalidation")
	}
	if !changed || g.Announcement(subject.ID) != nil {
		t.Fatal("badly signed announcement remains in the registry")
	}
}

func FuzzParsePayload(f *testing.F) {
	id, _ := identity.Generate()
	seed, _ := (Payload{Kind: KindPair, ID: id.ID, Token: make([]byte, TokenSize), Addresses: []string{"1.2.3.4:5"}}).Marshal()
	f.Add(seed)
	f.Add("hlekkr://join?id=&token=")
	f.Fuzz(func(t *testing.T, s string) {
		p, err := Parse(s)
		if err != nil {
			return
		}
		encoded, err := p.Marshal()
		if err != nil {
			t.Fatalf("marshal of parsed payload: %v", err)
		}
		if _, err := Parse(encoded); err != nil {
			t.Fatalf("re-parse of %q: %v", encoded, err)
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
