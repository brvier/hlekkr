package main

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"hlekkr/core/model"
	"hlekkr/core/node"
	"hlekkr/core/pairing"
	"hlekkr/core/vault"
)

var errFull = errors.New("no space left on device")

// fullDisk takes that many bytes, then nothing.
type fullDisk struct{ left int }

func (d *fullDisk) Write(b []byte) (int, error) {
	if n := d.left; len(b) > n {
		d.left = 0
		return n, errFull
	}
	d.left -= len(b)
	return len(b), nil
}

// hiccup fails once, and takes what comes next.
type hiccup struct{ over bool }

func (h *hiccup) Write(b []byte) (int, error) {
	if !h.over {
		h.over = true
		return 0, errFull
	}
	return len(b), nil
}

// TestOutputThatIsNotWritten: a command whose output could not be written, on
// a full disk, fails: a script, and whoever looks for the sheet in an empty
// file a year later, must not take it for a success.
func TestOutputThatIsNotWritten(t *testing.T) {
	qr, err := pairing.EncodeQR("hlekkr://join?x")
	if err != nil {
		t.Fatal(err)
	}
	d := newFakeDaemon(t, map[string]any{
		"POST /recovery-sheet":        node.RecoverySheet{Text: testSheet(t), Folders: []string{"docs"}, Nodes: []string{"vps"}},
		"POST /pairing":               node.PairingOffer{Kind: pairing.KindJoin, Payload: "hlekkr://join?x", QR: qr},
		"GET /status":                 node.Status{Name: "alpha", DeviceID: idPi},
		"GET /folders":                []node.FolderStatus{{ID: "docs"}},
		"GET /folders/docs/conflicts": []node.Conflict{{By: "beta"}},
		"GET /events":                 model.Event{Type: "conflict", Time: time.Now()},
	})
	for _, args := range [][]string{{"recovery-sheet"}, {"--json", "recovery-sheet"}, {"status"}, {"--json", "status"}, {"id"},
		{"folders"}, {"devices"}, {"conflicts", "docs"}, {"join"}, {"events"}, {"--json", "events"}, {"version"}, {"-h"}} {
		for what, out := range map[string]io.Writer{"no room": &fullDisk{}, "some room": &fullDisk{left: 5}, "room again": &hiccup{}} {
			err := run(append([]string{"--socket", d.sock}, args...), strings.NewReader(""), out, io.Discard)
			if !errors.Is(err, errFull) {
				t.Errorf("%q, %s: error %v", args, what, err)
			}
			if args[len(args)-1] == "recovery-sheet" && (err == nil || !strings.Contains(err.Error(), "la fiche n'a pas été écrite en entier")) {
				t.Errorf("%q: %v does not say that the sheet is no good", args, err)
			}
		}
	}
}

// TestEventsEndWithTheirOutput: events are followed until somebody stops that.
// Nobody does when what they are written to is gone.
func TestEventsEndWithTheirOutput(t *testing.T) {
	a := newStation(t, "alpha")
	a.write("notes.txt", "scanned")
	a.ctl("folder", "add", "f", a.folder)
	a.until("an event", func() bool { return a.ctl("events") != "" })
	for _, args := range [][]string{{"events", "--follow"}, {"--json", "events", "--follow"}} {
		done := make(chan error, 1)
		go func() {
			done <- run(append([]string{"--socket", a.socket}, args...), strings.NewReader(""), &fullDisk{}, io.Discard)
		}()
		select {
		case err := <-done:
			if !errors.Is(err, errFull) {
				t.Errorf("%q: error %v", args, err)
			}
		case <-time.After(30 * time.Second):
			t.Fatalf("%q goes on, and nothing takes the events", args)
		}
	}
}

// TestSheetWrittenToAFile: a sheet opens every folder that a node keeps. The
// file it is written to is private, is checked, and is not one that goes to the
// other devices, whose trash would keep it for a year once it is deleted here.
func TestSheetWrittenToAFile(t *testing.T) {
	a, vps := newStation(t, "alpha"), newStation(t, "vps")
	a.write("will.txt", "to be found again")
	a.ctl("folder", "add", "f", a.folder)
	out := t.TempDir()
	good := filepath.Join(out, "fiche.txt")
	a.refuses("recovery-sheet", "--output", good) // no node keeps the folder
	if left, _ := os.ReadDir(out); len(left) != 0 {
		t.Fatalf("no sheet, and %v is left", left)
	}
	a.adopts(vps, "--trust", "untrusted", "--folder", "f")
	vps.hasVault()
	asked := func() bool { return strings.Contains(a.ctl("status"), "recovery-sheet --output fiche.txt") }
	a.until("a sheet is asked for", asked)

	inside := filepath.Join(a.folder, "sub")
	other := filepath.Join(out, "notes.txt")
	link, dangling := filepath.Join(out, "link"), filepath.Join(out, "dangling")
	for _, err := range []error{os.MkdirAll(inside, 0o755), os.WriteFile(other, []byte("mine"), 0o644),
		os.Symlink(inside, link), os.Symlink(filepath.Join(out, "nowhere"), dangling)} {
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct{ file, why string }{
		{filepath.Join(a.folder, "fiche.txt"), "dossier synchronisé"},
		{filepath.Join(inside, "fiche.txt"), "dossier synchronisé"},
		{filepath.Join(link, "fiche.txt"), "dossier synchronisé"},
		{other, "existe déjà"},
		{dangling, "existe déjà"},
		{filepath.Join(out, "absent", "fiche.txt"), ""},
		{"", ""},
	} {
		if text, err := a.typed("recovery-sheet", "--output", c.file); err == nil || !strings.Contains(err.Error(), c.why) {
			t.Errorf("%q: %v\n%s", c.file, err, text)
		}
	}
	a.refuses("--json", "recovery-sheet", "--output", good)
	if !asked() {
		t.Error("refused, and the sheet is no longer asked for")
	}
	if b, _ := os.ReadFile(other); string(b) != "mine" {
		t.Errorf("a file that was there now has %q", b)
	}
	if left, _ := os.ReadDir(inside); len(left) != 0 {
		t.Errorf("in the synchronized folder: %v", left)
	}

	text := a.ctl("recovery-sheet", "--output", good)
	for _, want := range []string{good, "Imprimez", "effacez"} {
		if !strings.Contains(text, want) {
			t.Errorf("no %q in %q", want, text)
		}
	}
	if strings.Contains(text, strings.ToUpper(vault.SheetPrefix)) {
		t.Errorf("the sheet is on the screen too:\n%s", text)
	}
	b, err := os.ReadFile(good)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := vault.DecodeSheet(string(b)); err != nil {
		t.Errorf("the file does not read back: %v\n%s", err, b)
	}
	if st, err := os.Stat(good); err != nil || st.Mode().Perm() != 0o600 {
		t.Errorf("mode %v, %v", st.Mode(), err)
	}
	if asked() {
		t.Error("the sheet is written, and still asked for")
	}
}

// TestFileThatIsNotWritten: half a sheet must not be left where a whole one is
// looked for. What another program put there in the meantime stays.
func TestFileThatIsNotWritten(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "fiche.txt")
	err := sheetToFile(path, func(w *output) error {
		io.WriteString(w, "half a sheet")
		return errFull
	})
	if !errors.Is(err, errFull) {
		t.Errorf("error %v", err)
	}
	if left, _ := os.ReadDir(dir); len(left) != 0 {
		t.Errorf("left behind: %v", left)
	}
	err = sheetToFile(path, func(w *output) error {
		os.Rename(path, path+".moved")
		os.WriteFile(path, []byte("another"), 0o644)
		return errFull
	})
	if b, _ := os.ReadFile(path); !errors.Is(err, errFull) || string(b) != "another" {
		t.Errorf("error %v, the file that came instead has %q", err, b)
	}
}
