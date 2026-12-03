package protocol

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"testing"

	"google.golang.org/protobuf/proto"

	"hlekkr/core/protocol/pb"
)

func TestRoundTrip(t *testing.T) {
	var buf bytes.Buffer
	in := &pb.Message{Body: &pb.Message_BlockRequest{BlockRequest: &pb.BlockRequest{Id: 7, Folder: "f", Name: "a/b", Offset: 1 << 20, Size: 1 << 20, Hash: bytes.Repeat([]byte{1}, 32)}}}
	if err := WriteMessage(&buf, in); err != nil {
		t.Fatal(err)
	}
	out, err := ReadMessage(&buf, MaxMessageSize)
	if err != nil {
		t.Fatal(err)
	}
	if !proto.Equal(in, out) {
		t.Fatalf("got %v", out)
	}
}

func TestOversizedFrameRejectedBeforeAllocation(t *testing.T) {
	var hdr [4]byte
	binary.BigEndian.PutUint32(hdr[:], MaxMessageSize+1)
	if _, err := ReadMessage(bytes.NewReader(hdr[:]), MaxMessageSize); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("err = %v", err)
	}
}

func TestTruncatedFrame(t *testing.T) {
	var buf bytes.Buffer
	WriteMessage(&buf, &pb.Message{Body: &pb.Message_Ping{Ping: &pb.Ping{}}})
	b := buf.Bytes()
	if _, err := ReadMessage(bytes.NewReader(b[:len(b)-1]), MaxMessageSize); !errors.Is(err, io.ErrUnexpectedEOF) && len(b) > 4 {
		t.Fatalf("err = %v", err)
	}
}

func TestEmptyMessageRejected(t *testing.T) {
	var buf bytes.Buffer
	buf.Write([]byte{0, 0, 0, 0})
	if _, err := ReadMessage(&buf, MaxMessageSize); err == nil {
		t.Fatal("empty message accepted")
	}
}

// FuzzReadMessage: arbitrary input never panics, and whatever decodes
// re-encodes to a message that decodes to the same value.
func FuzzReadMessage(f *testing.F) {
	for _, m := range []*pb.Message{
		{Body: &pb.Message_Ping{Ping: &pb.Ping{}}},
		{Body: &pb.Message_IndexUpdate{IndexUpdate: &pb.IndexUpdate{Folder: "f", Files: []*pb.FileInfo{{Name: "x", Blocks: []*pb.BlockInfo{{Hash: []byte{1}, Size: 3}}}}}}},
		{Body: &pb.Message_ClusterConfig{ClusterConfig: &pb.ClusterConfig{DeviceName: "d", Folders: []*pb.ClusterFolder{{Id: "f"}}}}},
	} {
		var buf bytes.Buffer
		WriteMessage(&buf, m)
		f.Add(buf.Bytes())
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		m, err := ReadMessage(bytes.NewReader(data), 1<<16)
		if err != nil {
			return
		}
		var buf bytes.Buffer
		if err := WriteMessage(&buf, m); err != nil {
			t.Fatal(err)
		}
		m2, err := ReadMessage(&buf, MaxMessageSize)
		if err != nil || !proto.Equal(m, m2) {
			t.Fatalf("re-encoding changed the message: %v", err)
		}
	})
}
