package mobile

import (
	"encoding/xml"
	"os"
	"strings"
	"testing"

	"hlekkr/internal/fr"
)

// TestAndroidLabels: every problem kind the core reports has a label in the
// app (android/app/src/main/res/values/strings.xml), as in the CLI and the
// panel.
func TestAndroidLabels(t *testing.T) {
	b, err := os.ReadFile("../android/app/src/main/res/values/strings.xml")
	if err != nil {
		t.Fatal(err)
	}
	var res struct {
		Strings []struct {
			Name string `xml:"name,attr"`
		} `xml:"string"`
	}
	if err := xml.Unmarshal(b, &res); err != nil {
		t.Fatal(err)
	}
	have := map[string]bool{}
	for _, s := range res.Strings {
		have[s.Name] = true
	}
	for kind := range fr.Problem {
		name := "problem_" + strings.ReplaceAll(kind, "-", "_")
		if !have[name] {
			t.Errorf("strings.xml: no %s", name)
		}
	}
	for _, name := range []string{"state_ok", "state_syncing", "state_warning", "state_error",
		"network_unmetered", "network_metered", "network_none", "trust_trusted", "trust_untrusted"} {
		if !have[name] {
			t.Errorf("strings.xml: no %s", name)
		}
	}
}
