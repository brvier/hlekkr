package mobile

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"hlekkr/core/identity"
	"hlekkr/core/protocol/pb"
	"hlekkr/core/vault"
)

// sentence is the text of the app that says this error, as it chooses it: the
// first of its cases whose words are in the error.
func sentence(t *testing.T, err error) string {
	t.Helper()
	for _, c := range saidInFrench(t) {
		if strings.Contains(err.Error(), c[1]) {
			return c[2]
		}
	}
	return "err_generic"
}

// recoverySheet is the text of a sheet that opens one folder, kept by one node.
func recoverySheet(t *testing.T, seed byte, folder string, node identity.DeviceID) string {
	t.Helper()
	text, err := vault.EncodeSheet(vault.NewSheet(bytes.Repeat([]byte{seed}, 32),
		[]*pb.SheetFolder{{Id: folder, Label: "Documents", Keys: []*pb.FolderKey{{Generation: 1, Key: bytes.Repeat([]byte{seed}, vault.KeySize)}}}},
		[]*pb.SheetNode{{DeviceId: node[:], Addresses: []string{"127.0.0.1:1"}}}, time.Now()))
	if err != nil {
		t.Fatal(err)
	}
	return text
}

// TestAndroidRefusals: what the core refuses to someone who shows a code, adds
// a folder, or makes or uses a recovery sheet has a sentence in French that says
// what to do, and not the one of another error whose words are in this one.
func TestAndroidRefusals(t *testing.T) {
	c, dir := start(t, "phone", ":0", nil)
	refused := func(want, method, path string, body any) {
		t.Helper()
		b, _ := json.Marshal(body)
		if _, err := c.Call(method, path, string(b)); err == nil {
			t.Errorf("%s %s is accepted, not refused with %s", method, path, want)
		} else if got := sentence(t, err); got != want {
			t.Errorf("%q is said with %s, not %s", err, got, want)
		}
	}
	type object = map[string]any
	at := func(name string) string { return filepath.Join(dir, name) }

	onNetwork(t, c, "none")
	refused("err_no_network", "POST", "/pairing", object{"kind": "pair", "trust": "trusted"})

	refused("err_sheet_nothing", "POST", "/recovery-sheet", nil)

	call(t, c, "POST", "/folders", object{"id": "photos", "path": at("Photos")}, nil)
	refused("err_path_taken", "POST", "/folders", object{"id": "offered", "path": at("Photos")})
	refused("err_path_taken", "POST", "/folders", object{"id": "inside", "path": at("Photos/2026")})

	node, other, gone := identity.ComputeID([]byte("node"), nil), identity.ComputeID([]byte("other"), nil), identity.ComputeID([]byte("gone"), nil)
	if err := os.MkdirAll(at("Full/Documents/sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	sheet := recoverySheet(t, 1, "docs", node)
	refused("err_restore_not_empty", "POST", "/restore", object{"sheet": sheet, "dir": at("Full")})

	call(t, c, "POST", "/devices", object{"id": gone.String(), "trust": "untrusted"}, nil)
	call(t, c, "POST", "/folders", object{"id": "letters", "path": at("Letters"), "devices": []string{gone.String()}}, nil)
	refused("err_restore_other_folder", "POST", "/restore", object{"sheet": recoverySheet(t, 2, "letters", node), "dir": at("Restored")})
	call(t, c, "DELETE", "/devices/"+gone.String(), nil, nil)
	refused("err_sheet_nodes_gone", "POST", "/restore", object{"sheet": recoverySheet(t, 3, "docs", gone), "dir": at("Restored")})

	call(t, c, "POST", "/restore", object{"sheet": sheet, "dir": at("Restored")}, nil)
	refused("err_restore_waits", "POST", "/restore", object{"sheet": recoverySheet(t, 4, "maps", other), "dir": at("Elsewhere")})

	// A disk that keeps a folder at work after its removal takes a while to
	// make: the words are those of the core (TestAndroidErrors).
	if got := sentence(t, errors.New("folder photos was removed, but it is still at work on its files: try again in a moment")); got != "err_folder_ending" {
		t.Errorf("a folder at the end of its work is said with %s", got)
	}
}
