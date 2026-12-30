package node

import (
	"bytes"
	"context"
	"net"
	"sync"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	"hlekkr/core/config"
	"hlekkr/core/identity"
	"hlekkr/core/pairing"
	"hlekkr/core/protocol"
	"hlekkr/core/protocol/pb"
	"hlekkr/core/transport"
	"hlekkr/core/vault"
)

// played is a device the test plays, in a real session with a node. An honest
// device drops what it should not have been sent; this one keeps all of it.
type played struct {
	t  *testing.T
	id *identity.Identity
	s  *protocol.Session

	mu  sync.Mutex
	got []*pb.Message
}

func (p *played) OnMessage(_ *protocol.Session, m *pb.Message) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.got = append(p.got, proto.CloneOf(m))
	return nil
}

func (p *played) OnBlockRequest(*protocol.Session, *pb.BlockRequest) *pb.BlockResponse {
	return &pb.BlockResponse{Error: pb.BlockError_BLOCK_NOT_FOUND}
}

// newPlayed makes n know a device, without a session yet.
func newPlayed(t *testing.T, n *tnode, name, trust string) *played {
	t.Helper()
	id, err := identity.Generate()
	if err != nil {
		t.Fatal(err)
	}
	if err := n.AddPeer(config.Peer{ID: id.ID.String(), Name: name, Trust: trust}); err != nil {
		t.Fatal(err)
	}
	return &played{t: t, id: id}
}

// connect opens a session with n, and sends what opens one: a cluster
// configuration, here without a folder.
func (p *played) connect(n *tnode) {
	p.t.Helper()
	raw, err := net.Dial("tcp", n.ListenAddrs()[0])
	if err != nil {
		p.t.Fatal(err)
	}
	c, err := transport.Connect(context.Background(), raw, transport.Options{Identity: p.id, Name: "played"}, n.ID())
	if err != nil {
		p.t.Fatal(err)
	}
	p.s = protocol.NewSession(c, n.ID(), protocol.SessionOptions{PingInterval: time.Second})
	ended := make(chan struct{})
	go func() { defer close(ended); p.s.Run(p) }()
	p.t.Cleanup(func() { p.s.Close("end of the test"); <-ended })
	p.send(&pb.Message{Body: &pb.Message_ClusterConfig{ClusterConfig: &pb.ClusterConfig{}}})
}

// messages returns what the device was sent up to now: it asks for a block
// nobody has, and the answer comes after all that was sent before.
func (p *played) messages() []*pb.Message {
	p.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if _, err := p.s.RequestBlock(ctx, &pb.BlockRequest{Folder: "none", Hash: make([]byte, 32), Size: 1}); err != nil {
		p.t.Fatalf("session with the device played: %v", err)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]*pb.Message(nil), p.got...)
}

func (p *played) send(m *pb.Message) {
	p.t.Helper()
	if err := p.s.Send(m); err != nil {
		p.t.Fatal(err)
	}
}

// Problems name files: the lists go to trusted devices only, when they
// connect and at each change (docs/PROTOCOL.md).
func TestProblemListsGoToTrustedDevicesOnly(t *testing.T) {
	a := newTestNodeWith(t, "alpha", fastReports)
	report := func(name string) {
		a.addNotice(Problem{Level: StateWarning, Kind: "vault-tampered", Folder: name, Name: name + ".odt", Action: "dismiss", Message: "names a file"})
	}
	report("letter")
	waitFor(t, "the list of the device itself", 30*time.Second, func() bool {
		a.mu.Lock()
		defer a.mu.Unlock()
		return a.own != nil && len(a.own.Problems) > 0
	})
	node, friend := newPlayed(t, a, "vps", "untrusted"), newPlayed(t, a, "laptop", "")
	node.connect(a)
	friend.connect(a)
	names := func(p *played) map[string]bool {
		out := map[string]bool{}
		for _, m := range p.messages() {
			for _, problem := range m.GetProblemReport().GetProblems() {
				out[problem.Name] = true
			}
		}
		return out
	}
	// The first list was made before the sessions, the others during them:
	// several, a list sent to all being on its way to each at its own pace.
	for _, name := range []string{"letter", "will", "divorce"} {
		if name != "letter" {
			report(name)
		}
		waitFor(t, "the list naming "+name+".odt, at the trusted device", 30*time.Second, func() bool { return names(friend)[name+".odt"] })
		if got := names(node); len(got) != 0 {
			t.Fatalf("the untrusted node was sent a list of problems that names %v", got)
		}
	}
	if n := len(node.messages()); n == 0 {
		t.Fatal("setup: the untrusted node was sent nothing at all")
	}
}

// Folder keys go to trusted devices only, and are taken from them only. The
// model filters both ways too (core/model): either barrier is enough.
func TestFolderKeysStayAmongTrustedDevices(t *testing.T) {
	a := newTestNode(t, "alpha")
	node, friend := newPlayed(t, a, "vps", "untrusted"), newPlayed(t, a, "laptop", "")
	if err := a.AddFolder(config.Folder{ID: "f", Path: a.folder, Devices: []string{node.id.ID.String(), friend.id.ID.String()}}); err != nil {
		t.Fatal(err)
	}
	own := a.FolderKeyGeneration("f")
	if own == 0 {
		t.Fatal("setup: the folder has no key")
	}
	node.connect(a)
	friend.connect(a)
	keysSent := func(p *played) (n int) {
		for _, m := range p.messages() {
			for _, f := range m.GetClusterConfig().GetFolders() {
				n += len(f.Keys)
			}
		}
		return n
	}
	waitFor(t, "the keys at the trusted device", 30*time.Second, func() bool { return keysSent(friend) > 0 })
	if n := keysSent(node); n != 0 {
		t.Errorf("%d folder keys sent to the untrusted node", n)
	}
	if keys, gen := a.keysFor(node.id.ID, "f"); len(keys) != 0 || gen != 0 {
		t.Errorf("%d folder keys, generation %d, given for the untrusted node", len(keys), gen)
	}

	imposed := func(fill byte) []*pb.FolderKey {
		return []*pb.FolderKey{{Generation: own + 8, Key: bytes.Repeat([]byte{fill}, vault.KeySize)}}
	}
	a.receiveFolderKeys(node.id.ID, "f", imposed(7), own+8)
	if g := a.FolderKeyGeneration("f"); g != own {
		t.Errorf("the untrusted node imposed its key: the folder is now sealed with generation %d", g)
	}
	node.send(&pb.Message{Body: &pb.Message_ClusterConfig{ClusterConfig: &pb.ClusterConfig{Folders: []*pb.ClusterFolder{
		{Id: "f", IndexId: []byte("index"), KeyGeneration: own + 8, Keys: imposed(7)}}}}})
	node.messages()
	if g := a.FolderKeyGeneration("f"); g != own {
		t.Errorf("the untrusted node imposed its key in its configuration: generation %d", g)
	}
	a.receiveFolderKeys(friend.id.ID, "f", imposed(8), own+8)
	if g := a.FolderKeyGeneration("f"); g != own+8 {
		t.Fatalf("setup: the key of the trusted device was not taken: generation %d", g)
	}
}

// The trust of a device known here is decided here: another member may see it
// otherwise, but its announcement changes nothing (docs/CRYPTO.md §4).
func TestAnnouncementChangesNoTrust(t *testing.T) {
	a := newTestNode(t, "alpha")
	member := newPlayed(t, a, "beta", "")
	node, laptop := newPlayed(t, a, "vps", "untrusted"), newPlayed(t, a, "laptop", "trusted")
	newcomer, err := identity.Generate()
	if err != nil {
		t.Fatal(err)
	}
	member.connect(a)
	for _, d := range []struct {
		id    *identity.Identity
		trust pb.TrustLevel
	}{{node.id, pb.TrustLevel_TRUSTED}, {laptop.id, pb.TrustLevel_UNTRUSTED}, {newcomer, pb.TrustLevel_TRUSTED}} {
		st, err := pairing.Announce(member.id, pairing.AnnounceInfo{Keys: pairing.KeysOf(d.id), Name: "announced", Trust: d.trust}, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		member.send(&pb.Message{Body: &pb.Message_DeviceAnnounce{DeviceAnnounce: &pb.DeviceAnnounce{Statement: st.Signed}}})
	}
	// Announced last, it is the sign that the others were dealt with.
	waitFor(t, "the device that was not known", 30*time.Second, func() bool { return trustOfPeer(a, newcomer.ID) == "trusted" })
	for _, d := range []struct {
		p    *played
		want string
	}{{node, "untrusted"}, {laptop, "trusted"}} {
		if a.group.Announcement(d.p.id.ID) == nil {
			t.Fatalf("setup: the announcement of the %s device was not recorded", d.want)
		}
		if got := trustOfPeer(a, d.p.id.ID); got != d.want {
			t.Errorf("an announcement turned a device known as %s into a %s one", d.want, got)
		}
	}
}
