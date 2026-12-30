package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"hlekkr/core/node"
	"hlekkr/internal/fr"
)

// TestRemovalForThisOneOnly: the group does not follow a device that it has
// removed, and the answer does not say that it does, even once the warning was
// read. The removal of the one that removed it counts for all.
func TestRemovalForThisOneOnly(t *testing.T) {
	a, b, c := newStation(t, "alpha"), newStation(t, "beta"), newStation(t, "gamma")
	a.adopts(b)
	a.adopts(c)
	c.until("gamma hears of beta", func() bool { return c.knows("beta") != nil })
	a.ctl("device", "remove", "gamma")
	c.until("gamma hears that it is out", func() bool { return strings.Contains(c.ctl("status"), fr.Problem["self-revoked"]) })

	c.ctl("dismiss", "self-revoked")
	if out := c.ctl("device", "remove", "beta"); strings.Contains(out, "transmise") || !strings.Contains(out, "beta est retiré d'ici seulement") {
		t.Errorf("beta, removed on gamma: %s", out)
	}
	if a.knows("beta") == nil || c.knows("beta") != nil {
		t.Errorf("beta known: %v on alpha, %v on gamma", a.knows("beta") != nil, c.knows("beta") != nil)
	}
	if out := c.ctl("device", "remove", "alpha"); !strings.Contains(out, "transmise") {
		t.Errorf("alpha, removed on gamma: %s", out)
	}
}

// TestRemovalOnANode: the only device that an untrusted node removes is one
// that it knows by a recovery sheet. The others never hear of it.
func TestRemovalOnANode(t *testing.T) {
	a, vps, heir := newStation(t, "alpha"), newStation(t, "vps"), newStation(t, "heir")
	a.write("will.txt", "to be found again")
	a.ctl("folder", "add", "f", a.folder)
	a.adopts(vps, "--trust", "untrusted", "--folder", "f")
	vps.hasVault()
	var sheet node.RecoverySheet
	a.read(&sheet, "recovery-sheet")
	file := filepath.Join(heir.dir, "sheet.txt")
	if err := os.WriteFile(file, []byte(sheet.Text), 0o600); err != nil {
		t.Fatal(err)
	}
	heir.ctl("restore", file, filepath.Join(heir.dir, "restored"))
	vps.until("the node accepts the restored device", func() bool { return vps.knows("heir") != nil })

	vps.refuses("device", "remove", "alpha")
	if out := vps.ctl("device", "remove", "heir"); strings.Contains(out, "transmise") || !strings.Contains(out, "heir est retiré d'ici seulement") {
		t.Errorf("the restored device, removed on the node: %s", out)
	}
	if vps.knows("heir") != nil {
		t.Error("the node still knows the restored device")
	}
}

// TestRemovalIsDoneWithoutTheState: the daemon may stop once the device is
// removed. That is no failure, which the panel would show as a device that is
// still there, and the answer says what is not known.
func TestRemovalIsDoneWithoutTheState(t *testing.T) {
	d := newFakeDaemon(t, map[string]any{
		"GET /devices": []node.DeviceStatus{{ID: "ABCDEFG-HIJKLMN", Name: "beta"}},
		"GET /status":  errors.New("the daemon is stopping"),
	})
	out, _, err := d.run("device", "remove", "beta")
	if err != nil || strings.Contains(out, "transmise") || !strings.Contains(out, "beta est retiré d'ici") || !strings.Contains(out, "is stopping") {
		t.Errorf("answer %q, error %v", out, err)
	}
}
