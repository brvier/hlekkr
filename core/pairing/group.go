package pairing

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"

	"hlekkr/core/identity"
	"hlekkr/core/protocol/pb"
)

// Verdict is the outcome of evaluating a statement (docs/CRYPTO.md §4).
type Verdict int

const (
	// Accepted: valid and new; record it, apply it and relay it.
	Accepted Verdict = iota
	// Known: already recorded, or superseded by a newer statement.
	Known
	// UnknownIssuer: the issuer's keys or trust are not known yet.
	UnknownIssuer
	// UntrustedIssuer: issued by a device known as untrusted: ignored, and
	// reported.
	UntrustedIssuer
	// Invalid: bad signature.
	Invalid
	// Stale: an announcement not newer than a recorded revocation (replay),
	// or a revocation older than a re-introduction.
	Stale
)

func (v Verdict) String() string {
	return [...]string{"accepted", "known", "unknown issuer", "untrusted issuer", "invalid signature", "stale"}[v]
}

// TrustFunc reports how the local device sees another one.
type TrustFunc func(identity.DeviceID) (trusted, known bool)

// Group is the local registry of public keys and accepted statements.
type Group struct {
	me identity.DeviceID

	mu        sync.Mutex
	keys      map[identity.DeviceID]Keys
	announces map[identity.DeviceID]*Statement // latest per subject
	revokes   map[identity.DeviceID]*Statement // latest per subject
}

// NewGroup returns a registry knowing only the local device's keys.
func NewGroup(self Keys) *Group {
	g := &Group{
		me:        self.ID(),
		keys:      map[identity.DeviceID]Keys{},
		announces: map[identity.DeviceID]*Statement{},
		revokes:   map[identity.DeviceID]*Statement{},
	}
	g.keys[g.me] = self
	return g
}

// AddKeys records keys verified by an authenticated session.
func (g *Group) AddKeys(k Keys) identity.DeviceID {
	id := k.ID()
	g.mu.Lock()
	defer g.mu.Unlock()
	g.keys[id] = Keys{Ed25519: bytes.Clone(k.Ed25519), MLDSA: bytes.Clone(k.MLDSA)}
	return id
}

// Keys returns a device's public keys.
func (g *Group) Keys(id identity.DeviceID) (Keys, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	k, ok := g.keys[id]
	return k, ok
}

// newer orders statements about the same subject: issue time, then hash.
func newer(a, b *Statement) bool {
	if a.Body.IssuedAt != b.Body.IssuedAt {
		return a.Body.IssuedAt > b.Body.IssuedAt
	}
	return bytes.Compare(a.Hash[:], b.Hash[:]) > 0
}

// Evaluate checks a statement against the registry and the local view of
// trust. It changes nothing: call Record for an Accepted statement.
func (g *Group) Evaluate(st *Statement, trust TrustFunc) Verdict {
	g.mu.Lock()
	keys, ok := g.keys[st.Issuer]
	g.mu.Unlock()
	if !ok {
		return UnknownIssuer
	}
	if st.Verify(keys) != nil {
		return Invalid
	}
	if st.Issuer != g.me {
		trusted, known := trust(st.Issuer)
		switch {
		case !known:
			return UnknownIssuer
		case !trusted:
			return UntrustedIssuer
		}
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	ann, rev := g.announces[st.Subject], g.revokes[st.Subject]
	if st.IsAnnounce() {
		switch {
		case ann != nil && (ann.Hash == st.Hash || !newer(st, ann)):
			return Known
		case rev != nil && st.Body.IssuedAt <= rev.Body.IssuedAt:
			return Stale
		}
		return Accepted
	}
	switch {
	case rev != nil && (rev.Hash == st.Hash || !newer(st, rev)):
		return Known
	case ann != nil && ann.Body.IssuedAt > st.Body.IssuedAt:
		return Stale
	}
	return Accepted
}

// Record stores an accepted statement; an announcement also registers the
// announced device's keys.
func (g *Group) Record(st *Statement) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if st.IsAnnounce() {
		g.announces[st.Subject] = st
		k := st.SubjectKeys()
		g.keys[st.Subject] = Keys{Ed25519: bytes.Clone(k.Ed25519), MLDSA: bytes.Clone(k.MLDSA)}
		return
	}
	g.revokes[st.Subject] = st
}

// Revoked reports whether a device is revoked: a revocation is recorded and
// no later announcement re-introduced it.
func (g *Group) Revoked(id identity.DeviceID) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	rev := g.revokes[id]
	if rev == nil {
		return false
	}
	ann := g.announces[id]
	return ann == nil || ann.Body.IssuedAt <= rev.Body.IssuedAt
}

// Announcement returns the latest announcement of a device, if any.
func (g *Group) Announcement(id identity.DeviceID) *Statement {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.announces[id]
}

// Statements returns every recorded statement, oldest first, at most
// MaxStatements (the most recent ones).
func (g *Group) Statements() []*pb.SignedStatement {
	g.mu.Lock()
	all := make([]*Statement, 0, len(g.announces)+len(g.revokes))
	for _, s := range g.announces {
		all = append(all, s)
	}
	for _, s := range g.revokes {
		all = append(all, s)
	}
	g.mu.Unlock()
	slices.SortFunc(all, func(a, b *Statement) int {
		if newer(a, b) {
			return 1
		}
		if newer(b, a) {
			return -1
		}
		return 0
	})
	if len(all) > MaxStatements {
		all = all[len(all)-MaxStatements:]
	}
	out := make([]*pb.SignedStatement, len(all))
	for i, s := range all {
		out[i] = s.Signed
	}
	return out
}

// ---------------------------------------------------------------- storage

type storedStatement struct {
	Body []byte `json:"body"`
	Ed   []byte `json:"ed25519"`
	ML   []byte `json:"mldsa"`
}

type stored struct {
	Version    int               `json:"version"`
	Keys       map[string]Keys   `json:"keys"`
	Statements []storedStatement `json:"statements"`
}

// Marshal serializes the registry (keys and statements).
func (g *Group) Marshal() ([]byte, error) {
	s := stored{Version: 1, Keys: map[string]Keys{}}
	g.mu.Lock()
	for id, k := range g.keys {
		s.Keys[id.String()] = k
	}
	g.mu.Unlock()
	for _, ss := range g.Statements() {
		s.Statements = append(s.Statements, storedStatement{Body: ss.Body, Ed: ss.SigEd25519, ML: ss.SigMldsa})
	}
	return json.MarshalIndent(s, "", "  ")
}

// Unmarshal loads a registry written by Marshal. The statements were verified
// when they were accepted; only their structure is checked again.
func (g *Group) Unmarshal(b []byte) error {
	var s stored
	if err := json.Unmarshal(b, &s); err != nil {
		return err
	}
	if s.Version != 1 {
		return fmt.Errorf("group registry: unsupported version %d", s.Version)
	}
	var errs []error
	for idStr, k := range s.Keys {
		id, err := identity.ParseDeviceID(idStr)
		if err != nil || k.ID() != id {
			errs = append(errs, fmt.Errorf("group registry: keys of %q do not match", idStr))
			continue
		}
		g.AddKeys(k)
	}
	for _, ss := range s.Statements {
		st, err := Decode(&pb.SignedStatement{Body: ss.Body, SigEd25519: ss.Ed, SigMldsa: ss.ML})
		if err != nil {
			errs = append(errs, err)
			continue
		}
		g.mu.Lock()
		if st.IsAnnounce() {
			if cur := g.announces[st.Subject]; cur == nil || newer(st, cur) {
				g.announces[st.Subject] = st
			}
		} else if cur := g.revokes[st.Subject]; cur == nil || newer(st, cur) {
			g.revokes[st.Subject] = st
		}
		g.mu.Unlock()
	}
	return errors.Join(errs...)
}
