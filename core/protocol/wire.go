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

var (
	// ErrTooLarge is returned for a frame above the size limit.
	ErrTooLarge = errors.New("protocol: message too large")
	// ErrNotSent wraps the error of a message that cannot be built here: a
	// text that is not UTF-8, or more than a frame holds. Nothing was
	// written: the connection is as good as before.
	ErrNotSent = errors.New("protocol: message not sent")
)

// WriteMessage writes one length-prefixed message.
func WriteMessage(w io.Writer, m *pb.Message) error {
	body, err := proto.Marshal(m)
	if err == nil && len(body) > MaxMessageSize {
		err = ErrTooLarge
	}
	if err != nil {
		return fmt.Errorf("%w: %w", ErrNotSent, err)
	}
	buf := make([]byte, headerSize+len(body))
	binary.BigEndian.PutUint32(buf, uint32(len(body)))
	copy(buf[headerSize:], body)
	_, err = w.Write(buf)
	return err
}

// ReadMessage reads one length-prefixed message of at most max bytes.
func ReadMessage(r io.Reader, max int) (*pb.Message, error) {
	body, err := readFrame(r, max)
	if err != nil {
		return nil, err
	}
	return Decode(body)
}

// ReadPairRequest reads the one message expected from a device that is not
// known yet (docs/CRYPTO.md §5), of at most max bytes. Any other is refused
// without being decoded.
func ReadPairRequest(r io.Reader, max int) (*pb.PairRequest, error) {
	body, err := readFrame(r, max)
	if err != nil {
		return nil, err
	}
	if num, err := bodyField(body); err != nil || num != pairRequestField {
		return nil, errors.New("protocol: not a pairing request")
	}
	left := maxPairElements
	if err := countElements(body, messageDesc, &left); err != nil {
		return nil, err
	}
	m, err := Decode(body)
	return m.GetPairRequest(), err
}

func readFrame(r io.Reader, max int) ([]byte, error) {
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
	return body, nil
}

// Decode parses a message body. It rejects a message with no known body, and
// before decoding it, one with more elements than any device sends.
func Decode(body []byte) (*pb.Message, error) {
	if err := checkElements(body); err != nil {
		return nil, err
	}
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
