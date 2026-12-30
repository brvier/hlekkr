package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"hlekkr/core/brand"
	"hlekkr/core/node"
	"hlekkr/internal/fr"
)

// suggested lists the commands that status shows for a kind of action, without
// the name of the program.
func suggested(status, action string) (out [][]string) {
	for l := range strings.Lines(status) {
		if _, c, ok := strings.Cut(l, "action : "+brand.CLIName+" "); ok && strings.HasPrefix(c, action) {
			out = append(out, strings.Fields(c))
		}
	}
	return out
}

// TestGiveUpOneNode: a sheet lists two nodes that are both away, and one of
// them for good. The command shown for that one gives up that one alone: the
// files that the other keeps are still to come.
func TestGiveUpOneNode(t *testing.T) {
	a, gone, away, heir := newStation(t, "alpha"), newStation(t, "gone"), newStation(t, "away"), newStation(t, "new")
	a.write("will.txt", "to be found again")
	a.ctl("folder", "add", "f", a.folder)
	for _, v := range []*station{gone, away} {
		a.adopts(v, "--trust", "untrusted", "--folder", "f")
		v.hasVault()
	}
	var sheet node.RecoverySheet
	a.read(&sheet, "recovery-sheet")
	gone.n.Stop()
	away.n.Stop()
	file := filepath.Join(heir.dir, "sheet.txt")
	if err := os.WriteFile(file, []byte(sheet.Text), 0o600); err != nil {
		t.Fatal(err)
	}
	heir.ctl("restore", file, filepath.Join(heir.dir, "restored"))

	waited := func() (ids []string) {
		var st node.Status
		heir.read(&st, "status")
		for _, p := range st.Problems {
			if p.Kind == "restore-pending" {
				ids = append(ids, p.Device)
			}
		}
		slices.Sort(ids)
		return ids
	}
	both := []string{gone.n.ID().String(), away.n.ID().String()}
	slices.Sort(both)
	if got := waited(); !slices.Equal(got, both) {
		t.Fatalf("waits for %q, want %q", got, both)
	}

	// Without a name, it could only be all of them.
	heir.refuses("dismiss", "restore-pending")
	heir.refuses("dismiss", "restore-pending", "--device", "alpha")
	if got := waited(); !slices.Equal(got, both) {
		t.Fatalf("no node named, and waits for %q", got)
	}

	out := heir.ctl("status")
	commands := suggested(out, "dismiss restore-pending")
	i := slices.IndexFunc(commands, func(c []string) bool { return strings.HasPrefix(both[0], c[len(c)-1]) })
	if len(commands) != 2 || i < 0 || strings.Count(out, fr.GiveUpNode) != 2 {
		t.Fatalf("one command for each node, and what it costs, expected in:\n%s", out)
	}
	answer := heir.ctl(commands[i]...)
	if got := waited(); !slices.Equal(got, both[1:]) {
		t.Fatalf("%q: waits for %q, want %q", commands[i], got, both[1:])
	}
	if want := heir.nameOf(both[0]) + " n'est plus attendu."; !strings.Contains(answer, want) {
		t.Errorf("answer %q, want %q", answer, want)
	}

	// Of the only one left, there is no doubt.
	if answer = heir.ctl("dismiss", "restore-pending"); len(waited()) != 0 || !strings.Contains(answer, heir.nameOf(both[1])) {
		t.Errorf("answer %q, still waits for %q", answer, waited())
	}
	heir.refuses("dismiss", "restore-pending")
}

// nameOf is what this station calls a device.
func (s *station) nameOf(id string) string {
	s.t.Helper()
	var list []node.DeviceStatus
	s.read(&list, "devices")
	for _, d := range list {
		if d.ID == id {
			return d.Name
		}
	}
	s.t.Fatalf("%s does not know %s", s.n.Name(), id)
	return ""
}

// TestDismissNamesWhatItIsAbout: the command shown for a warning clears that
// one, not those of the same kind on other folders or devices. It names the
// device in short only when nothing else answers to that.
func TestDismissNamesWhatItIsAbout(t *testing.T) {
	twin := idPi[:7] + idPixel[7:]
	d := newFakeDaemon(t, map[string]any{
		"GET /devices": []node.DeviceStatus{{ID: idPixel, Name: "Pixel"}, {ID: idPi, Name: "vps"}},
		"GET /status": node.Status{Problems: []node.Problem{
			{Level: "error", Kind: "vault-tampered", Folder: "my docs", Device: idPi, Action: "dismiss"},
			{Level: "warning", Kind: "trust-mismatch", Device: idPixel, Action: "dismiss", Source: idPi, SourceName: "vps"},
			{Level: "warning", Kind: "self-revoked", Device: deviceID("unknown"), Action: "dismiss"},
			{Level: "warning", Kind: "state-unreadable", Name: "state.json.bad", Action: "dismiss"},
		}},
	})
	shown := func() string {
		t.Helper()
		out, _, err := d.run("status")
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	const dismiss = "action : " + brand.CLIName + " dismiss "
	out := shown()
	for _, want := range []string{
		"vault-tampered --folder 'my docs' --device " + idPi[:7] + "\n",
		"trust-mismatch --device " + idPixel[:7] + " --source " + idPi[:7] + "\n",
		"self-revoked --device " + deviceID("unknown") + "\n",
		"state-unreadable\n",
	} {
		if !strings.Contains(out, dismiss+want) {
			t.Errorf("no %q in:\n%s", dismiss+want, out)
		}
	}
	// Two that start alike, then one that is named like the other.
	for _, other := range []node.DeviceStatus{{ID: twin, Name: "twin"}, {ID: idPixel, Name: idPi[:7]}} {
		d.answers["GET /devices"] = []node.DeviceStatus{{ID: idPi, Name: "vps"}, other}
		if out := shown(); !strings.Contains(out, "vault-tampered --folder 'my docs' --device "+idPi+"\n") {
			t.Errorf("with %+v, the short name is ambiguous:\n%s", other, out)
		}
	}
}
