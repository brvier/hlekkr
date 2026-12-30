package pairing

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"slices"
	"sync"
	"time"

	"hlekkr/core/identity"
)

// TokenTTL is the validity of a pairing token.
const TokenTTL = 5 * time.Minute

// maxTokens bounds the number of simultaneously valid tokens.
const maxTokens = 16

// Grant is what the token's creator decided for the device that redeems it.
type Grant struct {
	// Trust granted to the new device ("trusted" or "untrusted"); only
	// meaningful for KindPair tokens (in the join direction the member
	// decides when adopting).
	Trust string `json:"trust"`
	// Folders to share with the new device.
	Folders []string `json:"folders,omitempty"`
}

type tokenEntry struct {
	kind    Kind
	hash    [32]byte
	expires time.Time
	grant   Grant
	// usedBy is the device that used the token, the zero ID before that.
	usedBy identity.DeviceID
}

// expired: one of the two clocks has reached the date. Before compares the
// monotonic one, which stops while the device sleeps; the wall clock does
// not stop, but somebody may set it back (docs/CRYPTO.md §5).
func (e tokenEntry) expired(now time.Time) bool {
	return !now.Before(e.expires) || !now.Round(0).Before(e.expires.Round(0))
}

// Tokens holds the valid tokens created by this device. Only token hashes are
// kept (docs/CRYPTO.md §5).
type Tokens struct {
	now func() time.Time
	mu  sync.Mutex
	l   []tokenEntry
}

// NewTokens returns an empty token set.
func NewTokens(now func() time.Time) *Tokens {
	if now == nil {
		now = time.Now
	}
	return &Tokens{now: now}
}

func (t *Tokens) prune() {
	now := t.now()
	t.l = slices.DeleteFunc(t.l, func(e tokenEntry) bool { return e.expired(now) })
}

// Create returns a new random token of the given kind.
func (t *Tokens) Create(kind Kind, g Grant) (token []byte, expires time.Time, err error) {
	token = make([]byte, TokenSize)
	if _, err := rand.Read(token); err != nil {
		return nil, time.Time{}, err
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.prune()
	if len(t.l) >= maxTokens {
		t.l = t.l[1:]
	}
	expires = t.now().Add(TokenTTL)
	g.Folders = slices.Clone(g.Folders)
	t.l = append(t.l, tokenEntry{kind: kind, hash: sha256.Sum256(token), expires: expires, grant: g})
	return token, expires, nil
}

// unused: the token still grants something.
func (e tokenEntry) unused() bool { return e.usedBy.IsZero() }

// Active reports whether any token is valid.
func (t *Tokens) Active() bool { return t.Expects(identity.DeviceID{}) }

// Expects reports whether an unknown device may open a pairing session.
func (t *Tokens) Expects(from identity.DeviceID) bool {
	return t.Awaits(KindPair, from) || t.Awaits(KindJoin, from)
}

// Awaits reports whether a device may present a token of one kind: one that is
// valid, or the one it used, whose answer it may not have got.
func (t *Tokens) Awaits(kind Kind, from identity.DeviceID) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.prune()
	return slices.ContainsFunc(t.l, func(e tokenEntry) bool { return e.kind == kind && (e.unused() || e.usedBy == from) })
}

// find returns the entry of a token, nil if there is none. Every entry is
// compared in constant time. Called with t.mu held.
func (t *Tokens) find(token []byte) *tokenEntry {
	h := sha256.Sum256(token)
	t.prune()
	found := -1
	for i, e := range t.l {
		if subtle.ConstantTimeCompare(h[:], e.hash[:]) == 1 {
			found = i
		}
	}
	if found < 0 {
		return nil
	}
	return &t.l[found]
}

// Redeem consumes a valid token for a device and returns its kind and grant.
func (t *Tokens) Redeem(token []byte, by identity.DeviceID) (Kind, Grant, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	e := t.find(token)
	if e == nil || !e.unused() {
		return "", Grant{}, false
	}
	e.usedBy = by
	return e.kind, e.grant, true
}

// Release gives back a token that Redeem consumed for a pairing that was
// then refused for another reason: whoever it is meant for can still use it.
func (t *Tokens) Release(token []byte) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if e := t.find(token); e != nil {
		e.usedBy = identity.DeviceID{}
	}
}

// Used reports whether this very device used the token, and the token's
// kind, as long as it would be valid: a device that did not get the answer
// asks again.
func (t *Tokens) Used(token []byte, by identity.DeviceID) (Kind, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	e := t.find(token)
	if e == nil || e.unused() || e.usedBy != by {
		return "", false
	}
	return e.kind, true
}

// Cancel invalidates every token that was not used yet.
func (t *Tokens) Cancel() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.l = slices.DeleteFunc(t.l, tokenEntry.unused)
}
