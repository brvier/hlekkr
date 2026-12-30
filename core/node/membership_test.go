package node

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"hlekkr/core/config"
	"hlekkr/core/identity"
	"hlekkr/core/model"
	"hlekkr/core/pairing"
	"hlekkr/core/protocol/pb"
	"hlekkr/core/transport"
	"hlekkr/core/vault"
)

// groupSim runs the membership code of real nodes without a network: the
// nodes are never started, and the test decides who meets whom, and when.
type groupSim struct {
	t     testing.TB
	now   time.Time
	nodes []*simNode
	log   []string
}

type simNode struct {
	*Node
	name  string
	opts  Options
	ahead time.Duration // how far its clock is ahead
}

// newGroupSim makes one node per name, not paired yet. A name that starts
// with "U" is an untrusted node.
func newGroupSim(t testing.TB, names ...string) *groupSim {
	t.Helper()
	s := &groupSim{t: t, now: time.Unix(1_800_000_000, 0)}
	for _, name := range names {
		dir := t.TempDir()
		paths := config.Paths{ConfigFile: filepath.Join(dir, "config.toml"), StateDir: filepath.Join(dir, "state")}
		off := false
		cfg := &config.Config{Device: config.Device{Name: name, Listen: []string{}, LocalDiscovery: &off}}
		if err := cfg.Save(paths.ConfigFile); err != nil {
			t.Fatal(err)
		}
		sn := &simNode{name: name}
		sn.opts = Options{Paths: paths, Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
			Now: func() time.Time { return s.now.Add(sn.ahead) }}
		n, err := New(sn.opts)
		if err != nil {
			t.Fatal(err)
		}
		sn.Node = n
		s.nodes = append(s.nodes, sn)
	}
	return s
}

// newGroup makes nodes that the first one paired, and that all know each
// other.
func newGroup(t testing.TB, names ...string) *groupSim {
	t.Helper()
	s := newGroupSim(t, names...)
	for _, n := range s.nodes[1:] {
		s.pair(s.nodes[0].name, n.name)
	}
	s.settle()
	return s
}

func (s *groupSim) logf(format string, args ...any) {
	s.log = append(s.log, fmt.Sprintf(format, args...))
}

func (s *groupSim) node(name string) *simNode {
	s.t.Helper()
	for _, n := range s.nodes {
		if n.name == name {
			return n
		}
	}
	s.t.Fatalf("no node %s", name)
	return nil
}

func (s *groupSim) nameOf(id identity.DeviceID) string {
	for _, n := range s.nodes {
		if n.ID() == id {
			return n.name
		}
	}
	return id.Short()
}

// trustOf is the trust level a node is paired with.
func (n *simNode) trustOf() model.Trust {
	if strings.HasPrefix(n.name, "U") {
		return model.Untrusted
	}
	return model.Trusted
}

// declare is the part of a pairing that signs: an announcement of dev, which
// names the revocations of it held here.
func (n *simNode) declare(t testing.TB, dev *simNode, trust model.Trust) {
	t.Helper()
	keys := pairing.KeysOf(dev.id)
	n.group.AddKeys(keys)
	st, err := n.group.Announce(n.id, pairing.AnnounceInfo{Keys: keys, Name: dev.name, Trust: trustToPB(trust)}, n.now())
	if err != nil {
		t.Fatal(err)
	}
	if err := n.addPeerConfig(config.Peer{ID: dev.ID().String(), Name: dev.name, Trust: trust.String()}); err != nil {
		t.Fatal(err)
	}
	n.groupMu.Lock()
	n.group.Record(st)
	n.settleGroup(true)
	n.groupMu.Unlock()
	n.saveGroup()
}

// pair brings dev into member's group, as an explicit pairing does.
func (s *groupSim) pair(member, dev string) { s.pairAs(member, dev, s.node(dev).trustOf()) }

func (s *groupSim) pairAs(member, dev string, trust model.Trust) {
	s.t.Helper()
	s.now = s.now.Add(time.Minute)
	s.logf("%s pairs %s (%s)", member, dev, trust)
	m, d := s.node(member), s.node(dev)
	m.hearRemoval(d.ID(), d.removal())
	m.declare(s.t, d, trust)
	// As joinMember does.
	keys := pairing.KeysOf(m.id)
	d.changeGroup(m.ID(), m.name, d.heardFrom(transport.Peer{ID: m.ID(), EdPublic: keys.Ed25519, MLPublic: keys.MLDSA}, m.group.Statements()))
	d.hearRemoval(m.ID(), m.group.Statements())
	if trust == model.Untrusted {
		// A node signs nothing.
		d.group.AddKeys(keys)
		if err := d.addPeerConfig(config.Peer{ID: m.ID().String(), Name: m.name, Trust: "trusted"}); err != nil {
			s.t.Fatal(err)
		}
		if d.group.Revoked(m.ID()) {
			d.group.Forget(m.ID())
		}
	} else {
		d.declare(s.t, m, model.Trusted)
	}
	d.handleStatements(m.ID(), m.group.Statements())
}

func (s *groupSim) revoke(by, dev string) {
	s.t.Helper()
	s.now = s.now.Add(time.Hour)
	s.logf("%s revokes %s", by, dev)
	if err := s.node(by).RevokePeer(s.node(dev).ID()); err != nil {
		s.t.Fatal(err)
	}
}

// restart loads a node again from its files, as a daemon does.
func (s *groupSim) restart(name string) {
	s.t.Helper()
	s.logf("%s restarts", name)
	sn := s.node(name)
	sn.saveState()
	sn.saveGroup()
	n, err := New(sn.opts)
	if err != nil {
		s.t.Fatal(err)
	}
	sn.Node = n
	n.revalidateGroup()
	n.followRegistry()
}

func (n *simNode) holds(dev *simNode) bool { return n.model.IsKnown(dev.ID()) }

// linked: the two nodes would accept a session with each other.
func linked(a, b *simNode) bool {
	return a.holds(b) && b.holds(a) && !a.group.Revoked(b.ID()) && !b.group.Revoked(a.ID())
}

func (n *simNode) fingerprint() string {
	var hs []string
	for _, ss := range n.group.Statements() {
		h := sha256.Sum256(ss.Body)
		hs = append(hs, string(h[:]))
	}
	slices.Sort(hs)
	return strings.Join(hs, "")
}

// exchange is what a session between two nodes does with statements. It
// reports whether one of them learned something.
func (s *groupSim) exchange(a, b *simNode) bool {
	if a == b || !linked(a, b) {
		return false
	}
	before := a.fingerprint() + b.fingerprint()
	a.announceKnown(false)
	b.announceKnown(false)
	fromA, fromB := a.group.Statements(), b.group.Statements()
	b.handleStatements(a.ID(), fromA)
	a.handleStatements(b.ID(), fromB)
	b.described(a.ID(), fromA)
	a.described(b.ID(), fromB)
	b.followGroup()
	a.followGroup()
	return before != a.fingerprint()+b.fingerprint()
}

// meet makes the pairs given ("A-B") exchange, three times in turn.
func (s *groupSim) meet(pairs ...string) {
	s.t.Helper()
	s.logf("  %s", strings.Join(pairs, " "))
	for range 3 {
		for _, p := range pairs {
			a, b, _ := strings.Cut(p, "-")
			s.exchange(s.node(a), s.node(b))
		}
	}
}

// settle makes every pair of nodes that accept each other exchange until
// nothing moves.
func (s *groupSim) settle() {
	s.t.Helper()
	for round := 0; ; round++ {
		moved := false
		for i, a := range s.nodes {
			for _, b := range s.nodes[i+1:] {
				moved = s.exchange(a, b) || moved
			}
		}
		if !moved {
			return
		}
		if round > 40 {
			s.t.Fatalf("the group never settles\n%s\n%s", strings.Join(s.log, "\n"), s.dump())
		}
	}
}

func (s *groupSim) dump() string {
	var b strings.Builder
	for _, n := range s.nodes {
		var known, revoked, sts []string
		for _, o := range s.nodes {
			if d, ok := n.model.Device(o.ID()); ok {
				x := o.name
				if d.Trust == model.Untrusted {
					x += "(untrusted)"
				}
				known = append(known, x)
			}
			if n.group.Revoked(o.ID()) {
				revoked = append(revoked, o.name)
			}
		}
		for _, ss := range n.group.Statements() {
			st, err := pairing.Decode(ss)
			if err != nil {
				s.t.Fatal(err)
			}
			kind := "revokes"
			if st.IsAnnounce() {
				kind = "announces"
			}
			sts = append(sts, fmt.Sprintf("%s %s %s (%x names %d)", s.nameOf(st.Issuer), kind, s.nameOf(st.Subject), st.Hash[:2], len(st.Body.Supersedes)))
		}
		fmt.Fprintf(&b, "%s knows %v, holds %v revoked\n    %s\n", n.name, known, revoked, strings.Join(sts, "\n    "))
	}
	return b.String()
}

// torn: n is an untrusted node, and the trusted devices it knows do not all
// accept it and each other, or it knows none any more. It signs nothing that
// could bring them together, and cannot agree with all of them.
func (s *groupSim) torn(n *simNode) bool {
	if n.trustOf() == model.Trusted {
		return false
	}
	var trusted []*simNode
	for _, o := range s.nodes {
		if d, ok := n.model.Device(o.ID()); ok && d.Trust == model.Trusted {
			trusted = append(trusted, o)
		}
	}
	for i, a := range trusted {
		if !linked(n, a) || slices.ContainsFunc(trusted[i+1:], func(b *simNode) bool { return !linked(a, b) }) {
			return true
		}
	}
	return len(trusted) == 0
}

// disagreements lists what two nodes that accept each other do not see alike.
func (s *groupSim) disagreements() []string {
	var out []string
	for i, a := range s.nodes {
		for _, b := range s.nodes[i+1:] {
			if !linked(a, b) || s.torn(a) || s.torn(b) {
				continue
			}
			for _, d := range s.nodes {
				if d != a && d != b && a.holds(d) != b.holds(d) {
					out = append(out, fmt.Sprintf("about %s, %s says member %v, revoked %v; %s says member %v, revoked %v", d.name,
						a.name, a.holds(d), a.group.Revoked(d.ID()), b.name, b.holds(d), b.group.Revoked(d.ID())))
				}
			}
		}
	}
	return out
}

// members checks who a node syncs with.
func (s *groupSim) members(name string, want ...string) {
	s.t.Helper()
	var got []string
	n := s.node(name)
	for _, o := range s.nodes {
		if o != n && n.holds(o) {
			got = append(got, o.name)
		}
	}
	if !slices.Equal(got, want) {
		s.t.Fatalf("%s syncs with %v, want %v\n%s\n%s", name, got, want, strings.Join(s.log, "\n"), s.dump())
	}
}

func (n *simNode) problem(kind string, dev *simNode) *Problem {
	for _, p := range n.Status().Problems {
		if p.Kind == kind && p.Source == "" && (dev == nil || p.Device == dev.ID().String()) {
			return &p
		}
	}
	return nil
}

// Two devices that revoked each other are both out, whoever heard of which
// revocation first, until one of them is paired again: a stolen device must
// not stay in by revoking the one that removes it.
func TestMutualRevocationsAgree(t *testing.T) {
	s := newGroup(t, "A", "B", "C", "D")
	// B is stolen. A removes it, B removes A: C and D hear of one each.
	s.revoke("A", "B")
	s.meet("A-C")
	s.revoke("B", "A")
	s.meet("B-D")
	s.settle()
	s.members("C", "D")
	s.members("D", "C")
	for _, name := range []string{"C", "D"} {
		if s.node(name).problem("revocation-conflict", nil) == nil {
			t.Errorf("%s says nothing of the two devices that revoked each other", name)
		}
	}
	// A new pairing brings one of them back, for everyone.
	s.pair("C", "A")
	s.settle()
	s.members("A", "C", "D")
	s.members("C", "A", "D")
	s.members("D", "A", "C")
	for _, name := range []string{"C", "D"} {
		if p := s.node(name).problem("revocation-conflict", nil); p != nil {
			t.Errorf("%s still warns once the conflict is settled: %s", name, p.Message)
		}
	}
}

// A stolen device that a member keeps because it was reached first cannot
// drag the device that revoked it out when it is removed there as well.
func TestRemovingAStolenDeviceKeepsTheOthers(t *testing.T) {
	s := newGroup(t, "A", "B", "C", "D")
	s.revoke("B", "C") // the thief acts first
	s.meet("B-D")
	s.revoke("A", "B")
	s.settle()
	// The revocation of C stands (B counted when it signed it), and says so
	// where it was taken over.
	s.members("A", "D")
	s.members("D", "A")
	if s.node("D").problem("revocation-kept", s.node("C")) == nil {
		t.Errorf("nothing tells that C stays out: %+v", s.node("D").Status().Problems)
	}
	s.pair("A", "C")
	s.settle()
	s.members("A", "C", "D")
	s.members("D", "A", "C")
	if p := s.node("D").problem("revocation-kept", nil); p != nil {
		t.Errorf("still shown once C is back: %s", p.Message)
	}
}

// TestBackWhileBeingRemoved: a removed device is paired again, and that is
// heard while it is still being removed here, which takes the time of a few
// writes. It is a member, for this device too, and still is after a restart.
func TestBackWhileBeingRemoved(t *testing.T) {
	for _, name := range []string{"C", "U"} {
		for _, restart := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, restart %v", name, restart), func(t *testing.T) {
				s := newGroup(t, "A", "B", name)
				a, b, c := s.node("A"), s.node("B"), s.node(name)
				s.revoke("B", "A")
				c.hear(b.ID(), b.group.Statements())
				if !c.leaving(a.ID()) {
					t.Fatalf("setup: %s keeps A\n%s", name, s.dump())
				}
				s.pair("B", "A")

				// The removal waits in the middle, before it saves the state.
				c.stateSaveMu.Lock()
				c.mu.Lock()
				c.discovered[a.ID()] = nil
				c.mu.Unlock()
				done := make(chan struct{})
				go func() {
					defer close(done)
					c.groupMu.Lock()
					defer c.groupMu.Unlock()
					c.dropRevoked(a.ID(), nil)
				}()
				waitFor(t, "the removal under way", 10*time.Second, func() bool {
					c.mu.Lock()
					defer c.mu.Unlock()
					_, there := c.discovered[a.ID()]
					return !there
				})
				c.hear(b.ID(), b.group.Statements())
				c.stateSaveMu.Unlock()
				<-done
				if restart {
					s.restart(name)
				}
				s.settle()
				s.members("A", "B", name)
				s.members(name, "A", "B")
			})
		}
	}
}

// A member that was away while a revocation was lifted, and its issuer
// removed, comes back with that revocation: the device stays a member.
func TestReturningMemberKeepsAPairing(t *testing.T) {
	for _, away := range []string{"D", "U"} {
		t.Run(away, func(t *testing.T) {
			s := newGroup(t, "A", "B", "C", away, "X")
			s.revoke("C", "X")
			s.settle()
			s.pair("A", "X")
			s.meet("A-B", "A-C", "A-X", "B-C")
			s.revoke("B", "C")
			s.meet("A-B", "A-X", "B-X")
			s.now = s.now.Add(30 * 24 * time.Hour)
			s.settle()
			s.members("A", "B", away, "X")
			s.members(away, "A", "B", "X")
		})
	}
}

// A pairing made on one member while another one, which has not heard of it,
// removes the issuer of the revocation it lifts.
func TestTakeoverDoesNotUndoAPairing(t *testing.T) {
	s := newGroup(t, "A", "B", "C", "X")
	s.revoke("C", "X")
	s.settle()
	s.pair("A", "X")
	s.revoke("B", "C") // B takes the revocation of X over
	s.settle()
	s.members("A", "B", "X")
	s.members("B", "A", "X")
	s.members("X", "A", "B")
}

// A revocation that only an untrusted node heard, by a device removed since:
// the node signs nothing, and follows the members in the end.
func TestNodeFollowsTheMembers(t *testing.T) {
	s := newGroup(t, "A", "C", "D", "U")
	s.revoke("A", "D")
	s.meet("A-U")
	s.revoke("C", "A")
	s.settle()
	s.members("C", "D", "U")
	s.members("U", "C", "D")
}

// Revocations outlive their issuer: it left the configuration, or it was
// paired again as an untrusted node.
func TestRevocationsOutliveTheirIssuer(t *testing.T) {
	t.Run("missing from the configuration", func(t *testing.T) {
		s := newGroup(t, "A", "B", "X")
		a := s.node("A")
		old := &config.Config{Device: a.Config().Device, Peers: a.Config().Peers} // it knows B and X
		old.Peers = slices.DeleteFunc(old.Peers, func(p config.Peer) bool { return p.Name == "B" })
		s.revoke("B", "X")
		s.settle()
		s.members("A", "B")
		// An older configuration is put back: X is in it, B is not.
		a.saveState()
		a.saveGroup()
		if err := errors.Join(os.Remove(a.paths.ConfigFile), old.Save(a.paths.ConfigFile)); err != nil {
			t.Fatal(err)
		}
		s.restart("A")
		s.members("A")
		if !a.group.Revoked(s.node("X").ID()) {
			t.Fatal("X is no longer revoked")
		}
	})
	t.Run("untrusted since", func(t *testing.T) {
		s := newGroup(t, "A", "B", "C", "X")
		s.revoke("A", "X")
		s.meet("A-C") // C alone hears of it
		s.revoke("B", "A")
		s.pairAs("B", "A", model.Untrusted)
		c := s.node("C")
		c.handleStatements(s.node("B").ID(), s.node("B").group.Statements())
		s.restart("C")
		c.handleStatements(s.node("B").ID(), s.node("B").group.Statements())
		if c.holds(s.node("X")) || !c.group.Revoked(s.node("X").ID()) {
			t.Fatalf("X is a member again on C\n%s", s.dump())
		}
		s.settle()
		s.members("B", "A", "C")
		s.members("C", "A", "B")
	})
	t.Run("lifted by a device missing since", func(t *testing.T) {
		s := newGroup(t, "A", "B", "C", "X")
		s.revoke("B", "X")
		s.settle()
		s.pair("C", "X")
		s.settle()
		s.members("A", "B", "C", "X")
		a := s.node("A")
		cfg := a.Config()
		cfg.Peers = slices.DeleteFunc(cfg.Peers, func(p config.Peer) bool { return p.Name == "C" })
		if err := cfg.Save(a.paths.ConfigFile); err != nil {
			t.Fatal(err)
		}
		s.restart("A")
		if !a.holds(s.node("X")) || a.group.Revoked(s.node("X").ID()) {
			t.Fatalf("X left with the device that had paired it again\n%s", s.dump())
		}
	})
}

// A device paired again as untrusted no longer counts as an issuer, whether
// the statements arrive in one message or in several.
func TestTrustChangeWhateverTheMessages(t *testing.T) {
	for _, split := range []bool{false, true} {
		s := newGroup(t, "A", "B", "C", "X")
		s.revoke("A", "B")
		s.pairAs("A", "B", model.Untrusted)
		a, b, c, x := s.node("A"), s.node("B"), s.node("C"), s.node("X")
		rev, err := pairing.Revoke(b.id, x.ID(), s.now, nil)
		if err != nil {
			t.Fatal(err)
		}
		batches := [][]*pb.SignedStatement{append(a.group.Statements(), rev.Signed)}
		if split {
			batches = [][]*pb.SignedStatement{a.group.Statements(), {rev.Signed}}
		}
		for _, sts := range batches {
			c.handleStatements(a.ID(), sts)
		}
		if !c.holds(x) || c.group.Revoked(x.ID()) {
			t.Errorf("split %v: an untrusted node revoked X on C", split)
		}
		if d, ok := c.model.Device(b.ID()); !ok || d.Trust != model.Untrusted {
			t.Errorf("split %v: C holds B known %v, %v, want untrusted", split, ok, d.Trust)
		}
	}
}

// The folder keys that come with a removal are read before it is applied: the
// one that was renewed without the device is not to be renewed again.
func TestKeyRenewedAlongWithARemoval(t *testing.T) {
	keys := func(last int) (ks []*pb.FolderKey) {
		for gen := 1; gen <= last; gen++ {
			ks = append(ks, &pb.FolderKey{Generation: uint32(gen), Key: bytes.Repeat([]byte{byte(gen)}, vault.KeySize)})
		}
		return ks
	}
	for _, c := range []struct {
		name string
		back bool // paired again, as an untrusted node
	}{{"removed", false}, {"demoted", true}} {
		t.Run(c.name, func(t *testing.T) {
			s := newGroup(t, "A", "B", "X")
			a, b, x := s.node("A"), s.node("B"), s.node("X")
			for _, f := range []string{"by-X", "renewed", "same"} {
				if err := b.AddFolder(config.Folder{ID: f, Path: t.TempDir(), Devices: []string{a.ID().String(), x.ID().String()}}); err != nil {
					t.Fatal(err)
				}
				b.receiveFolderKeys(a.ID(), f, keys(3), 0)
			}
			s.revoke("A", "X")
			if c.back {
				s.pairAs("A", "X", model.Untrusted)
			}
			b.hear(a.ID(), a.group.Statements())
			b.receiveFolderKeys(a.ID(), "renewed", keys(4), 0)
			b.receiveFolderKeys(x.ID(), "by-X", keys(4), 0)
			b.followGroup()
			var asked []string
			for _, p := range b.Status().Problems {
				if p.Kind == "key-rotation-needed" {
					asked = append(asked, p.Folder)
				}
			}
			slices.Sort(asked)
			if !slices.Equal(asked, []string{"by-X", "same"}) {
				t.Errorf("a new key is asked for %v, want the folders whose key X still knows", asked)
			}
		})
	}
}

// A problem list may come right after the announcement of its device, before
// that device is added here.
func TestListOfADeviceJustAnnounced(t *testing.T) {
	s := newGroupSim(t, "A", "B", "X", "Y")
	s.pair("A", "B")
	s.pair("A", "Y")
	s.settle()
	s.pair("A", "X")
	a, b, x, y := s.node("A"), s.node("B"), s.node("X"), s.node("Y")
	list := func(of *simNode, contacts ...*pb.Contact) *pb.ProblemReport {
		id := of.ID()
		return &pb.ProblemReport{Device: id[:], Generated: s.now.UnixNano(), Contacts: contacts,
			Problems: []*pb.Problem{{Level: StateError, Kind: "folder-error", Folder: "f", Message: "seen on " + of.name}}}
	}
	from := func(of *simNode) bool {
		return slices.ContainsFunc(b.Status().Problems, func(p Problem) bool { return p.Source == of.ID().String() })
	}
	// The user takes Y out of the configuration of B by hand.
	cfg := b.Config()
	cfg.Peers = slices.DeleteFunc(cfg.Peers, func(p config.Peer) bool { return p.Name == "Y" })
	if err := cfg.Save(b.paths.ConfigFile); err != nil {
		t.Fatal(err)
	}
	s.restart("B")

	xID := x.ID()
	b.hear(a.ID(), a.group.Statements())
	b.receiveReport(a.ID(), list(a, &pb.Contact{Device: xID[:]}))
	b.receiveReport(a.ID(), list(x))
	b.receiveReport(a.ID(), list(y))
	b.followGroup()
	s.members("B", "A", "X")
	if !from(x) {
		t.Error("the list of X, which came right after its announcement, is lost")
	}
	if b.mu.Lock(); b.remote[a.ID()] == nil || len(b.remote[a.ID()].Contacts) != 1 {
		t.Error("that A sees X is lost")
	}
	_, kept := b.remote[y.ID()]
	b.mu.Unlock()
	if kept {
		t.Error("the list of a device that is no longer wanted here is kept")
	}
}

// A node was off while the group grew: alpha, which had paired it, paired beta,
// which paired delta, which paired epsilon. A pairing announces the others again,
// so that nothing alpha has leads back to alpha any more. The node knows nobody
// else, and has to learn the others from it.
func TestNodeAwayWhileTheGroupGrew(t *testing.T) {
	at := func(ahead time.Duration) func(*Options) { // each pairing is later than the one before
		return func(o *Options) { o.Now = func() time.Time { return time.Now().Add(ahead) } }
	}
	alpha, beta := newTestNodeWith(t, "alpha", at(0)), newTestNodeWith(t, "beta", at(time.Hour))
	delta, epsilon := newTestNodeWith(t, "delta", at(2*time.Hour)), newTestNode(t, "epsilon")
	nas := newTestNode(t, "nas")
	join, err := nas.CreatePairing(pairing.KindJoin, pairing.Grant{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := alpha.UsePairing(context.Background(), join.Payload, pairing.Grant{Trust: "untrusted"}); err != nil {
		t.Fatal(err)
	}
	nas.Stop()
	pairAll(t, alpha, beta)
	pairAll(t, beta, delta)
	pairAll(t, delta, epsilon)
	later := []*tnode{beta, delta, epsilon}
	waitFor(t, "alpha knows them by one another", 20*time.Second, func() bool {
		return !slices.ContainsFunc(later, func(n *tnode) bool {
			st := alpha.group.Announcement(n.ID())
			return !alpha.Model().IsKnown(n.ID()) || st == nil || st.Issuer == alpha.ID()
		})
	})
	if err := nas.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the node knows the whole group", 20*time.Second, func() bool {
		return !slices.ContainsFunc(later, func(n *tnode) bool { return !nas.Model().IsKnown(n.ID()) })
	})
}

// An untrusted node announces and revokes nobody: it says so, instead of
// signing what the others ignore and report.
func TestNodeRevokesNobody(t *testing.T) {
	s := newGroup(t, "A", "U", "X")
	u, x := s.node("U"), s.node("X")
	if err := u.RevokePeer(x.ID()); err == nil {
		t.Error("an untrusted node revoked a device")
	}
	if !u.holds(x) || u.group.Revoked(x.ID()) {
		t.Error("the device is gone from the node all the same")
	}
	s.settle()
	if p := s.node("A").problem("untrusted-statement", nil); p != nil {
		t.Errorf("the group reports the node: %s", p.Message)
	}
	s.members("A", "U", "X")
}

// A device that was removed from the group signs nothing about the others: one
// that it removes stays a member elsewhere, and it is told so. It learns the
// whole group again when it comes back.
func TestDeviceOutOfTheGroupRemovesForItselfAlone(t *testing.T) {
	s := newGroup(t, "A", "B", "C", "D")
	a, b, c, d := s.node("A"), s.node("B"), s.node("C"), s.node("D")
	s.revoke("A", "C")
	c.handleStatements(a.ID(), a.group.Statements())
	if c.problem("self-revoked", a) == nil {
		t.Fatal("C does not tell that it was removed")
	}
	c.Dismiss("self-revoked", "", "")
	s.revoke("C", "B")
	if c.holds(b) || c.group.Revoked(b.ID()) {
		t.Fatalf("after its removal on C, B is known %v, revoked %v", c.holds(b), c.group.Revoked(b.ID()))
	}
	if p := c.problem("self-revoked", a); p == nil || !strings.Contains(p.Message, "B is removed from this one alone") {
		t.Errorf("nothing tells that the group keeps B: %+v", p)
	}
	s.restart("C")
	c.handleStatements(d.ID(), d.group.Statements())
	s.members("C", "A", "D")

	s.revoke("B", "D") // meanwhile
	s.settle()
	s.pair("A", "C")
	s.settle()
	s.members("A", "B", "C")
	s.members("B", "A", "C")
	s.members("C", "A", "B")
	if p := c.problem("self-revoked", nil); p != nil {
		t.Errorf("still shown once C is back: %s", p.Message)
	}
}

// The device that removed C was removed in turn, by one that C had taken off
// its own list meanwhile: C cannot hear of it, and stays out until a member
// pairs it again. It then has the members that the others have.
func TestRemoverRemovedUnheard(t *testing.T) {
	s := newGroup(t, "A", "B", "C", "D")
	b, c, d := s.node("B"), s.node("C"), s.node("D")
	s.revoke("D", "C")
	c.handleStatements(d.ID(), d.group.Statements())
	s.revoke("C", "B")
	s.revoke("B", "D")
	s.settle()
	if c.problem("self-revoked", d) == nil || c.holds(b) {
		t.Fatalf("C does not tell that D removed it, or holds B: %v", c.holds(b))
	}
	s.members("A", "B", "C")
	s.members("B", "A", "C")

	s.pair("A", "C")
	s.settle()
	s.members("A", "B", "C")
	s.members("B", "A", "C")
	s.members("C", "A", "B")
	s.restart("C")
	s.settle()
	s.members("C", "A", "B")
}

// Statements signed while the clock was two days ahead reach the others once
// it is right again.
func TestStatementsFromAFastClock(t *testing.T) {
	s := newGroup(t, "A", "B", "X")
	a := s.node("A")
	a.ahead = 48 * time.Hour
	s.revoke("A", "X")
	s.settle()
	a.ahead = 0
	s.settle()
	s.members("A", "B")
	s.members("B", "A")

	s = newGroupSim(t, "A", "B", "C")
	s.pair("A", "B")
	s.settle()
	s.node("A").ahead = 48 * time.Hour
	s.pair("A", "C")
	s.settle()
	s.node("A").ahead = 0
	s.settle()
	s.members("B", "A", "C")
}

// Random histories of five devices that meet now and then: once they all
// met, those that sync with each other agree on who is a member.
func TestGroupConverges(t *testing.T) {
	seeds := 15
	if testing.Short() {
		seeds = 5
	}
	if n, _ := strconv.Atoi(os.Getenv("GROUP_SEEDS")); n > 0 {
		seeds = n
	}
	for _, names := range [][]string{{"A", "B", "C", "D", "E"}, {"A", "B", "C", "D", "U"}} {
		for seed := range seeds {
			r := rand.New(rand.NewPCG(uint64(seed), uint64(len(names[4]))+uint64(names[4][0])))
			s := newGroup(t, names...)
			pick := func() *simNode { return s.nodes[r.IntN(len(s.nodes))] }
			for range 2 + r.IntN(5) {
				a, d := pick(), pick()
				if a == d || a.trustOf() == model.Untrusted {
					continue
				}
				switch {
				case a.holds(d):
					s.revoke(a.name, d.name)
				case !a.group.Revoked(a.ID()):
					s.pair(a.name, d.name)
				}
				for range r.IntN(6) {
					if x, y := pick(), pick(); linked(x, y) && x != y {
						s.logf("  %s-%s", x.name, y.name)
						s.exchange(x, y)
					}
				}
				if r.IntN(4) == 0 {
					s.restart(pick().name)
				}
			}
			s.settle()
			if diff := s.disagreements(); len(diff) > 0 {
				t.Fatalf("seed %d, %v:\n%s\n%s\n%s", seed, names, strings.Join(s.log, "\n"), strings.Join(diff, "\n"), s.dump())
			}
		}
	}
}

// members lists the devices that a node knows.
func members(n *tnode) string {
	var names []string
	for _, d := range n.Model().Devices() {
		names = append(names, d.Name)
	}
	slices.Sort(names)
	return strings.Join(names, " ")
}

// useCode has a device use a code that another one makes.
func useCode(by, of *tnode, kind pairing.Kind) error {
	_, err := useCodeOf(by, of, kind)
	return err
}

func useCodeOf(by, of *tnode, kind pairing.Kind) (PairResult, error) {
	offer, err := of.CreatePairing(kind, pairing.Grant{})
	if err != nil {
		return PairResult{}, err
	}
	return by.UsePairing(context.Background(), offer.Payload, pairing.Grant{})
}

// pairings are the ways to pair a removed device with a member again.
var pairings = map[string]func(m, removed *tnode) error{
	"code of the member":      func(m, removed *tnode) error { return useCode(removed, m, pairing.KindPair) },
	"adopted by the member":   func(m, removed *tnode) error { return useCode(m, removed, pairing.KindJoin) },
	"code of the device":      func(m, removed *tnode) error { return useCode(m, removed, pairing.KindPair) },
	"the device adopts again": func(m, removed *tnode) error { return useCode(removed, m, pairing.KindJoin) },
}

// A member that was off when a device was removed still has it in its list. The
// device is paired again there: it hears of the removal from the device itself,
// and lifts it. The pairing would be undone otherwise, as soon as somebody else
// tells it.
func TestPairedAgainByAMemberThatWasOff(t *testing.T) {
	for way, pair := range pairings {
		t.Run(way, func(t *testing.T) {
			a, m, c := newTestNode(t, "alpha"), newTestNode(t, "mu"), newTestNode(t, "gamma")
			pairAll(t, a, m, c)
			connected(t, a, m, c)
			m.Stop()
			must(t, a.RevokePeer(c.ID()))
			waitFor(t, "gamma learns that it was removed", 20*time.Second, func() bool { return hasProblem(c, "self-revoked") })
			a.Stop()
			m = restart(t, m)

			must(t, pair(m, c))
			waitFor(t, "gamma back in the group", 20*time.Second, func() bool {
				return m.Model().Connected(c.ID()) && c.Model().Connected(m.ID()) && !hasProblem(c, "self-revoked")
			})
			a = restart(t, a)
			must(t, a.AddPeer(config.Peer{ID: m.ID().String(), Addresses: m.ListenAddrs()}))
			waitFor(t, "alpha with gamma", 20*time.Second, func() bool { return members(a) == "gamma mu" })
			connected(t, a, m, c)
			if members(m) != "alpha gamma" || members(c) != "alpha mu" {
				t.Errorf("mu knows %q, gamma knows %q", members(m), members(c))
			}
		})
	}
}

// The device was removed, then taken back, and the member heard of neither. The
// two only pair again: what they share stays shared.
func TestPairingKeepsTheFoldersOfADeviceThatIsBack(t *testing.T) {
	for way, pair := range pairings {
		t.Run(way, func(t *testing.T) {
			a, b, m, c := newTestNode(t, "alpha"), newTestNode(t, "beta"), newTestNode(t, "mu"), newTestNode(t, "gamma")
			pairAll(t, a, b, m, c)
			connected(t, a, b, m, c)
			must(t, os.MkdirAll(m.folder, 0o755))
			must(t, m.AddFolder(config.Folder{ID: "f", Path: m.folder, Devices: []string{c.ID().String()}}))
			m.Stop()
			must(t, a.RevokePeer(c.ID()))
			waitFor(t, "gamma learns that it was removed", 20*time.Second, func() bool { return hasProblem(c, "self-revoked") })
			must(t, useCode(c, b, pairing.KindPair))
			waitFor(t, "gamma back in the group", 20*time.Second, func() bool {
				return !hasProblem(c, "self-revoked") && members(a) == "beta gamma mu" && members(b) == "alpha gamma mu"
			})
			a.Stop()
			b.Stop()

			m = restart(t, m)
			must(t, pair(m, c))
			connected(t, m, c)
			if f := m.Config().Folders; len(f) != 1 || !slices.Equal(f[0].Devices, []string{c.ID().String()}) {
				t.Errorf("the folder of mu is %+v", f)
			}
			if hasEvent(m, "device-revoked", c.ID()) {
				t.Error("mu removed gamma, if only for a moment")
			}
		})
	}
}

// The member knows of the removal: the device that it takes back is a new one
// for it, brought in by nobody else.
func TestRemovedDeviceComesBackAsANewOne(t *testing.T) {
	for way, use := range map[string]func(m, removed *tnode) (PairResult, error){
		"code of the member":    func(m, removed *tnode) (PairResult, error) { return useCodeOf(removed, m, pairing.KindPair) },
		"adopted by the member": func(m, removed *tnode) (PairResult, error) { return useCodeOf(m, removed, pairing.KindJoin) },
	} {
		t.Run(way, func(t *testing.T) {
			a, m, c := newTestNode(t, "alpha"), newTestNode(t, "mu"), newTestNode(t, "gamma")
			pairAll(t, a, m, c)
			connected(t, a, m, c)
			must(t, a.RevokePeer(c.ID()))
			waitFor(t, "the removal known everywhere", 20*time.Second, func() bool { return hasProblem(c, "self-revoked") && members(m) == "alpha" })

			start := time.Now()
			res, err := use(m, c)
			must(t, err)
			if res.Already {
				t.Error("said to be paired already")
			}
			waitFor(t, "gamma back in the group", 20*time.Second, func() bool { return !hasProblem(c, "self-revoked") && members(a) == "gamma mu" })
			var said []string
			for _, e := range m.Events().Recent(1000, func(e Event) bool { return e.Device == c.ID().String() && e.Time.After(start) }) {
				said = append(said, e.Type)
			}
			if !slices.Contains(said, "device-paired") || slices.Contains(said, "device-introduced") || slices.Contains(said, "device-revoked") {
				t.Errorf("mu says of gamma: %q", said)
			}
			if p, _ := m.Config().Peer(c.ID()); p == nil || p.IntroducedBy != "" {
				t.Errorf("mu holds gamma as %+v", p)
			}
		})
	}
}

// Two devices that a third one removed, one after the other, know only what
// put each of them out. One pairing brings them together.
func TestTwoRemovedDevicesPairAgain(t *testing.T) {
	for way, pair := range pairings {
		t.Run(way, func(t *testing.T) {
			a, b, c := newTestNode(t, "alpha"), newTestNode(t, "beta"), newTestNode(t, "gamma")
			pairAll(t, a, b, c)
			connected(t, a, b, c)
			must(t, a.RevokePeer(b.ID()))
			waitFor(t, "beta learns that it was removed", 20*time.Second, func() bool { return hasProblem(b, "self-revoked") })
			waitFor(t, "gamma without beta", 20*time.Second, func() bool { return members(c) == "alpha" })
			must(t, a.RevokePeer(c.ID()))
			waitFor(t, "gamma learns that it was removed", 20*time.Second, func() bool { return hasProblem(c, "self-revoked") })
			a.Stop()

			must(t, pair(b, c))
			waitFor(t, "beta and gamma back in the group", 20*time.Second, func() bool {
				return b.Model().Connected(c.ID()) && c.Model().Connected(b.ID()) && !hasProblem(b, "self-revoked") && !hasProblem(c, "self-revoked")
			})
		})
	}
}

// A device that was removed from its group, and knows it, joins another one.
// Nobody there will ever name that revocation. The device is a member like the
// others all the same, and brings nothing of its former group with it.
func TestRemovedDeviceJoinsAnotherGroup(t *testing.T) {
	for way, pair := range map[string]func(c, x *tnode) error{
		"code of the group":  func(c, x *tnode) error { return useCode(c, x, pairing.KindPair) },
		"code of the device": func(c, x *tnode) error { return useCode(x, c, pairing.KindJoin) },
	} {
		t.Run(way, func(t *testing.T) {
			a, b, c := newTestNode(t, "alpha"), newTestNode(t, "beta"), newTestNode(t, "gamma")
			pairAll(t, c, a, b) // gamma vouched for them
			connected(t, a, b, c)
			must(t, os.MkdirAll(c.folder, 0o755))
			must(t, c.AddFolder(config.Folder{ID: "f", Path: c.folder, Devices: []string{a.ID().String()}}))
			writeFiles(t, c, "mine", 1)
			if err := a.RevokePeer(c.ID()); err != nil {
				t.Fatal(err)
			}
			waitFor(t, "gamma learns that it was removed", 20*time.Second, func() bool { return hasProblem(c, "self-revoked") })

			x, y := newTestNode(t, "xray"), newTestNode(t, "yoke")
			pairAll(t, x, y)
			if err := pair(c, x); err != nil {
				t.Fatal(err)
			}
			waitFor(t, "the group of xray with gamma", 20*time.Second, func() bool {
				return members(c) == "xray yoke" && members(x) == "gamma yoke" && members(y) == "gamma xray"
			})
			if c.group.Revoked(c.ID()) {
				t.Error("gamma holds itself revoked in its new group")
			}
			if f := c.Config().Folders; len(f) != 1 || len(f[0].Devices) != 0 || readFile(filepath.Join(c.folder, "mine00.jpg")) != "mine0" {
				t.Errorf("the folder of gamma is %+v", f)
			}
			// The folder is not shared with alpha any more: that stays on show.
			if i := slices.IndexFunc(c.Status().Problems, func(p Problem) bool {
				return p.Kind == "self-revoked" && strings.HasPrefix(p.Message, "this device was revoked by alpha, then left its group for the one of xray. "+
					"It no longer shares anything with ")
			}); i < 0 {
				t.Errorf("gamma says nothing of the group that it left: %v", c.Status().Problems)
			}
			connected(t, c, x)
			if err := c.RevokePeer(y.ID()); err != nil {
				t.Fatal(err)
			}
			waitFor(t, "xray follows gamma", 20*time.Second, func() bool { return members(x) == "gamma" })
			if members(a) != "beta" || members(b) != "alpha" {
				t.Errorf("the former group is now %q for alpha and %q for beta", members(a), members(b))
			}

			c.Stop()
			if err := c.Start(context.Background()); err != nil {
				t.Fatal(err)
			}
			if members(c) != "xray" || c.group.Revoked(c.ID()) {
				t.Errorf("started again, gamma knows %q, and holds itself revoked: %v", members(c), c.group.Revoked(c.ID()))
			}
		})
	}
}

// Removed from its group, a device brings nobody into it. The newcomer would
// believe that it joins that group: it is told what to do instead, and nothing
// changes for the device, which may still be taken back.
func TestRemovedDeviceVouchesForNobody(t *testing.T) {
	a, c, x := newTestNode(t, "alpha"), newTestNode(t, "gamma"), newTestNode(t, "xray")
	pairAll(t, a, c)
	connected(t, a, c)
	must(t, c.AddFolder(config.Folder{ID: "f", Path: c.folder, Devices: []string{a.ID().String()}}))
	if err := a.RevokePeer(c.ID()); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "gamma learns that it was removed", 20*time.Second, func() bool { return hasProblem(c, "self-revoked") })
	for way, use := range map[string]func() error{
		"code of the device":   func() error { return useCode(x, c, pairing.KindPair) },
		"code of the newcomer": func() error { return useCode(c, x, pairing.KindJoin) },
	} {
		if err := use(); err == nil || !strings.Contains(err.Error(), "removed") || !strings.Contains(err.Error(), `make a "join" code`) {
			t.Errorf("%s: %v", way, err)
		}
		if members(x) != "" || len(x.group.Statements()) != 0 || !c.group.Revoked(c.ID()) || members(c) != "alpha" || !shares(c, "f", a.ID()) {
			t.Errorf("%s: xray knows %q; gamma is out: %v, knows %q and has the folders %+v",
				way, members(x), c.group.Revoked(c.ID()), members(c), c.Config().Folders)
		}
	}
	if err := useCode(x, c, pairing.KindJoin); err != nil {
		t.Fatalf("what the refusals say to do: %v", err)
	}
	if members(c) != "xray" || members(x) != "gamma" || c.group.Revoked(c.ID()) {
		t.Errorf("gamma knows %q, xray %q; gamma is out: %v", members(c), members(x), c.group.Revoked(c.ID()))
	}
}

// A removed device of an older version accepts the newcomer that uses its code.
// The newcomer reads the removal in its answer, and keeps nothing of it: used
// again, the code ends in the same way.
func TestCodeOfAnOlderRemovedDevice(t *testing.T) {
	x := newTestNode(t, "xray")
	alpha, err := identity.Generate()
	if err != nil {
		t.Fatal(err)
	}
	answer := &pb.PairResponse{Accepted: true, DeviceName: "gamma", Trust: pb.TrustLevel_TRUSTED}
	gamma, addr := byHand(t, "gamma", func(c *transport.Conn) {
		if m, err := c.ReadMessage(); err == nil && m.GetPairRequest() != nil {
			c.WriteMessage(&pb.Message{Body: &pb.Message_PairResponse{PairResponse: answer}})
		}
	})
	announced, err := pairing.Announce(gamma, pairing.AnnounceInfo{Keys: pairing.KeysOf(alpha), Name: "alpha", Trust: pb.TrustLevel_TRUSTED}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	revoked, err := pairing.Revoke(alpha, gamma.ID, time.Now(), nil)
	if err != nil {
		t.Fatal(err)
	}
	answer.Statements = []*pb.SignedStatement{revoked.Signed, announced.Signed}
	payload, err := pairing.Payload{Kind: pairing.KindPair, ID: gamma.ID, Token: make([]byte, pairing.TokenSize), Addresses: []string{addr}}.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if res, err := x.UsePairing(context.Background(), payload, pairing.Grant{}); err == nil || !strings.Contains(err.Error(), "its group removed gamma") {
			t.Fatalf("%+v, %v", res, err)
		}
		if members(x) != "" || len(x.group.Statements()) != 0 {
			t.Fatalf("xray knows %q, and holds %d statements", members(x), len(x.group.Statements()))
		}
	}
}

// The same device, trusted in its former group, is adopted as an untrusted node
// by another one. The node is what the new group says that it is, and keeps the
// folders it is given.
func TestRemovedDeviceBecomesTheNodeOfAnotherGroup(t *testing.T) {
	a, c, x := newTestNode(t, "alpha"), newTestNode(t, "gamma"), newTestNode(t, "xray")
	pairAll(t, a, c)
	connected(t, a, c)
	if err := a.RevokePeer(c.ID()); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "gamma learns that it was removed", 20*time.Second, func() bool { return hasProblem(c, "self-revoked") })
	must(t, os.MkdirAll(x.folder, 0o755))
	must(t, x.AddFolder(config.Folder{ID: "f", Path: x.folder}))
	join, err := c.CreatePairing(pairing.KindJoin, pairing.Grant{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := x.UsePairing(context.Background(), join.Payload, pairing.Grant{Trust: "untrusted", Folders: []string{"f"}}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "a vault on gamma", 20*time.Second, func() bool { return c.selfUntrusted() && c.hasVaults() })
	if members(c) != "xray" {
		t.Errorf("gamma knows %q", members(c))
	}
}

// An untrusted node goes from a group to another one, then its former group
// takes it back: what it holds of the folder of that group never moved.
func TestNodeThatChangesGroupKeepsItsVaults(t *testing.T) {
	a, nas, x := newTestNode(t, "alpha"), newTestNode(t, "nas"), newTestNode(t, "xray")
	adopt := func(by *tnode, folders ...string) {
		t.Helper()
		join, err := nas.CreatePairing(pairing.KindJoin, pairing.Grant{})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := by.UsePairing(context.Background(), join.Payload, pairing.Grant{Trust: "untrusted", Folders: folders}); err != nil {
			t.Fatal(err)
		}
	}
	sealed := func() (blocks []string) {
		blocks, _ = filepath.Glob(filepath.Join(nas.vaultDir("f"), "blocks", "*", "*"))
		return blocks
	}
	must(t, os.MkdirAll(a.folder, 0o755))
	must(t, a.AddFolder(config.Folder{ID: "f", Path: a.folder}))
	writeFiles(t, a, "photo", 3)
	adopt(a, "f")
	waitFor(t, "the files of alpha on the node", 20*time.Second, func() bool { return len(sealed()) == 3 })
	held := sealed()
	if err := a.RevokePeer(nas.ID()); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the node learns that it was removed", 20*time.Second, func() bool { return hasProblem(nas, "self-revoked") })

	shares := func() []string {
		f, _ := nas.Config().Folder("f")
		return f.Devices
	}
	adopt(x)
	if members(nas) != "xray" || len(shares()) != 0 || !slices.Equal(sealed(), held) {
		t.Errorf("in its new group, the node knows %q, shares the folder of alpha with %q and holds %q of it, not %q",
			members(nas), shares(), sealed(), held)
	}
	adopt(a, "f")
	waitFor(t, "the vault shared with alpha again", 20*time.Second, func() bool { return slices.Equal(shares(), []string{a.ID().String()}) })
	if members(nas) != "alpha xray" || members(a) != "nas" || members(x) != "nas" || !slices.Equal(sealed(), held) {
		t.Errorf("the node knows %q, alpha %q, xray %q; it holds %q, not %q", members(nas), members(a), members(x), sealed(), held)
	}
}

// C was removed from its group, and took B off its own list while it was out.
// B was removed as well since, and C finds it again in the group that it joins.
func TestFormerMemberFoundInAnotherGroup(t *testing.T) {
	s := newGroup(t, "A", "B", "C")
	b, c := s.node("B"), s.node("C")
	x := newGroupSim(t, "X").nodes[0]
	s.nodes = append(s.nodes, x)
	s.revoke("A", "C")
	c.handleStatements(b.ID(), s.node("A").group.Statements())
	if err := c.RevokePeer(b.ID()); err != nil {
		t.Fatal(err)
	}
	s.revoke("A", "B")
	b.handleStatements(c.ID(), s.node("A").group.Statements())
	if !b.group.Revoked(b.ID()) || !c.group.Revoked(c.ID()) {
		t.Fatalf("B and C were not told that they are out\n%s", s.dump())
	}
	join := func(by, d *simNode) {
		t.Helper()
		peer := func(n *simNode) (transport.Peer, config.Peer) {
			k := pairing.KeysOf(n.id)
			return transport.Peer{ID: n.ID(), EdPublic: k.Ed25519, MLPublic: k.MLDSA}, config.Peer{ID: n.ID().String(), Name: n.name}
		}
		p, conf := peer(d)
		by.learnKeys(p)
		if _, err := by.addPairedDevice(p, conf, model.Trusted); err != nil {
			t.Fatal(err)
		}
		p, conf = peer(by)
		d.learnKeys(p)
		if err := d.joinMember(p, conf, model.Trusted, by.group.Statements()); err != nil {
			t.Fatal(err)
		}
	}
	join(x, b)
	s.settle()
	join(x, c)
	s.settle()
	s.members("A")
	s.members("B", "C", "X")
	s.members("C", "B", "X")
	s.members("X", "B", "C")
}
