package mobile

import (
	"slices"
	"strings"
	"testing"
)

// TestPhoneNetworks: what a network costs, and where the phone is reached on
// it, from what Android says of the networks.
func TestPhoneNetworks(t *testing.T) {
	const (
		wifi     = `"internet": true, "wifi": true, "addresses": ["192.168.1.23", "fe80::1%wlan0", "2001:db8::23"]`
		cellular = `"internet": true, "cellular": true, "metered": true, "addresses": ["10.140.3.7"]`
		vpn      = `"internet": true, "vpn": true, "addresses": ["100.101.102.103"]`
	)
	onWiFi := []string{"192.168.1.23", "fe80::1", "2001:db8::23"}
	underVPN := append([]string{"100.101.102.103"}, onWiFi...)
	for _, tc := range []struct {
		name, networks string
		kind           string
		addresses      []string
	}{
		{"no network", `{}`, "none", nil},
		{"Wi-Fi", `{"networks": [{"default": true, ` + wifi + `}, {` + cellular + `}]}`, "unmetered", onWiFi},
		{"Wi-Fi of another phone", `{"networks": [{"default": true, "metered": true, ` + wifi + `}]}`, "metered", onWiFi},
		{"mobile data", `{"networks": [{"default": true, ` + cellular + `}]}`, "metered", []string{"10.140.3.7"}},
		{"mobile data, on a Wi-Fi without Internet",
			`{"networks": [{"default": true, ` + cellular + `}, {"wifi": true, "addresses": ["192.168.4.2"]}]}`,
			"metered", []string{"10.140.3.7", "192.168.4.2"}},
		{"network without Internet", `{"networks": [{"default": true, "wifi": true, "addresses": ["192.168.4.2"]}]}`,
			"none", []string{"192.168.4.2"}},

		{"VPN that says what it costs", `{"networks": [{"default": true, ` + vpn + `, "wifi": true}, {` + wifi + `}]}`, "unmetered", underVPN},
		{"VPN metered by default, over a Wi-Fi",
			`{"networks": [{"default": true, "metered": true, ` + vpn + `, "wifi": true}, {` + wifi + `}]}`, "unmetered", underVPN},
		{"VPN over a metered Wi-Fi",
			`{"networks": [{"default": true, "metered": true, ` + vpn + `, "wifi": true}, {"metered": true, ` + wifi + `}]}`, "metered", underVPN},
		{"VPN over a Wi-Fi and mobile data",
			`{"networks": [{"default": true, "metered": true, ` + vpn + `, "wifi": true, "cellular": true}, {` + wifi + `}]}`, "metered", underVPN},
		{"VPN that does not say what it goes through",
			`{"networks": [{"default": true, "metered": true, ` + vpn + `}, {` + wifi + `}]}`, "metered", underVPN},
		{"VPN over mobile data", `{"networks": [{"default": true, "metered": true, ` + vpn + `, "cellular": true}, {` + cellular + `}]}`,
			"metered", []string{"100.101.102.103"}},

		{"shared connection", `{"networks": [{"default": true, ` + cellular + `}], "interfaces": [
			{"multicast": true, "addresses": ["fe80::2", "192.168.43.1"]},
			{"multicast": true, "addresses": ["203.0.113.9"]},
			{"multicast": false, "addresses": ["10.9.8.7"]},
			{"multicast": true, "addresses": ["not an address"]}]}`,
			"metered", []string{"10.140.3.7", "192.168.43.1"}},
	} {
		p, err := parseNetworks(tc.networks)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if p.kind() != tc.kind || !slices.Equal(p.addresses(), tc.addresses) {
			t.Errorf("%s: %s, reached at %v; want %s, %v", tc.name, p.kind(), p.addresses(), tc.kind, tc.addresses)
		}
		if Metered(tc.networks) != (tc.kind == "metered") {
			t.Errorf("%s: metered: %v", tc.name, Metered(tc.networks))
		}
	}
}

// TestPairingCodeUnderVPN: the code a phone shows holds its address on the
// Wi-Fi, where the computer that scans it is, and not only the VPN's.
func TestPairingCodeUnderVPN(t *testing.T) {
	phone, _ := start(t, "phone", "0.0.0.0:0", nil)
	if err := phone.SetNetworks(`{"networks": [
		{"default": true, "internet": true, "vpn": true, "addresses": ["100.101.102.103"]},
		{"internet": true, "wifi": true, "addresses": ["192.168.1.23"]}]}`); err != nil {
		t.Fatal(err)
	}
	var offer struct{ Payload string }
	call(t, phone, "POST", "/pairing", map[string]any{"kind": "pair"}, &offer)
	for _, want := range []string{"192.168.1.23", "100.101.102.103"} {
		if !strings.Contains(offer.Payload, want) {
			t.Errorf("%s is not in the code: %s", want, offer.Payload)
		}
	}
	if err := phone.SetNetworks(`{"networks": 1}`); err == nil {
		t.Error("anything passes for a report")
	}
}
