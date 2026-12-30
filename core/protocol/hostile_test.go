package protocol

import (
	"bytes"
	"encoding/binary"
	"errors"
	"net"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"

	"hlekkr/core/identity"
	"hlekkr/core/protocol/pb"
)

// field encodes b as field num of a message.
func field(num protowire.Number, b []byte) []byte {
	return protowire.AppendBytes(protowire.AppendTag(nil, num, protowire.BytesType), b)
}

// empties is n times the field num, with nothing in it: two bytes each.
func empties(num protowire.Number, n int) []byte { return bytes.Repeat(field(num, nil), n) }

// An empty element takes two bytes in a frame and a hundred times that once
// decoded: a frame that holds millions of them is refused before anything is
// allocated for them, at any depth.
func TestTooManyElementsAreRefusedBeforeDecoding(t *testing.T) {
	const n = MaxMessageSize/2 - 64
	file := func(b []byte) []byte { return field(5, field(3, b)) }
	for name, body := range map[string][]byte{
		"index entries":          field(5, empties(3, n)),
		"blocks of an entry":     file(empties(9, n)),
		"counters of a version":  file(field(7, empties(1, n))),
		"ancestors of an entry":  file(empties(13, n)),
		"sealed entries":         field(6, empties(3, n)),
		"blocks of an envelope":  field(6, field(3, field(1, empties(6, n)))),
		"folders":                field(4, empties(2, n)),
		"devices of a folder":    field(4, field(2, empties(4, n))),
		"addresses":              field(4, empties(3, n)),
		"addresses announced":    field(9, field(1, field(1, empties(9, n)))),
		"problems":               field(14, empties(3, n)),
		"keys to forget":         field(13, empties(4, n)),
		"an index, then folders": append(field(5, nil), field(4, empties(2, 400_000))...),
	} {
		t.Run(name, func(t *testing.T) {
			var before, after runtime.MemStats
			runtime.ReadMemStats(&before)
			_, err := Decode(body)
			runtime.ReadMemStats(&after)
			if err == nil {
				t.Fatalf("a message of %d MiB with %d elements was accepted", len(body)>>20, n)
			}
			if got := after.TotalAlloc - before.TotalAlloc; got > 4<<20 {
				t.Fatalf("refusing it took %d MiB", got>>20)
			}
		})
	}
}

// What a device really sends goes through: the entry of the largest file a
// frame can describe, full batches, a group of many devices and folders.
func TestLargeLegitimateMessagesAreAccepted(t *testing.T) {
	version := func(n int) *pb.Vector {
		v := &pb.Vector{}
		for i := range n {
			v.Counters = append(v.Counters, &pb.Counter{Id: 1<<63 + uint64(i), Value: 1_800_000_000})
		}
		return v
	}
	hash := bytes.Repeat([]byte{0xab}, 32)
	// The longest version a device accepts (index.ValidateVector), and blocks
	// up to the end of the frame.
	huge := &pb.FileInfo{Name: "disk.img", Version: version(10_000), Sequence: 1 << 50}
	block := &pb.BlockInfo{Hash: hash, Size: 1 << 20}
	for range (MaxMessageSize - 1<<10 - proto.Size(huge)) / (proto.Size(block) + 2) {
		huge.Blocks = append(huge.Blocks, block)
	}

	batch := &pb.IndexUpdate{Folder: "f", IndexId: hash[:8]}
	for i := range 1000 {
		fi := &pb.FileInfo{Name: strings.Repeat("d/", 40), Version: version(32), Sequence: uint64(i)}
		for range 64 {
			fi.Ancestors = append(fi.Ancestors, hash)
		}
		for range 100 {
			fi.Blocks = append(fi.Blocks, &pb.BlockInfo{Hash: hash, Size: 1 << 20})
		}
		batch.Files = append(batch.Files, fi)
	}

	env := &pb.Envelope{Folder: "f", FileId: hash, Version: version(3)}
	for range 140_000 {
		env.Blocks = append(env.Blocks, &pb.EncryptedBlock{Id: hash, Size: 1<<20 + 16})
	}
	envelope, err := proto.Marshal(env)
	if err != nil {
		t.Fatal(err)
	}

	cc := &pb.ClusterConfig{DeviceName: "d"}
	for range 200 {
		f := &pb.ClusterFolder{Id: "f", Keys: []*pb.FolderKey{{Key: hash}}}
		for range 100 {
			f.Devices = append(f.Devices, hash)
		}
		cc.Folders = append(cc.Folders, f)
	}
	for range 1000 {
		cc.Statements = append(cc.Statements, largestStatement(t))
	}

	for name, m := range map[string]*pb.Message{
		"the largest entry": {Body: &pb.Message_IndexUpdate{IndexUpdate: &pb.IndexUpdate{Folder: "f", Files: []*pb.FileInfo{huge}}}},
		"a full batch":      {Body: &pb.Message_IndexUpdate{IndexUpdate: batch}},
		"a sealed entry": {Body: &pb.Message_SealedIndexUpdate{SealedIndexUpdate: &pb.SealedIndexUpdate{
			Folder: "f", Files: []*pb.SealedFile{{Envelope: envelope, Sealed: make([]byte, 10<<20)}}}}},
		"a large group": {Body: &pb.Message_ClusterConfig{ClusterConfig: cc}},
	} {
		var buf bytes.Buffer
		if err := WriteMessage(&buf, m); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		out, err := ReadMessage(&buf, MaxMessageSize)
		if err != nil || !proto.Equal(m, out) {
			t.Errorf("%s: refused or changed: %v", name, err)
		}
	}
}

// largestStatement is as large as a device accepts them, whoever signed it:
// 16 addresses and 64 other statements named, twice over to leave room for
// another list. A device relays what it accepted: refusing that would cut it
// off from the group.
func largestStatement(t *testing.T) *pb.SignedStatement {
	t.Helper()
	body, err := proto.Marshal(&pb.StatementBody{
		Addresses:  slices.Repeat([]string{"192.0.2.1:22100"}, 16),
		Supersedes: slices.Repeat([][]byte{bytes.Repeat([]byte{0xab}, 32)}, 2*64),
	})
	if err != nil {
		t.Fatal(err)
	}
	return &pb.SignedStatement{Body: body, SigEd25519: make([]byte, 64), SigMldsa: make([]byte, 3309)}
}

// An envelope that is not one is the business of who opens the entry, which
// refuses that entry alone.
func TestMalformedEnvelopeIsLeftToTheVault(t *testing.T) {
	m := &pb.Message{Body: &pb.Message_SealedIndexUpdate{SealedIndexUpdate: &pb.SealedIndexUpdate{
		Folder: "f", Files: []*pb.SealedFile{{Envelope: []byte{0xff, 0xff}, Sequence: 1}}}}}
	b, err := proto.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Decode(b); err != nil {
		t.Fatal(err)
	}
}

// Only a pairing request is read from a device that is not known, whatever
// it sends.
func TestReadPairRequest(t *testing.T) {
	frame := func(body []byte) *bytes.Reader {
		return bytes.NewReader(append(binary.BigEndian.AppendUint32(nil, uint32(len(body))), body...))
	}
	want := &pb.PairRequest{Token: []byte("token"), DeviceName: "new", Addresses: []string{"192.0.2.1:22100"}}
	b, err := proto.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	got, err := ReadPairRequest(frame(field(2, b)), 1<<20)
	if err != nil || !proto.Equal(got, want) {
		t.Fatalf("got %v, %v", got, err)
	}
	group := &pb.PairRequest{Token: []byte("token")}
	for proto.Size(group) < 2<<20-10<<10 {
		group.Statements = append(group.Statements, largestStatement(t))
	}
	if b, err := proto.Marshal(group); err != nil {
		t.Fatal(err)
	} else if _, err := ReadPairRequest(frame(field(2, b)), 2<<20); err != nil {
		t.Errorf("a request that describes a group in 2 MiB, %d statements: %v", len(group.Statements), err)
	}
	for name, body := range map[string][]byte{
		"an index":                       field(5, field(3, nil)),
		"a cluster configuration":        field(4, field(1, []byte("d"))),
		"a request, then an index":       append(field(2, b), field(5, nil)...),
		"a request of a million devices": field(2, empties(3, 500_000)),
		"nothing":                        nil,
	} {
		if _, err := ReadPairRequest(frame(body), 1<<20); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if _, err := ReadPairRequest(frame(field(2, make([]byte, 1<<20))), 1<<20); !errors.Is(err, ErrTooLarge) {
		t.Errorf("a frame over the limit: %v", err)
	}
}

// A message that cannot be built here says so to the caller: nothing was
// written, and the session goes on.
func TestMessageThatCannotBeSentKeepsTheSession(t *testing.T) {
	sa, sb, _, _ := sessions(t, SessionOptions{}, &handler{block: echoBlocks}, &handler{block: echoBlocks})
	for name, m := range map[string]*pb.Message{
		"a text that is not UTF-8": {Body: &pb.Message_ProblemReport{ProblemReport: &pb.ProblemReport{
			Problems: []*pb.Problem{{Name: "caf\xe9.txt"}}}}},
		"a message larger than a frame": {Body: &pb.Message_IndexUpdate{IndexUpdate: &pb.IndexUpdate{
			IndexId: make([]byte, MaxMessageSize+1)}}},
	} {
		if err := sa.Send(m); !errors.Is(err, ErrNotSent) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
	resp, err := sa.RequestBlock(t.Context(), &pb.BlockRequest{Name: "x"})
	if err != nil || string(resp.Data) != "x" {
		t.Fatalf("block after them: %v, %v", resp, err)
	}
	if sa.Err() != nil || sb.Err() != nil {
		t.Fatalf("session closed: %v / %v", sa.Err(), sb.Err())
	}
}

// readConn hands over what it holds, even once closed, as a TLS connection
// does with what it had already decrypted.
type readConn struct {
	net.Conn
	held bytes.Buffer
}

func (c *readConn) Read(b []byte) (int, error)  { return c.held.Read(b) }
func (c *readConn) Write(b []byte) (int, error) { return len(b), nil }

type closingHandler struct{ handled int }

func (h *closingHandler) OnMessage(s *Session, _ *pb.Message) error {
	h.handled++
	s.Close("replaced")
	return nil
}
func (h *closingHandler) OnBlockRequest(*Session, *pb.BlockRequest) *pb.BlockResponse { return nil }

// Once a session is closed, what had been read with it is not handled: it
// would be taken for what the session that replaced it brings.
func TestNothingIsHandledOnceClosed(t *testing.T) {
	a, b := net.Pipe()
	defer b.Close()
	c := &readConn{Conn: a}
	for range 3 {
		if err := WriteMessage(&c.held, &pb.Message{Body: &pb.Message_IndexUpdate{IndexUpdate: &pb.IndexUpdate{Folder: "f"}}}); err != nil {
			t.Fatal(err)
		}
	}
	s := NewSession(c, identity.DeviceID{1}, SessionOptions{})
	h := &closingHandler{}
	err := s.Run(h)
	if h.handled != 1 {
		t.Fatalf("%d messages handled, want 1", h.handled)
	}
	if err == nil || !strings.Contains(err.Error(), "replaced") {
		t.Fatalf("err = %v", err)
	}
}

// The reason a peer gives is shown and logged: it is cut to a size and a
// form that can be.
func TestCloseReasonIsBounded(t *testing.T) {
	sa, _, _, eb := sessions(t, SessionOptions{}, &handler{block: echoBlocks}, &handler{block: echoBlocks})
	reason := "bye\x1b[2J\r\n" + strings.Repeat("é", 1<<20)
	if err := sa.Send(&pb.Message{Body: &pb.Message_Close{Close: &pb.Close{Reason: reason}}}); err != nil {
		t.Fatal(err)
	}
	var pc *PeerClosedError
	if err := <-eb; !errors.As(err, &pc) {
		t.Fatalf("err = %v", err)
	}
	if len(pc.Reason) > 1<<10 || strings.ContainsAny(pc.Reason, "\x1b\r\n") || !strings.HasPrefix(pc.Reason, "bye [2J") || strings.ContainsRune(pc.Reason, '\uFFFD') {
		t.Fatalf("reason of %d bytes: %.40q", len(pc.Reason), pc.Reason)
	}
}

// A peer that asks for more blocks than it may, without reading the answers,
// costs neither a goroutine nor memory per request: the refusals wait in a
// queue, and past its end the session is closed.
func TestRefusalsToAPeerThatDoesNotRead(t *testing.T) {
	a, b := net.Pipe()
	defer b.Close()
	s := begun(a, identity.DeviceID{1}, SessionOptions{MaxPendingRequests: 4})
	served := make(chan struct{})
	defer close(served)
	h := &handler{block: func(req *pb.BlockRequest) *pb.BlockResponse { <-served; return echoBlocks(req) }}
	ended := make(chan error, 1)
	go func() { ended <- s.Run(h) }()
	before := runtime.NumGoroutine()
	peak := 0
	b.SetWriteDeadline(time.Now().Add(time.Minute))
	for i := range 200_000 {
		if err := WriteMessage(b, &pb.Message{Body: &pb.Message_BlockRequest{BlockRequest: &pb.BlockRequest{Id: uint64(i)}}}); err != nil {
			break
		}
		if i%1000 == 0 {
			peak = max(peak, runtime.NumGoroutine()-before)
		}
	}
	if peak > 50 {
		t.Errorf("%d goroutines for a peer that does not read", peak)
	}
	select {
	case err := <-ended:
		if err == nil || !strings.Contains(err.Error(), "block requests") {
			t.Fatalf("closed for %v", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("the session goes on")
	}
}
