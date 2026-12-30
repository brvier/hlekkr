package node

import (
	"os"
	"slices"
	"strings"
	"sync/atomic"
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

// loweredOnA makes a group in which A took X, which was a trusted device, back
// as an untrusted node. B shares a folder with X and has not heard of it.
func loweredOnA(t *testing.T) (s *groupSim, a, b, x *simNode) {
	t.Helper()
	s = newGroup(t, "A", "B", "X")
	a, b, x = s.node("A"), s.node("B"), s.node("X")
	must(t, b.AddFolder(config.Folder{ID: "f", Path: t.TempDir(), Devices: []string{x.ID().String()}}))
	if keys, _ := b.keysFor(x.ID(), "f"); len(keys) == 0 {
		t.Fatal("a trusted device has no key of a folder shared with it")
	}
	s.revoke("A", "X")
	s.pairAs("A", "X", model.Untrusted)
	return s, a, b, x
}

// startOver loads a node from its files, whatever it did not write there.
func (n *simNode) startOver(t *testing.T) {
	t.Helper()
	fresh, err := New(n.opts)
	must(t, err)
	n.Node = fresh
	n.revalidateGroup()
	n.followRegistry()
}

func (n *simNode) editConfig(t *testing.T) (undo func()) {
	t.Helper()
	was, err := os.ReadFile(n.paths.ConfigFile)
	must(t, err)
	must(t, os.WriteFile(n.paths.ConfigFile, append(slices.Clone(was), "\n# a note\n"...), 0o600))
	return func() { must(t, os.WriteFile(n.paths.ConfigFile, was, 0o600)) }
}

// TestLowerTrustSurvivesARestart: a device that a member took back as an
// untrusted node is one here too, whatever kept the configuration from saying
// so before the daemon stopped. It gets no folder key.
func TestLowerTrustSurvivesARestart(t *testing.T) {
	for what, hear := range map[string]func(b, a *simNode){
		"stopped before the configuration is written": func(b, a *simNode) {
			b.hear(a.ID(), a.group.Statements())
			b.stopping.Store(true)
			b.followGroup()
		},
		"configuration changed by hand": func(b, a *simNode) {
			b.editConfig(t)
			b.handleStatements(a.ID(), a.group.Statements())
		},
	} {
		t.Run(what, func(t *testing.T) {
			_, a, b, x := loweredOnA(t)
			hear(b, a)
			b.startOver(t)
			d, known := b.model.Device(x.ID())
			keys, _ := b.keysFor(x.ID(), "f")
			f, _ := b.Config().Folder("f")
			if !known || d.Trust != model.Untrusted || len(keys) > 0 || len(f.Devices) > 0 {
				t.Errorf("X is known %v as %s, with %d keys, and the folder is shared with %v", known, d.Trust, len(keys), f.Devices)
			}
			if _, asked := b.keyRotation["f"]; !asked {
				t.Error("nothing asks for the renewal of the key that X had")
			}
			if left := b.returned(); len(left) > 0 {
				t.Errorf("%d returns left to follow", len(left))
			}
		})
	}
}

// TestTrustDecidedHereStays: the user pairs a device as trusted, and shares a
// folder with it, while its return as an untrusted node, which could not be
// written, was still to be followed: what they decide last holds.
func TestTrustDecidedHereStays(t *testing.T) {
	_, a, b, x := loweredOnA(t)
	undo := b.editConfig(t)
	b.handleStatements(a.ID(), a.group.Statements())
	if b.holds(x) || len(b.returned()) != 1 {
		t.Fatalf("X is here: %v, returns to follow: %d", b.holds(x), len(b.returned()))
	}
	undo()
	k := pairing.KeysOf(x.id)
	peer := config.Peer{ID: x.ID().String(), Name: x.name}
	if _, err := b.addPairedDevice(transport.Peer{ID: x.ID(), EdPublic: k.Ed25519, MLPublic: k.MLDSA}, peer, model.Trusted); err != nil {
		t.Fatal(err)
	}
	must(t, b.ShareFolder("f", x.ID()))
	b.handleStatements(a.ID(), a.group.Statements())
	d, _ := b.model.Device(x.ID())
	if f, _ := b.Config().Folder("f"); d.Trust != model.Trusted || len(f.Devices) != 1 {
		t.Errorf("X is %s, and the folder is shared with %v", d.Trust, f.Devices)
	}
}

// TestOldConfigurationPutBack: a configuration that gives a device more than
// the group does is what the user wrote, and is told at each start.
func TestOldConfigurationPutBack(t *testing.T) {
	_, a, b, x := loweredOnA(t)
	old, err := os.ReadFile(b.paths.ConfigFile)
	must(t, err)
	b.handleStatements(a.ID(), a.group.Statements())
	if d, _ := b.model.Device(x.ID()); d.Trust != model.Untrusted {
		t.Fatalf("X is %s", d.Trust)
	}
	must(t, os.WriteFile(b.paths.ConfigFile, old, 0o600))
	for range 2 {
		b.startOver(t)
		if !slices.ContainsFunc(b.Status().Problems, func(p Problem) bool { return p.Kind == "trust-mismatch" && p.Device == x.ID().String() }) {
			t.Error("nothing says that X is an untrusted node for the others")
		}
		b.Dismiss("trust-mismatch", "", "")
	}
}

// TestAnnouncementsHeardOnceTheClockIsRight: a server that starts two days
// late takes no announcement. Its clock set right, it learns who is in the
// group and what it is itself, without another session.
func TestAnnouncementsHeardOnceTheClockIsRight(t *testing.T) {
	s := newGroupSim(t, "A", "B", "server")
	a, b, server := s.node("A"), s.node("B"), s.node("server")
	s.pair("A", "B")
	server.ahead = -48 * time.Hour
	s.pairAs("A", "server", model.Untrusted)
	for range 3 {
		server.handleStatements(a.ID(), a.group.Statements()) // of each session
	}
	if server.selfUntrusted() || server.holds(b) {
		t.Fatal("setup: the clock of the server is right")
	}
	if n, all := len(server.postdated), len(a.group.Statements()); n == 0 || n > all {
		t.Errorf("%d announcements kept, %d were sent", n, all)
	}
	server.tidy()
	server.followGroup()
	if server.selfUntrusted() {
		t.Error("the clock is still late")
	}
	server.ahead = 0
	server.tidy()
	server.followGroup()
	if !server.selfUntrusted() || !server.holds(b) {
		t.Errorf("the server knows that it is an untrusted node: %v, and knows B: %v", server.selfUntrusted(), server.holds(b))
	}
	if len(server.postdated) > 0 {
		t.Errorf("%d announcements still kept", len(server.postdated))
	}
}

// TestServerWhoseClockIsSetRight: the same with real devices. Within the same
// session, the server knows what it is, and keeps the folder.
func TestServerWhoseClockIsSetRight(t *testing.T) {
	var ahead atomic.Int64
	ahead.Store(int64(-48 * time.Hour))
	a := newTestNode(t, "alpha")
	server := newTestNodeWith(t, "server", func(o *Options) {
		aheadBy(&ahead)(o)
		o.NetworkCheck = 20 * time.Millisecond
	})
	must(t, a.AddFolder(config.Folder{ID: "f", Path: a.folder}))
	adoptNode(t, a, server)
	awaitLink(t, a, server)
	must(t, a.ShareFolder("f", server.ID()))
	waitFor(t, "the server to hear of the folder", 20*time.Second, func() bool { return offered(server, "f") })
	time.Sleep(200 * time.Millisecond) // nothing else is on its way
	if server.selfUntrusted() {
		t.Fatal("setup: the clock of the server is right")
	}
	ahead.Store(0)
	waitFor(t, "the server to keep the folder", 30*time.Second, func() bool {
		f, _ := server.Config().Folder("f")
		return server.selfUntrusted() && f != nil
	})
}

// TestRemovedDeviceAdoptsNoNode: a device that its group removed, and that
// removed it in turn, brings no untrusted node in, whether it had it or not.
// It is told what to do, which is not the other way round: the node would be a
// trusted device, and get the files in clear.
func TestRemovedDeviceAdoptsNoNode(t *testing.T) {
	a, b, node, other := newTestNode(t, "alpha"), newTestNode(t, "beta"), newTestNode(t, "node"), newTestNode(t, "other")
	pairAll(t, a, b)
	adoptNode(t, a, node)
	awaitLink(t, b, node)
	must(t, b.RevokePeer(a.ID()))
	waitFor(t, "alpha and the node to learn it", 30*time.Second, func() bool {
		return a.group.Revoked(a.ID()) && node.group.Revoked(a.ID())
	})
	must(t, a.RevokePeer(b.ID()))
	b.Stop()
	for _, v := range []*tnode{node, other} {
		_, err := useJoin(t, v, a, pairing.Grant{Trust: "untrusted"})
		if err == nil || !strings.Contains(err.Error(), "use it on a trusted device") || strings.Contains(err.Error(), "wrong") {
			t.Errorf("%s: %v", v.Name(), err)
		}
		v.CancelPairing()
	}
	// What it says works.
	trusted := newTestNode(t, "gamma")
	if _, err := useJoin(t, a, trusted, pairing.Grant{Trust: "trusted"}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "alpha back in a group", 30*time.Second, func() bool { return !a.group.Revoked(a.ID()) })
	if _, err := useJoin(t, node, a, pairing.Grant{Trust: "untrusted"}); err != nil {
		t.Fatal(err)
	}
	if d, _ := a.Model().Device(node.ID()); d.Trust != model.Untrusted {
		t.Errorf("the node is %s", d.Trust)
	}
}

// TestSheetWithoutItsNodesElsewhere: another device asks for a sheet, and left.
// Its warning stays until a sheet answers it: one that leads to a node that keeps
// the folder, as far as is known here, or one that it had not heard of.
func TestSheetWithoutItsNodesElsewhere(t *testing.T) {
	id := func(s string) identity.DeviceID { return identity.ComputeID([]byte(s), nil) }
	keeps, keepsAnother, gone := id("keeps"), id("keeps another folder"), id("gone")
	for _, tc := range []struct {
		name    string
		lists   []identity.DeviceID
		since   bool // made after what the other device said
		settled bool
	}{
		{"no sheet", nil, false, false},
		{"it lists a node that keeps the folder", []identity.DeviceID{gone, keeps}, false, true},
		{"it lists a node that left", []identity.DeviceID{gone}, false, false},
		{"it lists a node that keeps another folder", []identity.DeviceID{gone, keepsAnother}, false, false},
		{"made since", []identity.DeviceID{gone}, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, b := newTestNode(t, "alpha"), newTestNode(t, "beta")
			knows(t, a, b, "", false)
			must(t, a.AddFolder(config.Folder{ID: "f", Path: a.folder}))
			must(t, a.AddFolder(config.Folder{ID: "g", Path: a.folder + "g"}))
			keep := func(folder string, node identity.DeviceID) {
				must(t, a.AddPeer(config.Peer{ID: node.String(), Name: "node of " + folder, Trust: "untrusted"}))
				must(t, a.ShareFolder(folder, node))
			}
			keep("g", keepsAnother)
			if tc.settled && !tc.since {
				keep("f", keeps) // this device would ask for a sheet itself otherwise
			}
			asked := time.Now()
			if tc.lists != nil {
				var nodes []*pb.SheetNode
				for _, id := range tc.lists {
					nodes = append(nodes, &pb.SheetNode{DeviceId: id[:]})
				}
				made := asked.Add(-time.Hour)
				if tc.since {
					made = asked.Add(time.Millisecond)
				}
				rec, err := vault.Record(vault.NewSheet(make([]byte, 32), []*pb.SheetFolder{{Id: "f", Keys: a.folderKeysPB("f")}}, nodes, made))
				must(t, err)
				time.Sleep(time.Until(made) + time.Millisecond)
				a.receiveRecords(b.ID(), []*pb.RecoveryRecord{rec})
			}
			a.receiveReport(b.ID(), &pb.ProblemReport{Device: idBytes(b), Generated: asked.UnixNano(),
				Problems: []*pb.Problem{{Level: StateWarning, Kind: "no-recovery-sheet", Folder: "f"}}})
			if shown := remoteProblem(a, b, "no-recovery-sheet") != nil; shown == tc.settled {
				t.Errorf("the warning of beta is shown: %v", shown)
			}
		})
	}
}
