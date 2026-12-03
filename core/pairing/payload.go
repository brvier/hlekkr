// Package pairing holds what pairing needs besides the network: one-time
// tokens, the payload shown as a QR code or a string, signed statements
// (announcements and revocations) and the group registry that verifies them.
// See docs/CRYPTO.md §4 and §5.
package pairing

import (
	"encoding/base32"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strings"

	"hlekkr/core/brand"
	"hlekkr/core/identity"
)

// Kind is the direction of a pairing payload (SPEC.md §5).
type Kind string

const (
	// KindPair: created by a group member, redeemed by the new device.
	KindPair Kind = "pair"
	// KindJoin: created by the new device, redeemed ("adopted") by a member.
	KindJoin Kind = "join"
)

// TokenSize is the size of a pairing token in bytes.
const TokenSize = 32

const (
	maxAddresses  = 16
	maxAddressLen = 256
	maxPayloadLen = 2048
)

var b32 = base32.StdEncoding.WithPadding(base32.NoPadding)

// Payload is the content of a pairing QR code or string.
type Payload struct {
	Kind Kind
	// ID is the token creator's device.
	ID    identity.DeviceID
	Token []byte
	// Addresses of the creator ("host:port").
	Addresses []string
	// Hubs are public addresses of hubs known to the creator, tried after
	// Addresses.
	Hubs []string
}

// String renders the payload as a URL: hlekkr://pair?id=…&token=…&addr=…
func (p Payload) String() string {
	q := url.Values{}
	q.Set("id", strings.ReplaceAll(p.ID.String(), "-", ""))
	q.Set("token", b32.EncodeToString(p.Token))
	if len(p.Addresses) > 0 {
		q.Set("addr", strings.Join(p.Addresses, ","))
	}
	if len(p.Hubs) > 0 {
		q.Set("hub", strings.Join(p.Hubs, ","))
	}
	u := url.URL{Scheme: brand.URLScheme, Host: string(p.Kind), RawQuery: q.Encode()}
	return u.String()
}

// ErrPayload is returned for any malformed payload.
var ErrPayload = errors.New("invalid pairing payload")

// Parse reads a payload string. Surrounding spaces are ignored.
func Parse(s string) (Payload, error) {
	var p Payload
	s = strings.TrimSpace(s)
	if len(s) > maxPayloadLen {
		return p, fmt.Errorf("%w: too long", ErrPayload)
	}
	u, err := url.Parse(s)
	if err != nil {
		return p, fmt.Errorf("%w: %v", ErrPayload, err)
	}
	if !strings.EqualFold(u.Scheme, brand.URLScheme) {
		return p, fmt.Errorf("%w: scheme must be %s://", ErrPayload, brand.URLScheme)
	}
	switch Kind(strings.ToLower(u.Host)) {
	case KindPair:
		p.Kind = KindPair
	case KindJoin:
		p.Kind = KindJoin
	default:
		return p, fmt.Errorf("%w: unknown kind %q", ErrPayload, u.Host)
	}
	q, err := url.ParseQuery(u.RawQuery)
	if err != nil {
		return p, fmt.Errorf("%w: %v", ErrPayload, err)
	}
	if p.ID, err = identity.ParseDeviceID(q.Get("id")); err != nil {
		return p, fmt.Errorf("%w: %v", ErrPayload, err)
	}
	tok, err := b32.DecodeString(strings.ToUpper(q.Get("token")))
	if err != nil || len(tok) != TokenSize {
		return p, fmt.Errorf("%w: bad token", ErrPayload)
	}
	p.Token = tok
	if p.Addresses, err = parseAddresses(q["addr"]); err != nil {
		return p, err
	}
	if p.Hubs, err = parseAddresses(q["hub"]); err != nil {
		return p, err
	}
	return p, nil
}

func parseAddresses(values []string) ([]string, error) {
	var out []string
	for _, v := range values {
		for _, a := range strings.Split(v, ",") {
			a = strings.TrimSpace(a)
			if a == "" {
				continue
			}
			if err := ValidAddress(a); err != nil {
				return nil, fmt.Errorf("%w: %v", ErrPayload, err)
			}
			out = append(out, a)
		}
	}
	if len(out) > maxAddresses {
		return nil, fmt.Errorf("%w: too many addresses", ErrPayload)
	}
	return out, nil
}

// ValidAddress checks a "host:port" address.
func ValidAddress(a string) error {
	if len(a) > maxAddressLen {
		return fmt.Errorf("address too long")
	}
	host, port, err := net.SplitHostPort(a)
	if err != nil || host == "" || port == "" {
		return fmt.Errorf("address %q: expected host:port", a)
	}
	return nil
}
