package mobile

import (
	"encoding/xml"
	"os"
	"strings"
	"testing"

	"hlekkr/internal/fr"
)

// TestAndroidLabels: every problem kind the core reports has a label in the
// app, as in the CLI and the panel: a string in
// android/app/src/main/res/values/strings.xml, listed in ui/Labels.kt where
// the app finds it by name.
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
	kt, err := os.ReadFile("../android/app/src/main/java/fr/rvier/hlekkr/ui/Labels.kt")
	if err != nil {
		t.Fatal(err)
	}
	names := []string{
		"folder_state_idle", "folder_state_scanning", "folder_state_syncing", "folder_state_error",
		"network_unmetered", "network_metered", "network_none",
		"type_sendreceive", "type_sendonly", "type_receiveonly", "type_vault",
		"trust_trusted", "trust_untrusted",
	}
	for kind := range fr.Problem {
		names = append(names, "problem_"+strings.ReplaceAll(kind, "-", "_"))
	}
	for _, name := range names {
		if !have[name] {
			t.Errorf("strings.xml: no %s", name)
		}
		if !strings.Contains(string(kt), "R.string."+name+",") {
			t.Errorf("Labels.kt: %s not listed", name)
		}
	}
}
