package protocol

import (
	"errors"
	"regexp"
	"strings"
	"unicode"

	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/reflect/protoreflect"

	"hlekkr/core/protocol/pb"
)

// An element (a nested message, or one string of a list) takes two bytes in
// a frame when it is empty, and up to 280 in memory: a frame of 16 MiB could
// cost more than 2 GiB. The elements of a message are therefore counted
// before it is decoded, at every depth.
const (
	// maxElements bounds a message. The largest are the entry of one file,
	// which may fill the frame with one element of 40 bytes per MiB of it, and
	// a cluster configuration: the folders with their devices and their keys,
	// and a thousand statements of up to 150 elements each. A device relays
	// what it accepted: one that refused it would be cut off from the group.
	maxElements = 500_000
	// maxPairElements bounds the only message read from a stranger: it may
	// describe a group too, in 2 MiB.
	maxPairElements = 40_000
)

// ErrTooManyElements is returned for a message that holds more elements than
// any device sends.
var ErrTooManyElements = errors.New("protocol: too many elements")

const pairRequestField = protowire.Number(2)

var (
	messageDesc = (*pb.Message)(nil).ProtoReflect().Descriptor()
	// serialized are the fields that hold a message as bytes, decoded later
	// on its own.
	serialized = map[protoreflect.FullName]protoreflect.MessageDescriptor{
		"hlekkr.v1.SignedStatement.body": (*pb.StatementBody)(nil).ProtoReflect().Descriptor(),
		"hlekkr.v1.SealedFile.envelope":  (*pb.Envelope)(nil).ProtoReflect().Descriptor(),
	}
)

// checkElements refuses a message with too many elements, or with several
// bodies: a device sends one.
func checkElements(body []byte) error {
	if _, err := bodyField(body); err != nil {
		return err
	}
	left := maxElements
	return countElements(body, messageDesc, &left)
}

// bodyField tells which body a message has (0: none that is known).
func bodyField(b []byte) (body protowire.Number, err error) {
	for len(b) > 0 {
		num, _, n := protowire.ConsumeField(b)
		if n < 0 {
			return 0, protowire.ParseError(n)
		}
		b = b[n:]
		if messageDesc.Fields().ByNumber(num) == nil {
			continue
		}
		if body != 0 {
			return 0, errors.New("protocol: several messages in one")
		}
		body = num
	}
	return body, nil
}

// countElements takes from left the elements of an encoded message.
func countElements(b []byte, md protoreflect.MessageDescriptor, left *int) error {
	fields := md.Fields()
	for len(b) > 0 {
		num, typ, n := protowire.ConsumeTag(b)
		if n < 0 {
			return protowire.ParseError(n)
		}
		b = b[n:]
		var v []byte
		if typ == protowire.BytesType {
			v, n = protowire.ConsumeBytes(b)
		} else {
			n = protowire.ConsumeFieldValue(num, typ, b)
		}
		if n < 0 {
			return protowire.ParseError(n)
		}
		b = b[n:]
		fd := fields.ByNumber(num)
		if fd == nil || typ != protowire.BytesType {
			continue
		}
		inner, apart := fd.Message(), false
		if inner == nil {
			inner = serialized[fd.FullName()]
			apart = inner != nil
		}
		if inner == nil && !fd.IsList() {
			continue
		}
		if *left--; *left < 0 {
			return ErrTooManyElements
		}
		if inner == nil {
			continue
		}
		// One that is decoded apart may be malformed: whoever decodes it
		// refuses it alone.
		if err := countElements(v, inner, left); err != nil && (!apart || errors.Is(err, ErrTooManyElements)) {
			return err
		}
	}
	return nil
}

var folderID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

// ValidFolderID reports whether id can name a folder. The name of its
// database and the addresses of the local API hold it as it is.
func ValidFolderID(id string) bool { return folderID.MatchString(id) }

// Printable makes a text chosen by another device (a name, a label, a
// reason) fit to be shown and logged: at most max bytes, cut between two
// characters, without control characters nor those that change the order of
// the text around them.
func Printable(s string, max int) string {
	s = strings.ToValidUTF8(s[:min(len(s), max)], "")
	return strings.TrimSpace(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.In(r, unicode.Bidi_Control, unicode.Zl, unicode.Zp) {
			return ' '
		}
		return r
	}, s))
}
