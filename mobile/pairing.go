package mobile

import (
	"encoding/json"

	"hlekkr/core/pairing"
)

// PairingCode reads a pairing code that was scanned, typed or received in a
// link, without using it: {"kind", "device"}, the kind ("pair" or "join")
// and the start of the ID of the device that made it. It is an error if the
// core would refuse the text: any app of the phone can send one.
func PairingCode(text string) (string, error) {
	p, err := pairing.Parse(text)
	if err != nil {
		return "", err
	}
	b, err := json.Marshal(map[string]string{"kind": string(p.Kind), "device": p.ID.String()[:7]})
	return string(b), err
}
