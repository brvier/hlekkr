package model

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"

	"hlekkr/core/engine"
	"hlekkr/core/identity"
	"hlekkr/core/index"
	"hlekkr/core/protocol/pb"
	"hlekkr/core/vault"
)

// What an untrusted node is sent, and what is accepted from it (SPEC.md §14,
// docs/CRYPTO.md §6), seen on the wire. The test plays the other device: an
// honest node drops what it should not have received and never sends what it
// should not, so two ordinary devices facing each other prove nothing here.

// wiretap is a session with a device that the test plays. It keeps every
// message that device is sent.
type wiretap struct {
	to     identity.DeviceID
	sent   []*pb.Message
	closed string
	// serve answers the block requests; without it, the device has none.
	serve func(*pb.BlockRequest) *pb.BlockResponse
}

func (w *wiretap) DeviceID() identity.DeviceID { return w.to }
func (w *wiretap) RemoteAddr() string          { return "wiretap" }
func (w *wiretap) Close(reason string)         { w.closed = "closed: " + reason }

func (w *wiretap) Send(m *pb.Message) error {
	w.sent = append(w.sent, proto.CloneOf(m))
	return nil
}

func (w *wiretap) RequestBlock(_ context.Context, req *pb.BlockRequest) (*pb.BlockResponse, error) {
	if w.serve == nil {
		return nil, errors.New("no block here")
	}
	return w.serve(req), nil
}

// folders lists the folders of every cluster configuration sent.
func (w *wiretap) folders() (out []*pb.ClusterFolder) {
	for _, m := range w.sent {
		out = append(out, m.GetClusterConfig().GetFolders()...)
	}
	return out
}

// holding is a trusted device that shares folder "f" with an untrusted node
// and with a friend, a trusted device. The test plays both.
type holding struct {
	*side
	key          *vault.Key
	node, friend *wiretap
	events       []Event
	keysFrom     []identity.DeviceID // who sent keys that were handed over
}

const sharedLabel = "Medical records"

func newHolding(t *testing.T) *holding {
	t.Helper()
	h := &holding{side: newSide(t, "a"), key: mustKey(t, 1, 7),
		node:   &wiretap{to: identity.ComputeID([]byte("node"), nil)},
		friend: &wiretap{to: identity.ComputeID([]byte("friend"), nil)}}
	ring := vault.NewKeyring("f", []*vault.Key{h.key})
	h.m.hooks.Event = func(e Event) { h.events = append(h.events, e) }
	h.m.hooks.Keyring = func(string) *vault.Keyring { return ring }
	// Given to whoever it is asked for: keeping it from a node is the
	// model's business here.
	h.m.hooks.KeysFor = func(identity.DeviceID, string) ([]*pb.FolderKey, uint32) {
		return []*pb.FolderKey{{Generation: 1, Key: h.key.Raw()}}, 1
	}
	h.m.hooks.FolderKeys = func(from identity.DeviceID, _ string, _ []*pb.FolderKey, _ uint32) {
		h.keysFrom = append(h.keysFrom, from)
	}
	h.m.SetDevice(Device{ID: h.node.to, Trust: Untrusted})
	h.m.SetDevice(Device{ID: h.friend.to, Trust: Trusted})
	h.addFolder(h.node.to)
	h.m.AddFolder(FolderSpec{Engine: engine.Config{ID: "f", Label: sharedLabel, MaxBlockParallelism: 1}.WithDefaults(),
		Devices: []identity.DeviceID{h.node.to, h.friend.to}}, h.eng)
	return h
}

// receive handles a message as if the device had sent it.
func (s *side) receive(from *wiretap, m *pb.Message) {
	s.t.Helper()
	if err := s.m.OnMessage(from, m); err != nil {
		s.t.Fatal(err)
	}
}

func clusterConfig(folders ...*pb.ClusterFolder) *pb.Message {
	return &pb.Message{Body: &pb.Message_ClusterConfig{ClusterConfig: &pb.ClusterConfig{Folders: folders}}}
}

func indexUpdate(from *wiretap, files ...*pb.FileInfo) *pb.Message {
	return &pb.Message{Body: &pb.Message_IndexUpdate{IndexUpdate: &pb.IndexUpdate{Folder: "f", IndexId: from.to[:8], Files: files}}}
}

// connect opens a session with a device that shares "f" as well.
func (s *side) connect(w *wiretap) {
	s.t.Helper()
	if !s.m.OnConnected(w) {
		s.t.Fatal("session refused")
	}
	s.receive(w, clusterConfig(&pb.ClusterFolder{Id: "f", IndexId: w.to[:8]}))
}

func (s *side) write(files map[string]string) {
	s.t.Helper()
	for name, data := range files {
		if err := s.fs.WriteFile(name, []byte(data), s.now); err != nil {
			s.t.Fatal(err)
		}
	}
	if _, err := s.eng.Scan(context.Background()); err != nil {
		s.t.Fatal(err)
	}
}

// deletionOf is the entry of a device that deleted the file as it is here.
func (s *side) deletionOf(name string, by identity.DeviceID) *pb.FileInfo {
	s.t.Helper()
	fi, err := s.eng.DB().Local(name)
	if err != nil || fi == nil {
		s.t.Fatalf("local entry of %s: %v, %v", name, fi, err)
	}
	return &pb.FileInfo{Name: name, Type: fi.Type, Deleted: true, Sequence: 1,
		Version: index.Update(fi.Version, by.ShortID(), s.now.Unix()+1), ModifiedBy: by.ShortID()}
}

func (s *side) pull() {
	s.t.Helper()
	if _, err := s.eng.Pull(context.Background(), s.m); err != nil {
		s.t.Fatal(err)
	}
}

func hashOf(data string) []byte {
	h := sha256.Sum256([]byte(data))
	return h[:]
}

// Everything the node is sent, blocks included, hides the label of the
// folder, its key, the devices that share it, and the names, link targets,
// contents and content hashes of its files. The friend gets all of it: the
// same search finds each one in what it is sent.
func TestNothingReadableIsSentToANode(t *testing.T) {
	h := newHolding(t)
	files := map[string]string{
		"diagnosis.txt":         "what only the family may read",
		"scans-2024/report.txt": "the content of another file",
	}
	if err := h.fs.Symlink("target-of-the-link", "shortcut"); err != nil {
		t.Fatal(err)
	}
	h.write(files)
	secrets := map[string][]byte{
		"the folder's label":      []byte(sharedLabel),
		"the folder key":          h.key.Raw(),
		"the friend's device ID":  h.friend.to[:],
		"a file name":             []byte("diagnosis.txt"),
		"a directory name":        []byte("scans-2024"),
		"the name of a link":      []byte("shortcut"),
		"the target of a link":    []byte("target-of-the-link"),
		"the hash of a content":   hashOf(files["diagnosis.txt"]),
		"the content of a file":   []byte(files["diagnosis.txt"]),
		"the content of a second": []byte(files["scans-2024/report.txt"]),
	}
	h.connect(h.node)
	h.connect(h.friend)

	received := func(w *wiretap) []byte {
		var all []byte
		for _, m := range w.sent {
			b, err := proto.Marshal(m)
			if err != nil {
				t.Fatal(err)
			}
			all = append(all, b...)
		}
		return all
	}
	toNode, toFriend := received(h.node), received(h.friend)
	entries := 0
	for _, m := range h.node.sent {
		if m.GetIndexUpdate() != nil {
			t.Error("a plaintext index was sent to the node")
		}
		for _, sf := range m.GetSealedIndexUpdate().GetFiles() {
			entries++
			env, err := vault.ParseEnvelope("f", sf)
			if err != nil {
				t.Fatal(err)
			}
			for _, b := range env.Blocks {
				resp := h.m.HandleBlockRequest(h.node.to, &pb.BlockRequest{Folder: "f", Hash: b.Id, Size: b.Size, Encrypted: true})
				if resp.Error != pb.BlockError_BLOCK_OK {
					t.Fatalf("encrypted block refused to the node: %v", resp.Error)
				}
				toNode = append(toNode, resp.Data...)
			}
		}
	}
	if entries != 4 { // two files, a directory and a link
		t.Fatalf("%d sealed entries sent to the node, want 4", entries)
	}
	for _, data := range files {
		for name := range files {
			resp := h.m.HandleBlockRequest(h.friend.to, &pb.BlockRequest{Folder: "f", Name: name, Hash: hashOf(data), Size: uint32(len(data))})
			toFriend = append(toFriend, resp.Data...)
		}
	}
	for what, secret := range secrets {
		if bytes.Contains(toNode, secret) {
			t.Errorf("%s was sent to the untrusted node", what)
		}
		if !bytes.Contains(toFriend, secret) {
			t.Errorf("setup: %s is not in what the trusted device was sent", what)
		}
	}
	for _, cf := range h.node.folders() {
		if cf.Label != "" || len(cf.Devices) != 0 || len(cf.Keys) != 0 || cf.KeyGeneration != 0 {
			t.Errorf("the node was told of folder %s: label %q, %d devices, %d keys, generation %d",
				cf.Id, cf.Label, len(cf.Devices), len(cf.Keys), cf.KeyGeneration)
		}
	}
}

// A node that asks for a block in plaintext, or by the hash of its content,
// gets nothing.
func TestNodeGetsNoPlaintextBlock(t *testing.T) {
	h := newHolding(t)
	const secret = "nobody but trusted devices reads this"
	h.write(map[string]string{"doc": secret})
	h.connect(h.node)
	h.connect(h.friend)
	req := &pb.BlockRequest{Folder: "f", Name: "doc", Hash: hashOf(secret), Size: uint32(len(secret))}
	if resp := h.m.HandleBlockRequest(h.friend.to, req); string(resp.Data) != secret {
		t.Fatalf("setup: the block refused to a trusted device: %v", resp.Error)
	}
	if resp := h.m.HandleBlockRequest(h.node.to, req); resp.Error != pb.BlockError_BLOCK_NOT_SHARED || len(resp.Data) != 0 {
		t.Fatalf("a plaintext block served to the untrusted node: %v, %q", resp.Error, resp.Data)
	}
	req.Encrypted, req.Size = true, uint32(len(secret))+vault.Overhead
	if resp := h.m.HandleBlockRequest(h.node.to, req); resp.Error == pb.BlockError_BLOCK_OK || len(resp.Data) != 0 {
		t.Fatalf("a block served to the node by the hash of its content: %v, %d bytes", resp.Error, len(resp.Data))
	}
}

// A node that announces entries in plaintext changes nothing: whoever runs it
// could otherwise delete or replace every file without any key.
func TestPlaintextIndexOfANodeIsIgnored(t *testing.T) {
	h := newHolding(t)
	files := map[string]string{}
	for i := range 10 {
		files[fmt.Sprintf("doc-%d", i)] = fmt.Sprintf("the only copy of document %d", i)
	}
	h.write(files)
	h.connect(h.node)
	h.connect(h.friend)
	forged := func(by identity.DeviceID) []*pb.FileInfo {
		return []*pb.FileInfo{h.deletionOf("doc-0", by),
			{Name: "planted", Type: pb.FileType_DIRECTORY, Permissions: 0o755, Sequence: 2, Version: vec(by.ShortID(), 1), ModifiedBy: by.ShortID()}}
	}
	h.receive(h.node, indexUpdate(h.node, forged(h.node.to)...))
	h.pull()
	for _, name := range []string{"doc-0", "planted"} {
		if fi, err := h.eng.DB().Remote(h.node.to, name); err != nil || fi != nil {
			t.Errorf("the plaintext entry of the node for %s was kept: %v, %v", name, fi, err)
		}
	}
	if got, err := h.fs.ReadFile("doc-0"); err != nil || string(got) != files["doc-0"] {
		t.Fatalf("the untrusted node deleted a file: %q, %v", got, err)
	}
	if _, err := h.fs.Lstat("planted"); err == nil {
		t.Fatal("the untrusted node created a directory")
	}

	// The same entries from the trusted device are applied: they were valid.
	h.receive(h.friend, indexUpdate(h.friend, forged(h.friend.to)...))
	h.pull()
	if _, err := h.fs.Lstat("doc-0"); err == nil {
		t.Fatal("setup: the deletion is not applied from a trusted device either")
	}
	if _, err := h.fs.Lstat("planted"); err != nil {
		t.Fatalf("setup: the directory is not created from a trusted device either: %v", err)
	}
}

// Folder keys only ever come from trusted devices: with one of its own, a
// node would seal what it wants.
func TestKeysOfANodeAreIgnored(t *testing.T) {
	h := newHolding(t)
	h.connect(h.node)
	h.connect(h.friend)
	withKey := clusterConfig(&pb.ClusterFolder{Id: "f", IndexId: []byte("x"), KeyGeneration: 9,
		Keys: []*pb.FolderKey{{Generation: 9, Key: make([]byte, vault.KeySize)}}})
	h.receive(h.node, withKey)
	h.receive(h.friend, withKey)
	if !slices.Equal(h.keysFrom, []identity.DeviceID{h.friend.to}) {
		t.Fatalf("keys taken from %v, want the trusted device only", h.keysFrom)
	}
}

// A trusted device that a folder is not shared with learns nothing of it and
// changes nothing in it.
func TestFolderIsClosedToOtherTrustedDevices(t *testing.T) {
	h := newHolding(t)
	files := map[string]string{}
	for i := range 10 {
		files[fmt.Sprintf("doc-%d", i)] = fmt.Sprintf("shared with the friend, document %d", i)
	}
	h.write(files)
	other := &wiretap{to: identity.ComputeID([]byte("other"), nil)}
	h.m.SetDevice(Device{ID: other.to, Trust: Trusted})
	h.connect(other)
	for _, cf := range other.folders() {
		t.Errorf("folder %q announced to a device it is not shared with", cf.Id)
	}
	for _, m := range other.sent {
		if m.GetIndexUpdate() != nil || m.GetSealedIndexUpdate() != nil {
			t.Error("the index of the folder sent to a device it is not shared with")
		}
	}
	secret := files["doc-0"]
	for _, req := range []*pb.BlockRequest{
		{Folder: "f", Name: "doc-0", Hash: hashOf(secret), Size: uint32(len(secret))},
		{Folder: "f", Hash: hashOf(secret), Size: uint32(len(secret)) + vault.Overhead, Encrypted: true},
	} {
		if resp := h.m.HandleBlockRequest(other.to, req); resp.Error != pb.BlockError_BLOCK_NOT_SHARED || len(resp.Data) != 0 {
			t.Errorf("a block served to a device the folder is not shared with: %v, %d bytes", resp.Error, len(resp.Data))
		}
	}
	h.receive(other, indexUpdate(other, h.deletionOf("doc-0", other.to)))
	h.pull()
	if got, err := h.fs.ReadFile("doc-0"); err != nil || string(got) != secret {
		t.Fatalf("a device the folder is not shared with deleted a file: %q, %v", got, err)
	}
}

// A node proposes no folder: accepting one would create it with the node as
// the only source. An offer that its trusted device withdraws goes to another
// trusted device that still lists the folder, never to a node.
func TestNodeProposesNoFolder(t *testing.T) {
	h := newHolding(t)
	second := &wiretap{to: identity.ComputeID([]byte("second"), nil)}
	h.m.SetDevice(Device{ID: second.to, Trust: Trusted})
	h.connect(h.node)
	h.connect(h.friend)
	h.connect(second)
	lists := func(w *wiretap, ids ...string) {
		t.Helper()
		var folders []*pb.ClusterFolder
		for _, id := range append(ids, "f") {
			folders = append(folders, &pb.ClusterFolder{Id: id, Label: "label of " + id, IndexId: w.to[:8]})
		}
		h.receive(w, clusterConfig(folders...))
	}
	offers := func() string {
		var out []string
		for _, o := range h.m.Offered() {
			out = append(out, o.ID+" by "+map[string]string{h.node.to.String(): "node", h.friend.to.String(): "friend", second.to.String(): "second"}[o.Device])
		}
		return strings.Join(out, ", ")
	}
	lists(h.node, "planted", "g")
	if got := offers(); got != "" {
		t.Fatalf("proposed by the untrusted node: %s", got)
	}
	for _, e := range h.events {
		if e.Type == "folder-offered" {
			t.Fatalf("the offer of the untrusted node was announced: %+v", e)
		}
	}
	lists(h.friend, "g")
	lists(second, "g")
	if got := offers(); got != "g by friend" {
		t.Fatalf("offers: %q", got)
	}
	lists(h.friend)
	if got := offers(); got != "g by second" {
		t.Fatalf("offers once the first device withdrew: %q", got)
	}
	lists(second)
	if got := offers(); got != "" {
		t.Fatalf("offers once every trusted device withdrew: %q", got)
	}
}

// A device that is not known gets no session and is sent nothing, not even
// the name of this one.
func TestUnknownDeviceIsSentNothing(t *testing.T) {
	h := newHolding(t)
	stranger := &wiretap{to: identity.ComputeID([]byte("stranger"), nil)}
	if h.m.OnConnected(stranger) {
		t.Fatal("a session was opened with an unknown device")
	}
	if len(stranger.sent) != 0 || stranger.closed == "" || h.m.Connected(stranger.to) {
		t.Fatalf("unknown device: %d messages sent, connection %q", len(stranger.sent), stranger.closed)
	}
}

// Files over this device's limit (a phone on mobile data) are not served,
// whoever asks: a device that has not learnt the limit yet still asks.
func TestFilesOverTheLimitAreNotServed(t *testing.T) {
	h := newHolding(t)
	small, large := "a short note", strings.Repeat("a long video ", 1000)
	h.write(map[string]string{"small": small, "large": large})
	h.connect(h.friend)
	ask := func(name, data string) *pb.BlockResponse {
		return h.m.HandleBlockRequest(h.friend.to, &pb.BlockRequest{Folder: "f", Name: name, Hash: hashOf(data), Size: uint32(len(data))})
	}
	h.m.SetSizeLimit("f", 1000)
	if resp := ask("large", large); resp.Error != pb.BlockError_BLOCK_BUSY || len(resp.Data) != 0 {
		t.Fatalf("a file over the limit: %v, %d bytes", resp.Error, len(resp.Data))
	}
	if resp := ask("small", small); string(resp.Data) != small {
		t.Fatalf("a file under the limit: %v", resp.Error)
	}
	h.m.SetSizeLimit("f", 0)
	if resp := ask("large", large); string(resp.Data) != large {
		t.Fatalf("the limit lifted: %v", resp.Error)
	}
}

// Two untrusted nodes that keep the same folder exchange nothing: what one
// gives the other would come from no trusted device.
func TestTwoNodesExchangeNothing(t *testing.T) {
	key := mustKey(t, 1, 1)
	g := newGroup(t)
	a := g.add("a", key)
	a.write("doc", "content of the document")
	a.connect(-1)
	g.settle()
	entries, err := g.store().LocalSince(0, 10)
	if err != nil || len(entries) != 1 {
		t.Fatalf("setup: %d entries on the node, %v", len(entries), err)
	}
	env, err := vault.ParseEnvelope("f", entries[0])
	if err != nil {
		t.Fatal(err)
	}
	forged, err := key.Seal(&pb.FileInfo{Name: "planted", Type: pb.FileType_DIRECTORY, Sequence: 1, Version: vec(42, 1)})
	if err != nil {
		t.Fatal(err)
	}

	// exchange plays a device that keeps the folder too, and tells what the
	// node gave it and took from it.
	exchange := func(name string, trust Trust) (told, served, taken bool) {
		t.Helper()
		w := &wiretap{to: identity.ComputeID([]byte(name), nil)}
		g.node.m.SetDevice(Device{ID: w.to, Name: name, Trust: trust})
		g.members = append(g.members, w.to)
		g.node.m.AddVault(FolderSpec{Engine: engine.Config{ID: "f"}, Devices: slices.Clone(g.members)}, g.node.vf)
		if !g.node.m.OnConnected(w) {
			t.Fatal("session refused")
		}
		for _, m := range []*pb.Message{
			clusterConfig(&pb.ClusterFolder{Id: "f", IndexId: w.to[:8]}),
			{Body: &pb.Message_SealedIndexUpdate{SealedIndexUpdate: &pb.SealedIndexUpdate{Folder: "f", IndexId: w.to[:8], Files: []*pb.SealedFile{forged}}}},
		} {
			if err := g.node.m.OnMessage(w, m); err != nil {
				t.Fatal(err)
			}
		}
		for _, m := range w.sent {
			told = told || len(m.GetClusterConfig().GetFolders()) > 0 || m.GetSealedIndexUpdate() != nil
		}
		resp := g.node.m.HandleBlockRequest(w.to, &pb.BlockRequest{Folder: "f", Hash: env.Blocks[0].Id, Size: env.Blocks[0].Size, Encrypted: true})
		idx, _, err := g.store().RemoteState(w.to)
		if err != nil {
			t.Fatal(err)
		}
		return told, len(resp.Data) > 0, idx != nil
	}
	if told, served, taken := exchange("second node", Untrusted); told || served || taken {
		t.Errorf("with another untrusted node: told of the folder %v, a block served %v, entries taken %v", told, served, taken)
	}
	if told, served, taken := exchange("trusted device", Trusted); !told || !served || !taken {
		t.Errorf("setup, with a trusted device: told of the folder %v, a block served %v, entries taken %v", told, served, taken)
	}
}

// Only a trusted device that shares the vault may have a key forgotten: the
// entries under it may be the last copies.
func TestPurgeAskedByAnotherDeviceIsIgnored(t *testing.T) {
	k1, k2 := mustKey(t, 1, 1), mustKey(t, 2, 5)
	g := newGroup(t)
	a := g.add("a", k1)
	const n = 5
	for i := range n {
		a.write(content(i))
	}
	a.connect(-1)
	g.settle()
	a.disconnect()
	files, err := a.db.LocalSince(0, 100)
	if err != nil || len(files) != n {
		t.Fatalf("setup: %d files, %v", len(files), err)
	}
	g.adopt(a, k2, files...)
	request := &pb.Message{Body: &pb.Message_VaultPurge{VaultPurge: &pb.VaultPurge{Folder: "f", Generation: 2, KeepKeyId: k2.ID,
		ForgetKeyIds: [][]byte{k1.ID}, IndexId: g.store().IndexID(), MaxSequence: g.store().Sequence()}}}
	ask := func(name string, trust Trust, shared bool) {
		t.Helper()
		w := &wiretap{to: identity.ComputeID([]byte(name), nil)}
		g.node.m.SetDevice(Device{ID: w.to, Name: name, Trust: trust})
		if shared {
			g.members = append(g.members, w.to)
			g.node.m.AddVault(FolderSpec{Engine: engine.Config{ID: "f"}, Devices: slices.Clone(g.members)}, g.node.vf)
		}
		if !g.node.m.OnConnected(w) {
			t.Fatal("session refused")
		}
		if err := g.node.m.OnMessage(w, request); err != nil {
			t.Fatal(err)
		}
	}
	ask("not in the folder", Trusted, false)
	ask("another node", Untrusted, true)
	if got := g.kept(); got[1] != n || got[2] != n {
		t.Fatalf("entries by key after requests nobody may make: %v", got)
	}
	ask("in the folder", Trusted, true)
	if got := g.kept(); got[1] != 0 || got[2] != n {
		t.Fatalf("setup: the same request by a device of the folder left %v", got)
	}
}
