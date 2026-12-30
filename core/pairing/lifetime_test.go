package pairing

import (
	"strings"
	"testing"
	"time"
	"unicode/utf8"
	"unsafe"

	"hlekkr/core/identity"
	"hlekkr/core/protocol/pb"
)

// asleep returns t as read after the device slept for d: the wall clock went
// on, the monotonic one, which Go compares two times with, did not. No
// function of package time makes such a value, hence the look inside.
func asleep(t *testing.T, at time.Time, d time.Duration) time.Time {
	t.Helper()
	later := at
	wall := (*uint64)(unsafe.Pointer(&later))
	*wall += uint64(d/time.Second) << 30
	if later.Round(0).Sub(at.Round(0)) != d || later.Sub(at) != 0 {
		t.Skip("package time stores its values in another way")
	}
	return later
}

// TestTokenLifetimeCountsSleep: a code shown before the lid was closed is
// not valid the next day, and setting the clock back does not extend it.
func TestTokenLifetimeCountsSleep(t *testing.T) {
	start := time.Now()
	now := start
	tk := NewTokens(func() time.Time { return now })
	token, expires, err := tk.Create(KindPair, Grant{})
	if err != nil {
		t.Fatal(err)
	}
	now = asleep(t, start, TokenTTL-time.Second)
	if !tk.Active() {
		t.Fatal("not valid any more before its date")
	}
	now = asleep(t, start, 24*time.Hour)
	if tk.Active() {
		t.Fatalf("valid %v after the date shown", now.Round(0).Sub(expires.Round(0)))
	}
	if _, _, ok := tk.Redeem(token, identity.DeviceID{1}); ok {
		t.Fatal("expired token accepted")
	}

	// The wall clock set back an hour: the monotonic one still ends it.
	now = start
	if _, _, err = tk.Create(KindPair, Grant{}); err != nil {
		t.Fatal(err)
	}
	now = asleep(t, start.Add(TokenTTL), -time.Hour)
	if tk.Active() {
		t.Fatal("a clock set back extends a token")
	}
}

// TestTokenPresentedAgain: the device that used a token, and only that one,
// is told so while the token would be valid. It opens no pairing window.
func TestTokenPresentedAgain(t *testing.T) {
	now := time.Unix(1_000_000, 0)
	tk := NewTokens(func() time.Time { return now })
	token, _, err := tk.Create(KindPair, Grant{Folders: []string{"docs"}})
	if err != nil {
		t.Fatal(err)
	}
	one, two := identity.DeviceID{1}, identity.DeviceID{2}
	if _, ok := tk.Used(token, one); ok {
		t.Fatal("used before it was")
	}
	if _, _, ok := tk.Redeem(token, one); !ok {
		t.Fatal("valid token refused")
	}
	if tk.Active() {
		t.Fatal("a used token keeps the pairing window open")
	}
	if kind, ok := tk.Used(token, one); !ok || kind != KindPair {
		t.Fatalf("the device that used it: %v %v", kind, ok)
	}
	if _, ok := tk.Used(token, two); ok {
		t.Fatal("another device told it used the token")
	}
	if _, _, ok := tk.Redeem(token, one); ok {
		t.Fatal("granted a second time")
	}
	// Given back: another device may use it.
	tk.Release(token)
	if _, ok := tk.Used(token, one); ok || !tk.Active() {
		t.Fatal("still used")
	}
	if _, _, ok := tk.Redeem(token, two); !ok {
		t.Fatal("refused after it was given back")
	}
	if _, ok := tk.Used(token, one); ok {
		t.Fatal("the first device told it used the token")
	}
	now = now.Add(TokenTTL)
	if _, ok := tk.Used(token, two); ok {
		t.Fatal("remembered after its date")
	}
}

// TestPayloadFit: a payload is always made, with the first addresses given
// and what remains of the hubs.
func TestPayloadFit(t *testing.T) {
	p := Payload{Kind: KindPair, Token: make([]byte, TokenSize)}
	p.ID[0] = 1
	long := func(n int, prefix string) (out []string) {
		for i := range n {
			out = append(out, prefix+string(rune('a'+i%26))+strings.Repeat("x", 40)+".example.org:22100")
		}
		return out
	}
	for _, c := range []struct{ addrs, hubs, wantAddrs int }{{1, 0, 1}, {40, 0, maxAddresses}, {3, 40, 3}, {maxAddresses, 40, maxAddresses}} {
		p.Addresses, p.Hubs = long(c.addrs, "addr"), long(c.hubs, "hub")
		fit := p.Fit()
		text, err := fit.Marshal()
		if err != nil {
			t.Fatalf("%d addresses, %d hubs: %v", c.addrs, c.hubs, err)
		}
		back, err := Parse(text)
		if err != nil || len(back.Addresses) != c.wantAddrs || back.Addresses[0] != p.Addresses[0] {
			t.Fatalf("%d addresses, %d hubs: %d addresses kept, %v", c.addrs, c.hubs, len(back.Addresses), err)
		}
		if c.hubs > 0 && len(back.Hubs) > 0 && back.Hubs[0] != p.Hubs[0] {
			t.Fatal("the first hub is not the one kept")
		}
		if len(p.Addresses) != c.addrs || len(p.Hubs) != c.hubs {
			t.Fatal("the payload given was changed")
		}
	}
	// Addresses alone may be too long: the first ones stay.
	p.Addresses, p.Hubs = nil, nil
	for i := range maxAddresses {
		p.Addresses = append(p.Addresses, string(rune('a'+i))+strings.Repeat("y", 240)+":22100")
	}
	text, err := p.Fit().Marshal()
	if err != nil {
		t.Fatal(err)
	}
	if back, err := Parse(text); err != nil || len(back.Addresses) == 0 || back.Addresses[0] != p.Addresses[0] {
		t.Fatalf("%v, %v", back.Addresses, err)
	}
}

// TestAnnounceLongName: a name is cut between two characters. A statement
// with half of one could not be signed, and the device not be paired.
func TestAnnounceLongName(t *testing.T) {
	me, other := newID(t), newID(t)
	for _, name := range []string{strings.Repeat("a", 400), "a" + strings.Repeat("é", 200), strings.Repeat("\U0001F4F1", 90)} {
		st, err := Announce(me, AnnounceInfo{Keys: KeysOf(other), Name: name, Trust: pb.TrustLevel_TRUSTED}, time.Now())
		if err != nil {
			t.Fatalf("%.10s...: %v", name, err)
		}
		if got := st.Body.SubjectName; !strings.HasPrefix(name, got) || !utf8.ValidString(got) || len(got) > maxNameSize || len(got) < maxNameSize-3 {
			t.Fatalf("name of %d bytes announced as %d bytes", len(name), len(got))
		}
	}
}

// TestForgetRevocations: what an untrusted node does with the revocations of
// a device that is paired with it again.
func TestForgetRevocations(t *testing.T) {
	me, a, b := newID(t), newID(t), newID(t)
	g := NewGroup(KeysOf(me))
	g.Record(mustRevoke(t, me, a.ID, time.Now()))
	g.Record(mustRevoke(t, me, b.ID, time.Now()))
	g.Forget(a.ID)
	if g.Revoked(a.ID) || !g.Revoked(b.ID) {
		t.Fatalf("after forgetting those of one device: revoked %v, the other %v", g.Revoked(a.ID), g.Revoked(b.ID))
	}
}
