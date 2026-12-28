package pairing

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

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
	// UnknownIssuer: the issuer's keys or trust are not known yet, or the
	// issuer is revoked.
	UnknownIssuer
	// UntrustedIssuer: issued by a device known as untrusted: ignored, and
	// reported.
	UntrustedIssuer
	// Invalid: bad signature.
	Invalid
	// Stale: an announcement that leaves a recorded revocation of its
	// subject out (replay, or pairing made without knowing that revocation),
	// or a revocation the recorded announcement names.
	Stale
	// Incomplete: an announcement that overrides a revocation not recorded
	// yet. Like UnknownIssuer, it may be accepted once that one arrives.
	Incomplete
	// Postdated: dated further ahead of the local clock than MaxClockSkew.
	Postdated
)

func (v Verdict) String() string {
	return [...]string{"accepted", "known", "unknown issuer", "untrusted issuer", "invalid signature", "stale",
		"overrides an unknown revocation", "dated in the future"}[v]
}

// TrustFunc reports how the local device sees another one.
type TrustFunc func(identity.DeviceID) (trusted, known bool)

// Group is the local registry of public keys and accepted statements.
type Group struct {
	me identity.DeviceID

	mu        sync.Mutex
	keys      map[identity.DeviceID]Keys
	announces map[identity.DeviceID]*Statement // one per subject
	// revokes holds, per subject, the latest revocation of each issuer. A
	// subject is revoked while its announcement does not name them all.
	revokes map[identity.DeviceID]map[identity.DeviceID]*Statement
}

// NewGroup returns a registry knowing only the local device's keys.
func NewGroup(self Keys) *Group {
	g := &Group{
		me:        self.ID(),
		keys:      map[identity.DeviceID]Keys{},
		announces: map[identity.DeviceID]*Statement{},
		revokes:   map[identity.DeviceID]map[identity.DeviceID]*Statement{},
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

// HasContents reports whether Unmarshal loaded anything beyond the local
// device's own key. It lets the node distinguish a partially readable registry
// from a wholesale JSON/version failure, which must be preserved for diagnosis.
func (g *Group) HasContents() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	for id := range g.keys {
		if id != g.me {
			return true
		}
	}
	return len(g.announces) != 0 || len(g.revokes) != 0
}

// newer orders two announcements of one subject, or two revocations of one
// subject by one issuer: issue time, then hash.
func newer(a, b *Statement) bool {
	if a.Body.IssuedAt != b.Body.IssuedAt {
		return a.Body.IssuedAt > b.Body.IssuedAt
	}
	return bytes.Compare(a.Hash[:], b.Hash[:]) > 0
}

// revokedLocked: a recorded revocation of id is not named by its recorded
// announcement. Called with g.mu held.
func (g *Group) revokedLocked(id identity.DeviceID) bool {
	ann := g.announces[id]
	for _, r := range g.revokes[id] {
		if ann == nil || !ann.Names(r.Hash) {
			return true
		}
	}
	return false
}

// voidLocked: the statements id issued stopped counting, id being revoked
// (docs/CRYPTO.md §4). The local device's own statements always count here.
func (g *Group) voidLocked(id identity.DeviceID) bool {
	return id != g.me && g.revokedLocked(id)
}

// Evaluate checks a statement against the registry, the local view of trust
// and the local clock (docs/CRYPTO.md §4). It changes nothing: call Record
// for an Accepted statement.
func (g *Group) Evaluate(st *Statement, trust TrustFunc, now time.Time) Verdict {
	g.mu.Lock()
	keys, ok := g.keys[st.Issuer]
	void := g.voidLocked(st.Issuer)
	g.mu.Unlock()
	if !ok || void {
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
	postdated := st.Body.IssuedAt > now.Add(MaxClockSkew).Unix()
	g.mu.Lock()
	defer g.mu.Unlock()
	ann, revs := g.announces[st.Subject], g.revokes[st.Subject]
	if !st.IsAnnounce() {
		cur := revs[st.Issuer]
		switch {
		case cur != nil && cur.Hash == st.Hash:
			return Known
		case postdated:
			return Postdated
		case cur != nil && !newer(st, cur):
			return Known
		case ann != nil && ann.Names(st.Hash):
			// Only an announcement that names this very revocation
			// overrides it: no date decides between the two.
			return Stale
		}
		return Accepted
	}
	switch {
	case ann != nil && ann.Hash == st.Hash:
		return Known
	case postdated:
		return Postdated
	}
	recorded := make(map[[32]byte]bool, len(revs))
	for _, r := range revs {
		if !st.Names(r.Hash) {
			return Stale
		}
		recorded[r.Hash] = true
	}
	for _, h := range st.Body.Supersedes {
		if !recorded[[32]byte(h)] {
			return Incomplete
		}
	}
	// The recorded announcement gives way when it leaves a revocation out
	// (the subject is revoked) or when its issuer was revoked. Otherwise
	// the date decides.
	if ann != nil && !g.revokedLocked(st.Subject) && !g.voidLocked(ann.Issuer) && !newer(st, ann) {
		return Known
	}
	return Accepted
}

// Record stores an accepted statement; an announcement also registers the
// announced device's keys.
func (g *Group) Record(st *Statement) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.put(st)
	if st.IsAnnounce() {
		k := st.SubjectKeys()
		g.keys[st.Subject] = Keys{Ed25519: bytes.Clone(k.Ed25519), MLDSA: bytes.Clone(k.MLDSA)}
	}
	g.sweepLocked()
}

// put stores a statement in its slot. Called with g.mu held.
func (g *Group) put(st *Statement) {
	if st.IsAnnounce() {
		g.announces[st.Subject] = st
		return
	}
	if g.revokes[st.Subject] == nil {
		g.revokes[st.Subject] = map[identity.DeviceID]*Statement{}
	}
	g.revokes[st.Subject][st.Issuer] = st
}

// sweepLocked deletes the revocations issued by revoked devices that no
// longer need to be kept: those the announcement of their subject names,
// those a revocation by a device that still counts took over, and those of
// the local device (the others take them over if they hold them). What
// remains of a revoked issuer is an orphan, to be taken over
// (docs/CRYPTO.md §4). Called with g.mu held.
func (g *Group) sweepLocked() {
	for again := true; again; {
		again = false
		for subject, revs := range g.revokes {
			ann := g.announces[subject]
			for issuer, r := range revs {
				if !g.voidLocked(issuer) {
					continue
				}
				gone := subject == g.me || (ann != nil && ann.Names(r.Hash))
				for other, o := range revs {
					if gone {
						break
					}
					gone = other != issuer && !g.voidLocked(other) && o.Names(r.Hash)
				}
				if gone {
					delete(revs, issuer)
					// Deleting may change who is revoked, hence which
					// statements still count.
					again = true
				}
			}
			if len(revs) == 0 {
				delete(g.revokes, subject)
			}
		}
	}
}

// maxTakeOver bounds the devices one call of TakeOver handles: what is left
// waits for the next call.
const maxTakeOver = 256

// orphansLocked returns, per subject, the hashes of the revocations in
// effect whose issuer is revoked, or is also. Called with g.mu held.
func (g *Group) orphansLocked(also identity.DeviceID) map[identity.DeviceID][][]byte {
	out := map[identity.DeviceID][][]byte{}
	for subject, revs := range g.revokes {
		ann := g.announces[subject]
		if subject == g.me {
			continue
		}
		for issuer, r := range revs {
			if issuer == g.me || (ann != nil && ann.Names(r.Hash)) || (issuer != also && !g.voidLocked(issuer)) {
				continue
			}
			out[subject] = append(out[subject], r.Hash[:])
		}
		if len(out) >= maxTakeOver {
			break
		}
	}
	return out
}

// Revoked reports whether a device is revoked: a revocation is recorded that
// the recorded announcement of the device does not override.
func (g *Group) Revoked(id identity.DeviceID) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.revokedLocked(id)
}

// Announce signs the announcement of a device paired on this one: it names
// every recorded revocation of that device, which reintroduces it. For a
// device that is only described to the group, use Refresh.
func (g *Group) Announce(id *identity.Identity, a AnnounceInfo, now time.Time) (*Statement, error) {
	subject := a.Keys.ID()
	g.mu.Lock()
	a.Supersedes = nil
	for _, r := range g.revokes[subject] {
		a.Supersedes = append(a.Supersedes, r.Hash[:])
	}
	now = g.afterAnnouncementLocked(subject, now)
	g.mu.Unlock()
	if len(a.Supersedes) > MaxSupersedes {
		return nil, fmt.Errorf("device %s was revoked by more than %d devices: revoke first those that should not count",
			subject.Short(), MaxSupersedes)
	}
	slices.SortFunc(a.Supersedes, bytes.Compare)
	return Announce(id, a, now)
}

// afterAnnouncementLocked returns the date of a new announcement of
// subject: now, or the second that follows the recorded announcement when
// that one stands (subject not revoked, issuer still counting) and is not
// earlier than now. An announcement too far ahead to follow is not followed:
// the new one would be refused as well. Called with g.mu held.
func (g *Group) afterAnnouncementLocked(subject identity.DeviceID, now time.Time) time.Time {
	cur := g.announces[subject]
	if cur == nil || g.revokedLocked(subject) || g.voidLocked(cur.Issuer) || cur.Body.IssuedAt < now.Unix() {
		return now
	}
	if next := time.Unix(cur.Body.IssuedAt+1, 0); !next.After(now.Add(MaxClockSkew / 2)) {
		return next
	}
	return now
}

// Refresh signs a new announcement of a device this one knows, when none is
// recorded or when the recorded one no longer serves a newcomer: issued by
// a revoked device, or naming a revocation that is not recorded any more.
// With own, also when the recorded one is another device's: a device that
// trusts this one only can then verify it (docs/CRYPTO.md §5). It returns
// nil when there is nothing to do, and never announces a revoked device: it
// names what the previous announcement named, nothing else.
func (g *Group) Refresh(id *identity.Identity, a AnnounceInfo, now time.Time, own bool) (*Statement, error) {
	subject := a.Keys.ID()
	g.mu.Lock()
	cur := g.announces[subject]
	if g.revokedLocked(subject) || (cur != nil && !g.voidLocked(cur.Issuer) && !g.danglingLocked(cur) &&
		(!own || cur.Issuer == g.me)) {
		g.mu.Unlock()
		return nil, nil
	}
	a.Supersedes = nil
	for _, r := range g.revokes[subject] {
		a.Supersedes = append(a.Supersedes, r.Hash[:])
	}
	at := g.afterAnnouncementLocked(subject, now)
	// A recorded announcement that stands only gives way to a later one.
	stuck := cur != nil && !g.voidLocked(cur.Issuer) && at.Unix() <= cur.Body.IssuedAt
	g.mu.Unlock()
	if stuck || len(a.Supersedes) > MaxSupersedes {
		return nil, nil
	}
	slices.SortFunc(a.Supersedes, bytes.Compare)
	return Announce(id, a, at)
}

// danglingLocked: the announcement names a revocation that is not recorded.
// Called with g.mu held.
func (g *Group) danglingLocked(ann *Statement) bool {
	revs := g.revokes[ann.Subject]
	for _, h := range ann.Body.Supersedes {
		found := false
		for _, r := range revs {
			if found = bytes.Equal(h, r.Hash[:]); found {
				break
			}
		}
		if !found {
			return true
		}
	}
	return false
}

// Revoke signs the revocation of a device. It takes over the revocations of
// that device left by revoked issuers.
func (g *Group) Revoke(id *identity.Identity, subject identity.DeviceID, now time.Time) (*Statement, error) {
	g.mu.Lock()
	names := g.orphansLocked(identity.DeviceID{})[subject]
	now = g.afterRevocationLocked(subject, now)
	g.mu.Unlock()
	return Revoke(id, subject, now, capNames(names))
}

// TakeOver signs this device's own revocation of every device left revoked
// by a revoked issuer only, or by the issuer given (about to be revoked
// here), and records them. Each names the revocations it replaces, which
// are deleted as soon as their issuer is revoked (docs/CRYPTO.md §4).
func (g *Group) TakeOver(id *identity.Identity, also identity.DeviceID, now time.Time) ([]*Statement, error) {
	var made []*Statement
	// Each pass names at most MaxSupersedes revocations per device.
	for range 1 + MaxStatements/MaxSupersedes {
		g.mu.Lock()
		orphans := g.orphansLocked(also)
		g.mu.Unlock()
		if len(orphans) == 0 {
			break
		}
		for subject, names := range orphans {
			g.mu.Lock()
			at := g.afterRevocationLocked(subject, now)
			g.mu.Unlock()
			st, err := Revoke(id, subject, at, capNames(names))
			if err != nil {
				return made, err
			}
			g.Record(st)
			made = append(made, st)
		}
		if !also.IsZero() {
			break // they are deleted once also is revoked, not before
		}
	}
	return made, nil
}

func capNames(names [][]byte) [][]byte {
	slices.SortFunc(names, bytes.Compare)
	if len(names) > MaxSupersedes {
		names = names[:MaxSupersedes]
	}
	return names
}

// afterRevocationLocked returns now, or the second that follows this
// device's recorded revocation of subject if now is not later: a new one
// must replace it. No other statement, and no other device's clock, moves
// the date of a revocation. Called with g.mu held.
func (g *Group) afterRevocationLocked(subject identity.DeviceID, now time.Time) time.Time {
	if own := g.revokes[subject][g.me]; own != nil && own.Body.IssuedAt >= now.Unix() {
		return time.Unix(own.Body.IssuedAt+1, 0)
	}
	return now
}

// Announcement returns the latest announcement of a device, if any.
func (g *Group) Announcement(id identity.DeviceID) *Statement {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.announces[id]
}

// all returns every recorded statement, revocations first, each kind oldest
// first.
func (g *Group) all() (revokes, announces []*Statement) {
	g.mu.Lock()
	for _, s := range g.announces {
		announces = append(announces, s)
	}
	for _, byIssuer := range g.revokes {
		for _, s := range byIssuer {
			revokes = append(revokes, s)
		}
	}
	g.mu.Unlock()
	oldestFirst := func(a, b *Statement) int {
		switch {
		case newer(a, b):
			return 1
		case newer(b, a):
			return -1
		}
		return 0
	}
	slices.SortFunc(revokes, oldestFirst)
	slices.SortFunc(announces, oldestFirst)
	return revokes, announces
}

// Statements returns the recorded statements to describe the group to a
// peer: at most MaxStatements, every revocation first, then the most recent
// announcements. A flood of announcements never pushes a revocation out.
func (g *Group) Statements() []*pb.SignedStatement {
	return g.StatementsMax(MaxStatements, 0)
}

// StatementsMax is Statements with a bound on their number and, if size is
// not zero, on the sum of their sizes.
func (g *Group) StatementsMax(count, size int) []*pb.SignedStatement {
	revokes, announces := g.all()
	if len(revokes) > count {
		revokes = revokes[len(revokes)-count:]
	}
	if len(announces) > count-len(revokes) {
		announces = announces[len(announces)-(count-len(revokes)):]
	}
	var out []*pb.SignedStatement
	used := 0
	fits := func(s *Statement) bool {
		used += len(s.Signed.Body) + len(s.Signed.SigEd25519) + len(s.Signed.SigMldsa) + 16
		return size == 0 || used <= size
	}
	for _, s := range revokes {
		if !fits(s) {
			return out
		}
		out = append(out, s.Signed)
	}
	// The most recent announcements that fit, still oldest first.
	first := len(announces)
	for first > 0 && fits(announces[first-1]) {
		first--
	}
	for _, s := range announces[first:] {
		out = append(out, s.Signed)
	}
	return out
}

// Revalidate checks the persisted registry against the current local trust
// view. It removes statements whose issuer is unknown or untrusted and whose
// keys or signatures are invalid. Keys are retained for known devices and for
// subjects of retained announcements; other persisted keys are discarded.
// Existing revocation relationships are otherwise preserved, including the
// orphan revocations used for takeover. Clock-based postdate rejection stays
// in Evaluate: deleting a valid statement because the local clock is behind
// would destroy revocation or reintroduction history.
//
// The trust callback is called without g.mu held. The optional historical
// callback identifies a device known in an earlier registry but no longer in
// the current configuration and still revoked: its existing revocations and
// keys are retained for the protocol's takeover, while unknown devices are
// still discarded. Concurrent registry updates are not overwritten: an entry
// changed since the snapshot is left alone. The returned error reports
// malformed entries; untrusted entries are simply removed. changed reports
// whether the in-memory registry was modified.
func (g *Group) Revalidate(trust TrustFunc, historical ...func(identity.DeviceID) bool) (changed bool, err error) {
	type trustResult struct {
		trusted, known bool
	}
	g.mu.Lock()
	keys := make(map[identity.DeviceID]Keys, len(g.keys))
	for id, k := range g.keys {
		keys[id] = Keys{Ed25519: bytes.Clone(k.Ed25519), MLDSA: bytes.Clone(k.MLDSA)}
	}
	var statements []*Statement
	for _, st := range g.announces {
		statements = append(statements, st)
	}
	for _, byIssuer := range g.revokes {
		for _, st := range byIssuer {
			statements = append(statements, st)
		}
	}
	me := g.me
	g.mu.Unlock()
	var historicalIssuer func(identity.DeviceID) bool
	if len(historical) != 0 {
		historicalIssuer = historical[0]
	}

	trustCache := make(map[identity.DeviceID]trustResult, len(keys))
	lookupTrust := func(id identity.DeviceID) trustResult {
		if id == me {
			return trustResult{trusted: true, known: true}
		}
		if result, ok := trustCache[id]; ok {
			return result
		}
		result := trustResult{}
		if trust != nil {
			result.trusted, result.known = trust(id)
		}
		trustCache[id] = result
		return result
	}

	keep := make(map[*Statement]bool, len(statements))
	var errs []error
	for _, st := range statements {
		issuerKeys, ok := keys[st.Issuer]
		if !ok {
			errs = append(errs, fmt.Errorf("group registry: statement issuer %s has no keys", st.Issuer.Short()))
			continue
		}
		if err := st.Verify(issuerKeys); err != nil {
			errs = append(errs, fmt.Errorf("group registry: statement signature: %w", err))
			continue
		}
		if st.Issuer != me {
			result := lookupTrust(st.Issuer)
			isHistorical := historicalIssuer != nil && historicalIssuer(st.Issuer)
			if !isHistorical && (!result.known || !result.trusted) {
				continue
			}
		}
		keep[st] = true
	}

	// A known device's key may have come from an authenticated session even
	// when all of its statements are no longer acceptable. An unknown key is
	// useful only as the subject of a retained announcement.
	required := make(map[identity.DeviceID]bool, len(keys))
	required[me] = true
	for id := range keys {
		if lookupTrust(id).known || (historicalIssuer != nil && historicalIssuer(id)) {
			required[id] = true
		}
	}
	for st := range keep {
		if st.IsAnnounce() {
			required[st.Subject] = true
		}
	}

	g.mu.Lock()
	defer g.mu.Unlock()
	for _, st := range statements {
		if keep[st] {
			continue
		}
		if st.IsAnnounce() {
			if g.announces[st.Subject] == st {
				delete(g.announces, st.Subject)
				changed = true
			}
			continue
		}
		if byIssuer := g.revokes[st.Subject]; byIssuer != nil && byIssuer[st.Issuer] == st {
			delete(byIssuer, st.Issuer)
			if len(byIssuer) == 0 {
				delete(g.revokes, st.Subject)
			}
			changed = true
		}
	}
	for id, old := range keys {
		if required[id] {
			continue
		}
		current, ok := g.keys[id]
		if ok && bytes.Equal(current.Ed25519, old.Ed25519) && bytes.Equal(current.MLDSA, old.MLDSA) {
			delete(g.keys, id)
			changed = true
		}
	}
	// Unmarshal stores announcement subjects' keys from the key map. Restore
	// them from the signed announcement when an old/corrupt file omitted them.
	for st := range keep {
		if !st.IsAnnounce() || g.announces[st.Subject] != st {
			continue
		}
		k := st.SubjectKeys()
		if current, ok := g.keys[st.Subject]; !ok || !bytes.Equal(current.Ed25519, k.Ed25519) || !bytes.Equal(current.MLDSA, k.MLDSA) {
			g.keys[st.Subject] = Keys{Ed25519: bytes.Clone(k.Ed25519), MLDSA: bytes.Clone(k.MLDSA)}
			changed = true
		}
	}
	countRevokes := func() int {
		count := 0
		for _, byIssuer := range g.revokes {
			count += len(byIssuer)
		}
		return count
	}
	beforeKeys, beforeAnnounces, beforeRevokes := len(g.keys), len(g.announces), countRevokes()
	g.sweepLocked()
	if len(g.keys) != beforeKeys || len(g.announces) != beforeAnnounces || countRevokes() != beforeRevokes {
		changed = true
	}
	return changed, errors.Join(errs...)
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
	// Every statement: nothing recorded is ever left out of the file.
	revokes, announces := g.all()
	for _, st := range append(revokes, announces...) {
		ss := st.Signed
		s.Statements = append(s.Statements, storedStatement{Body: ss.Body, Ed: ss.SigEd25519, ML: ss.SigMldsa})
	}
	return json.MarshalIndent(s, "", "  ")
}

// Unmarshal loads a registry written by Marshal. Statement structure and
// signatures are checked again with the reloaded keys; trust is evaluated by
// the node when the statements are applied.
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
		keys, ok := g.Keys(st.Issuer)
		if !ok {
			errs = append(errs, fmt.Errorf("group registry: statement issuer %s has no keys", st.Issuer.Short()))
			continue
		}
		if err := st.Verify(keys); err != nil {
			errs = append(errs, fmt.Errorf("group registry: statement signature: %w", err))
			continue
		}
		g.mu.Lock()
		cur := g.announces[st.Subject]
		if !st.IsAnnounce() {
			cur = g.revokes[st.Subject][st.Issuer]
		}
		if cur == nil || newer(st, cur) {
			g.put(st)
		}
		g.mu.Unlock()
	}
	g.mu.Lock()
	g.sweepLocked()
	g.mu.Unlock()
	return errors.Join(errs...)
}
