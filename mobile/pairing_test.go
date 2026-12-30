package mobile

import (
	"bytes"
	"strings"
	"testing"

	"hlekkr/core/brand"
	"hlekkr/core/identity"
	"hlekkr/core/pairing"
)

// TestPairingCode: the app learns what a code is for and who made it before
// using it, and that a text is none, however long.
func TestPairingCode(t *testing.T) {
	id := identity.DeviceID(bytes.Repeat([]byte{0x5a}, len(identity.DeviceID{})))
	for _, kind := range []pairing.Kind{pairing.KindPair, pairing.KindJoin} {
		code, err := pairing.Payload{Kind: kind, ID: id, Token: make([]byte, pairing.TokenSize), Addresses: []string{"192.0.2.7:4242"}}.Marshal()
		if err != nil {
			t.Fatal(err)
		}
		got, err := PairingCode(" " + code + "\n")
		if want := `{"device":"` + id.String()[:4] + "-" + id.Short()[4:6] + `","kind":"` + string(kind) + `"}`; err != nil || got != want {
			t.Errorf("%s: %s %v, want %s", kind, got, err, want)
		}
		if got, err := PairingCode(code + "&x=" + strings.Repeat("a", 60000)); err == nil {
			t.Errorf("%s: too long a link is read: %s", kind, got)
		}
	}
	for _, text := range []string{
		"", "bonjour", "https://example.org/pair?id=A", brand.URLScheme + "://pair", brand.URLScheme + "://folder/docs",
	} {
		if got, err := PairingCode(text); err == nil {
			t.Errorf("%q is read as a code: %s", text, got)
		}
	}
}
