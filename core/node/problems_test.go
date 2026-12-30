package node

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"google.golang.org/protobuf/proto"

	"hlekkr/core/config"
	"hlekkr/core/identity"
	"hlekkr/core/pairing"
	"hlekkr/core/protocol/pb"
)

func fastReports(o *Options) { o.ReportInterval = 50 * time.Millisecond }

func idBytes(n *tnode) []byte {
	id := n.ID()
	return id[:]
}

// knows makes a know b, as a trusted device unless trust says otherwise;
// without addresses, a never dials b.
func knows(t *testing.T, a, b *tnode, trust string, dial bool) {
	t.Helper()
	p := config.Peer{ID: b.ID().String(), Name: b.Name(), Trust: trust}
	if dial {
		p.Addresses = b.ListenAddrs()
	}
	if err := a.AddPeer(p); err != nil {
		t.Fatal(err)
	}
}

// remoteProblem finds a problem n shows for the device source.
func remoteProblem(n *tnode, source *tnode, kind string) *Problem {
	for _, p := range n.Status().Problems {
		if p.Source == source.ID().String() && p.Kind == kind {
			return &p
		}
	}
	return nil
}

// TestProblemsShared: a device's problems reach its trusted devices, directly
// and through one of them, and a notice is dismissed from another device.
func TestProblemsShared(t *testing.T) {
	hub := newTestNodeWith(t, "hub", fastReports)
	laptop := newTestNodeWith(t, "laptop", fastReports)
	phone := newTestNodeWith(t, "phone", fastReports)
	// The laptop and the phone know each other but never connect: they see
	// each other's problems through the hub.
	knows(t, hub, laptop, "", true)
	knows(t, laptop, hub, "", true)
	knows(t, hub, phone, "", true)
	knows(t, phone, hub, "", true)
	knows(t, laptop, phone, "", false)
	knows(t, phone, laptop, "", false)
	waitFor(t, "sessions", 10*time.Second, func() bool {
		return hub.Model().Connected(laptop.ID()) && hub.Model().Connected(phone.ID())
	})

	hub.addNotice(Problem{Level: StateWarning, Kind: "vault-tampered", Folder: "f", Device: phone.ID().String(),
		Message: "tampered entry", Action: "dismiss", Since: time.Now()})
	laptop.addNotice(Problem{Level: StateError, Kind: "self-revoked", Message: "revoked by someone", Action: "dismiss"})

	waitFor(t, "the hub's notice on the laptop", 10*time.Second, func() bool {
		return remoteProblem(laptop, hub, "vault-tampered") != nil
	})
	p := remoteProblem(laptop, hub, "vault-tampered")
	if p.SourceName != "hub" || p.Reported.IsZero() || p.Message != "tampered entry" || p.Action != "dismiss" {
		t.Fatalf("problem on the laptop: %+v", p)
	}
	if st := laptop.Status(); st.State != StateError {
		t.Fatalf("laptop state %s: its own error first", st.State)
	}
	// The laptop's report travels on its own, and may reach the hub after the
	// hub's reached the laptop.
	waitFor(t, "the laptop's error counting on the hub", 10*time.Second, func() bool {
		return hub.Status().State == StateError
	})
	waitFor(t, "the laptop's error on the phone, through the hub", 10*time.Second, func() bool {
		return remoteProblem(phone, laptop, "self-revoked") != nil
	})
	// A problem about the phone is not shown on the phone.
	time.Sleep(300 * time.Millisecond)
	if remoteProblem(phone, hub, "vault-tampered") != nil {
		t.Fatal("the phone shows a problem about itself")
	}

	// The phone dismisses the laptop's notice: the request goes through the
	// hub, the laptop forgets it, and its next list removes it everywhere.
	removed, err := phone.DismissAt(laptop.ID().String(), "self-revoked", "", "")
	if err != nil || removed != 1 {
		t.Fatalf("dismiss: %d, %v", removed, err)
	}
	waitFor(t, "the notice gone on the laptop", 10*time.Second, func() bool { return !hasProblem(laptop, "self-revoked") })
	waitFor(t, "the notice gone on the hub", 10*time.Second, func() bool { return remoteProblem(hub, laptop, "self-revoked") == nil })
	if remoteProblem(phone, laptop, "self-revoked") != nil {
		t.Fatal("dismissed notice still shown on the phone")
	}

	// A restart keeps the lists of others.
	laptop.Stop()
	hub.Stop()
	again, err := New(Options{Paths: hub.paths, Log: quietLog()})
	if err != nil {
		t.Fatal(err)
	}
	if again.remote[laptop.ID()] == nil || again.ownGenerated == 0 {
		t.Fatal("lists not kept across a restart")
	}
}

// TestProblemsUntrusted: an untrusted node sends its own problems, receives
// none, and cannot report for another device.
func TestProblemsUntrusted(t *testing.T) {
	a := newTestNodeWith(t, "alpha", fastReports)
	b := newTestNodeWith(t, "beta", fastReports)
	node := newTestNodeWith(t, "node", fastReports)
	knows(t, a, b, "", true)
	knows(t, b, a, "", true)
	knows(t, a, node, "untrusted", true)
	knows(t, node, a, "", true)
	waitFor(t, "sessions", 10*time.Second, func() bool {
		return a.Model().Connected(b.ID()) && a.Model().Connected(node.ID())
	})
	a.addNotice(Problem{Level: StateWarning, Kind: "vault-tampered", Folder: "f", Device: node.ID().String(), Action: "dismiss",
		Message: "names a file"})
	node.addNotice(Problem{Level: StateWarning, Kind: "vault-block-corrupt", Folder: "f", Message: "block abc"})
	waitFor(t, "the node's problem on beta", 10*time.Second, func() bool { return remoteProblem(b, node, "vault-block-corrupt") != nil })
	waitFor(t, "alpha's problem on beta", 10*time.Second, func() bool { return remoteProblem(b, a, "vault-tampered") != nil })
	node.mu.Lock()
	got := len(node.remote)
	node.mu.Unlock()
	if got != 0 {
		t.Fatalf("the untrusted node received %d lists", got)
	}

	// The node forges a list for beta: refused.
	forged := &pb.ProblemReport{Device: idBytes(b), Generated: time.Now().UnixNano(),
		Problems: []*pb.Problem{{Level: StateError, Kind: "folder-error", Message: "forged"}}}
	a.receiveReport(node.ID(), forged)
	if remoteProblem(a, b, "folder-error") != nil {
		t.Fatal("a list for another device accepted from an untrusted node")
	}
	// And dismiss requests from it are ignored.
	a.receiveDismiss(node.ID(), &pb.DismissProblems{Kind: "vault-tampered"})
	if !hasProblem(a, "vault-tampered") {
		t.Fatal("dismissed at an untrusted node's request")
	}
}

// TestUntrustedNodeKeepsNoReport: an untrusted node ignores the lists of the
// others, which name files. It forgets its own warnings on demand.
func TestUntrustedNodeKeepsNoReport(t *testing.T) {
	trusted := newTestNode(t, "trusted")
	node := newTestNode(t, "node")
	knows(t, node, trusted, "", false)

	// Record a signed announcement that marks this node as untrusted. The
	// sender remains trusted in the node's own model.
	st, err := pairing.Announce(trusted.id, pairing.AnnounceInfo{
		Keys: pairing.KeysOf(node.id), Name: node.Name(), Trust: pb.TrustLevel_UNTRUSTED,
	}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	node.group.Record(st)
	if !node.selfUntrusted() {
		t.Fatal("test node was not marked untrusted")
	}

	node.addNotice(Problem{Level: StateWarning, Kind: "vault-block-corrupt", Message: "own warning", Action: "dismiss"})
	node.receiveReport(trusted.ID(), &pb.ProblemReport{
		Device: idBytes(trusted), Generated: time.Now().UnixNano(),
		Problems: []*pb.Problem{{Level: StateError, Kind: "folder-error", Name: "secret.doc", Message: "secret content marker"}},
	})
	node.mu.Lock()
	remote := len(node.remote)
	node.mu.Unlock()
	if remote != 0 {
		t.Fatalf("untrusted node kept %d incoming reports", remote)
	}

	node.receiveDismiss(trusted.ID(), &pb.DismissProblems{Kind: "vault-block-corrupt", Target: idBytes(node)})
	if hasProblem(node, "vault-block-corrupt") {
		t.Fatal("a trusted sender could not dismiss the untrusted node's own warning")
	}
}

func TestDismissRejectsMalformedTarget(t *testing.T) {
	a, b := newTestNode(t, "alpha"), newTestNode(t, "beta")
	knows(t, a, b, "", false)
	a.addNotice(Problem{Level: StateWarning, Kind: "vault-tampered", Message: "keep me"})
	a.receiveDismiss(b.ID(), &pb.DismissProblems{Kind: "vault-tampered", Target: []byte("short")})
	if !hasProblem(a, "vault-tampered") {
		t.Fatal("malformed target dismissed a local notice")
	}
	a.receiveReport(b.ID(), nil)
	a.receiveDismiss(b.ID(), nil)
}

// TestReportOrder: an older or equal list, relayed by another device, does not
// replace a newer one.
func TestReportOrder(t *testing.T) {
	a := newTestNode(t, "alpha")
	b := newTestNode(t, "beta")
	c := newTestNode(t, "gamma")
	knows(t, a, b, "", false)
	knows(t, a, c, "", false)
	list := func(at int64, msg string) *pb.ProblemReport {
		return &pb.ProblemReport{Device: idBytes(b), Generated: at,
			Problems: []*pb.Problem{{Level: StateWarning, Kind: "stalled", Folder: "f", Message: msg}}}
	}
	a.receiveReport(b.ID(), list(200, "new"))
	a.receiveReport(c.ID(), list(100, "old"))
	a.receiveReport(c.ID(), list(200, "same time"))
	if p := remoteProblem(a, b, "stalled"); p == nil || p.Message != "new" {
		t.Fatalf("kept %+v", p)
	}
	// A list about this device, or of an unknown one, is ignored.
	stranger := identity.DeviceID{1}
	a.receiveReport(b.ID(), &pb.ProblemReport{Device: stranger[:], Generated: 1, Problems: list(1, "x").Problems})
	a.receiveReport(b.ID(), &pb.ProblemReport{Device: idBytes(a), Generated: 1, Problems: list(1, "x").Problems})
	a.mu.Lock()
	n := len(a.remote)
	a.mu.Unlock()
	if n != 1 {
		t.Fatalf("%d lists kept", n)
	}
}

func TestReportFutureGeneratedDoesNotFreeze(t *testing.T) {
	a := newTestNode(t, "alpha")
	b := newTestNode(t, "beta")
	knows(t, a, b, "", false)
	list := func(generated time.Time, message string) *pb.ProblemReport {
		return &pb.ProblemReport{Device: idBytes(b), Generated: generated.UnixNano(),
			Problems: []*pb.Problem{{Level: StateWarning, Kind: "stalled", Folder: "f", Message: message}}}
	}

	a.receiveReport(b.ID(), list(time.Date(2100, 1, 1, 0, 0, 0, 0, time.UTC), "future"))
	if p := remoteProblem(a, b, "stalled"); p == nil || p.Message != "future" || p.Reported.After(time.Now()) {
		t.Fatalf("far-future report was not brought back to now: %+v", p)
	}
	a.receiveReport(b.ID(), list(time.Now(), "current"))
	if p := remoteProblem(a, b, "stalled"); p == nil || p.Message != "current" {
		t.Fatalf("current report was blocked by a future one: %+v", p)
	}

	// A small clock skew is clamped at reception, not stored or relayed with
	// its original future date.
	a.receiveReport(b.ID(), list(time.Now().Add(time.Minute), "clamped"))
	if p := remoteProblem(a, b, "stalled"); p == nil || p.Message != "clamped" || p.Reported.After(time.Now()) {
		t.Fatalf("small future report was not clamped: %+v", p)
	}
	a.receiveReport(b.ID(), list(time.Now(), "after clamp"))
	if p := remoteProblem(a, b, "stalled"); p == nil || p.Message != "after clamp" {
		t.Fatalf("report after a clamped one was blocked: %+v", p)
	}
}

func TestLoadStateBoundsRemoteReports(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	a := newTestNodeWith(t, "alpha", func(o *Options) { o.Now = func() time.Time { return now } })
	b := newTestNode(t, "beta")
	knows(t, a, b, "", false)
	state := persisted{Remote: map[string]*remoteReport{
		b.ID().String(): {Generated: time.Date(2100, 1, 1, 0, 0, 0, 0, time.UTC), Received: now},
	}}
	writeState := func() {
		raw, err := json.Marshal(state)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(a.statePath(), raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	a.remote = map[identity.DeviceID]*remoteReport{}
	writeState()
	a.loadState()
	if r := a.remote[b.ID()]; r == nil || !r.Generated.Equal(now) {
		t.Fatalf("far-future persisted report was not brought back to now: %+v", r)
	}

	state.Remote[b.ID().String()].Generated = now.Add(time.Minute)
	writeState()
	a.loadState()
	r := a.remote[b.ID()]
	if r == nil || !r.Generated.Equal(now) {
		t.Fatalf("small future persisted report was not clamped: %+v", r)
	}
}

func TestRefreshReportAfterFarFutureOwnGenerated(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	n := newTestNodeWith(t, "alpha", func(o *Options) { o.Now = func() time.Time { return now } })
	future := time.Date(2100, 1, 1, 0, 0, 0, 0, time.UTC).UnixNano()
	n.ownGenerated = future
	n.own = nil
	n.refreshReport()
	n.mu.Lock()
	generated, own := n.ownGenerated, n.own
	n.mu.Unlock()
	// Dated after the last one, for a version up to 0.14.4 that has it; the
	// others are told the clock.
	if generated != future+1 || own == nil || own.Generated != generated || own.Clock != now.UnixNano() {
		t.Fatalf("own report after a far-future one: generated=%d own=%+v", generated, own)
	}
}

func TestProblemsFromPB(t *testing.T) {
	dev := identity.DeviceID{7}
	got := problemsFromPB([]*pb.Problem{
		{Level: "error", Kind: "folder-error", Folder: "f", Message: "ok"},
		{Level: "panic", Kind: "stalled", Message: "level made a warning"},
		{Kind: "Bad Kind"},
		{Kind: "stale-device", Device: "not an id"},
		{Kind: "stale-device", Device: dev.String(), Since: 5, Dismissable: true},
		{Kind: "file-error", Name: strings.Repeat("é", 3000), Message: strings.Repeat("x", 5000)},
	}, memberLimits)
	if len(got) != 4 {
		t.Fatalf("%d problems kept: %+v", len(got), got)
	}
	if got[0].Level != StateError || got[1].Level != StateWarning {
		t.Fatal("levels")
	}
	if got[2].Device != dev.String() || got[2].Action != "dismiss" || got[2].Since.UnixNano() != 5 {
		t.Fatalf("device problem %+v", got[2])
	}
	if len(got[3].Name) > maxProblemName || len(got[3].Message) != maxProblemMessage || !strings.HasPrefix(got[3].Name, "éé") {
		t.Fatalf("lengths %d %d", len(got[3].Name), len(got[3].Message))
	}
	if strings.ContainsRune(got[3].Name, '�') {
		t.Fatal("name cut inside a character")
	}
}

func TestProblemsToPBTruncates(t *testing.T) {
	var ps []Problem
	for range 300 {
		ps = append(ps, Problem{Level: StateWarning, Kind: "file-error", Folder: "f", Name: "x"})
	}
	ps = append(ps, Problem{Level: StateError, Kind: "root-missing", Folder: "g", Action: "rescan"})
	out := problemsToPB(ps)
	if len(out) != maxReportProblems || out[0].Kind != "root-missing" || out[0].Dismissable {
		t.Fatalf("%d problems, first %v", len(out), out[0])
	}
	last := out[len(out)-1]
	if last.Kind != "problems-truncated" || !strings.HasPrefix(last.Message, "102 more") {
		t.Fatalf("last %v", last)
	}
	if out := problemsToPB(ps[:maxReportProblems]); len(out) != maxReportProblems || out[len(out)-1].Kind == "problems-truncated" {
		t.Fatal("a full list truncated")
	}
}

// FuzzProblemsFromPB: whatever a device sends, what is kept stays within
// the bounds and has a valid shape.
func FuzzProblemsFromPB(f *testing.F) {
	seed, _ := proto.Marshal(&pb.ProblemReport{Problems: []*pb.Problem{
		{Level: "error", Kind: "root-missing", Folder: "f", Message: "m"},
		{Kind: "stale-device", Device: identity.DeviceID{3}.String(), Dismissable: true},
	}})
	f.Add(seed)
	f.Fuzz(func(t *testing.T, b []byte) {
		var r pb.ProblemReport
		if proto.Unmarshal(b, &r) != nil {
			return
		}
		if got := problemsFromPB(r.Problems, nodeLimits); len(got) > nodeLimits.problems {
			t.Fatalf("%d problems of an untrusted node", len(got))
		}
		got := problemsFromPB(r.Problems, memberLimits)
		if len(got) > maxReportProblems {
			t.Fatalf("%d problems", len(got))
		}
		for _, p := range got {
			if !kindPattern.MatchString(p.Kind) || (p.Level != StateWarning && p.Level != StateError) ||
				len(p.Message) > maxProblemMessage || len(p.Name) > maxProblemName || len(p.Folder) > maxProblemFolder ||
				!utf8.ValidString(p.Message) || !utf8.ValidString(p.Name) || (p.Action != "" && p.Action != "dismiss") {
				t.Fatalf("kept %+v", p)
			}
			if p.Device != "" {
				if _, err := identity.ParseDeviceID(p.Device); err != nil {
					t.Fatalf("device %q", p.Device)
				}
			}
		}
	})
}
