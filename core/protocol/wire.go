// Package protocol frames protobuf messages on a stream (SPEC.md §9,
// docs/PROTOCOL.md) and runs a session over an authenticated connection.
package protocol

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"

	"google.golang.org/protobuf/proto"

	"hlekkr/core/protocol/pb"
)

const (
	// Version is the protocol version this build speaks; MinVersion the
	// oldest it accepts. Negotiated in Auth (docs/CRYPTO.md §3).
	Version    = 2
	MinVersion = 2

	// MaxMessageSize bounds a frame. A block response is at most 1 MiB of
	// data; index updates are split well below this bound.
	MaxMessageSize = 16 << 20

	headerSize = 4
)

// ErrTooLarge is returned for a frame above the size limit.
var ErrTooLarge = errors.New("protocol: message too large")

// WriteMessage writes one length-prefixed message.
func WriteMessage(w io.Writer, m *pb.Message) error {
	body, err := proto.Marshal(m)
	if err != nil {
		return err
	}
	if len(body) > MaxMessageSize {
		return ErrTooLarge
	}
	buf := make([]byte, headerSize+len(body))
	binary.BigEndian.PutUint32(buf, uint32(len(body)))
	copy(buf[headerSize:], body)
	_, err = w.Write(buf)
	return err
}

// ReadMessage reads one length-prefixed message of at most max bytes.
func ReadMessage(r io.Reader, max int) (*pb.Message, error) {
	var hdr [headerSize]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return nil, err
	}
	n := binary.BigEndian.Uint32(hdr[:])
	if uint64(n) > uint64(max) {
		return nil, ErrTooLarge
	}
	body := make([]byte, n)
	if _, err := io.ReadFull(r, body); err != nil {
		if errors.Is(err, io.EOF) {
			err = io.ErrUnexpectedEOF
		}
		return nil, err
	}
	return Decode(body)
}

// Decode parses a message body and rejects messages with no known body.
func Decode(body []byte) (*pb.Message, error) {
	m := &pb.Message{}
	if err := proto.Unmarshal(body, m); err != nil {
		return nil, fmt.Errorf("protocol: decode: %w", err)
	}
	if m.Body == nil {
		return nil, errors.New("protocol: empty or unknown message")
	}
	return m, nil
}

// Size returns the encoded size of a message body.
func Size(m proto.Message) int { return proto.Size(m) }
