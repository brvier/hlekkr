package pairing

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"slices"
	"sync"
	"time"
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
	t.l = slices.DeleteFunc(t.l, func(e tokenEntry) bool { return !now.Before(e.expires) })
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

// Active reports whether any token is valid: while it is, unknown devices
// may open a pairing session.
func (t *Tokens) Active() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.prune()
	return len(t.l) > 0
}

// Redeem consumes a valid token and returns its kind and grant. Every entry
// is compared in constant time.
func (t *Tokens) Redeem(token []byte) (Kind, Grant, bool) {
	h := sha256.Sum256(token)
	t.mu.Lock()
	defer t.mu.Unlock()
	t.prune()
	found := -1
	for i, e := range t.l {
		if subtle.ConstantTimeCompare(h[:], e.hash[:]) == 1 {
			found = i
		}
	}
	if found < 0 {
		return "", Grant{}, false
	}
	e := t.l[found]
	t.l = slices.Delete(t.l, found, found+1)
	return e.kind, e.grant, true
}

// Cancel invalidates every token.
func (t *Tokens) Cancel() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.l = nil
}
