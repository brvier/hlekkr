package tui

import (
	"bytes"
	"fmt"
	"slices"
	"strings"
	"testing"

	"hlekkr/core/identity"
	"hlekkr/core/node"
	"hlekkr/core/pairing"
	"hlekkr/core/protocol/pb"
	"hlekkr/core/vault"
	"hlekkr/internal/fr"
)

func screen(a *App, w, h int) string { return csi.ReplaceAllString(a.Frame(w, h), "") }

// oneLine undoes the wrapping of a text shown on the screen.
func oneLine(s string) string {
	return strings.Join(strings.Fields(strings.ReplaceAll(s, "\u00a0", " ")), " ")
}

func manyConflicts(n int) *fakeAPI {
	f := fixture()
	for i := range n {
		f.folders[0].Conflicts = append(f.folders[0].Conflicts, fmt.Sprintf("note-%02d.conflict-ABCDEFG-20261206-120000.txt", i))
	}
	return f
}

// TestChoiceIsAlwaysOnTheScreen: Enter acts on what the user sees.
func TestChoiceIsAlwaysOnTheScreen(t *testing.T) {
	f := manyConflicts(40)
	for _, size := range [][2]int{{80, 24}, {120, 40}, {40, 10}} {
		a := newApp(f)
		goTo(t, a, entFolder, "docs-a1b2c")
		press(a, KeyPgDn, KeyPgDn) // the end of the details, first
		screen(a, size[0], size[1])
		press(a, "c")
		p := a.modal.(*picker)
		visible := func(after string) {
			t.Helper()
			if s := screen(a, size[0], size[1]); !strings.Contains(s, p.options[p.cursor].label[:7]) {
				t.Errorf("%v, %s: choice %d is not on the screen:\n%s", size, after, p.cursor, s)
			}
		}
		if s := screen(a, size[0], size[1]); !strings.Contains(s, "Conflit") {
			t.Errorf("%v: the choice opens without its title:\n%s", size, s)
		}
		visible("opened")
		for range 40 {
			press(a, KeyDown)
			visible("down")
		}
		for range 40 {
			press(a, KeyUp)
			visible("up")
		}
		for _, k := range []struct {
			code KeyCode
			at   int
		}{{KeyPgDn, page}, {KeyEnd, 39}, {KeyPgUp, 39 - page}, {KeyHome, 0}, {KeyPgUp, 0}} {
			press(a, k.code)
			visible("page")
			if p.cursor != k.at {
				t.Errorf("%v: key %v goes to choice %d, want %d", size, k.code, p.cursor, k.at)
			}
		}
	}
}

// TestPromptShowsWhatIsTyped: even where the explanation fills the screen.
func TestPromptShowsWhatIsTyped(t *testing.T) {
	a := newApp(fixture())
	goTo(t, a, entNewFolder, "")
	press(a, KeyEnter, "/srv/x")
	if s := screen(a, 40, 10); !strings.Contains(s, "> /srv/x") {
		t.Errorf("what is typed is not on the screen:\n%s", s)
	}
}

// TestScrollStopsAtTheEnd: one Page Up shows other lines, whatever the
// number of Page Down before.
func TestScrollStopsAtTheEnd(t *testing.T) {
	a := newApp(manyConflicts(60))
	goTo(t, a, entFolder, "docs-a1b2c")
	for range 30 {
		press(a, KeyPgDn)
		screen(a, 80, 24)
	}
	end := screen(a, 80, 24)
	press(a, KeyPgUp)
	if screen(a, 80, 24) == end {
		t.Error("Page Up shows the same lines")
	}
}

// TestDeletionsAreConfirmedWithTheirNumber: the daemon refuses if more wait
// than what the user has just read.
func TestDeletionsAreConfirmedWithTheirNumber(t *testing.T) {
	f := fixture()
	f.status.Problems = []node.Problem{{Level: "error", Kind: "mass-deletion", Folder: "notes", Action: "confirm-deletions"}}
	for name, open := range map[string]func(a *App){
		"folder":  func(a *App) { goTo(t, a, entFolder, "notes"); press(a, "d") },
		"problem": func(a *App) { goTo(t, a, entProblem, problemKey(f.status.Problems[0])); press(a, KeyEnter) },
	} {
		f.calls = nil
		a := newApp(f)
		open(a)
		if m, ok := a.modal.(*confirm); !ok || !strings.Contains(m.message, "40 suppressions") {
			t.Fatalf("%s: %+v does not say how many", name, a.modal)
		}
		press(a, "o")
		if want := []string{`POST /folders/notes/confirm-deletions {"count":40}`}; !slices.Equal(f.calls, want) {
			t.Errorf("%s: calls %q, want %q", name, f.calls, want)
		}
	}
}

// TestIdentifiersStayInTheirPlace: a folder proposed by another device cannot
// name another request.
func TestIdentifiersStayInTheirPlace(t *testing.T) {
	f := fixture()
	f.status.Offered[0].ID = "../devices/PIXEL?a#b"
	a := newApp(f)
	goTo(t, a, entOffered, f.status.Offered[0].ID)
	press(a, "x", "o")
	if want := []string{"POST /offered/..%2Fdevices%2FPIXEL%3Fa%23b/ignore"}; !slices.Equal(f.calls, want) {
		t.Errorf("calls %q, want %q", f.calls, want)
	}
}

// TestSheetScreenReadsBack: a recovery sheet copied with all that is shown
// around it restores its folders, whatever the size of the terminal.
func TestSheetScreenReadsBack(t *testing.T) {
	id, err := identity.Generate()
	if err != nil {
		t.Fatal(err)
	}
	for _, folders := range []int{1, 2, 3, 5, 8, 20} {
		s := &pb.RecoverySheet{CreatedNs: t0.UnixNano(), Secret: bytes.Repeat([]byte{7}, 32),
			Nodes: []*pb.SheetNode{{DeviceId: id.ID[:], Addresses: []string{"192.168.1.10:22100"}}}}
		var ids []string
		for i := range folders {
			ids = append(ids, fmt.Sprintf("folder-%d", i))
			s.Folders = append(s.Folders, &pb.SheetFolder{Id: ids[i], Label: "Documents",
				Keys: []*pb.FolderKey{{Generation: 1, Key: bytes.Repeat([]byte{byte(i + 1)}, 32)}}})
		}
		text, err := vault.EncodeSheet(s)
		if err != nil {
			t.Fatal(err)
		}
		sheet := node.RecoverySheet{Text: text, Folders: ids, Nodes: []string{"pi"}, Created: t0}
		for _, qr := range []bool{false, true} {
			if qr {
				code, err := pairing.EncodeQR(text)
				if err != nil {
					continue // too long for one
				}
				sheet.QR = &code
			}
			for _, width := range []int{40, 57, 80, 200} {
				a := newApp(fixture())
				a.open(&sheetView{sheet: sheet})
				got, err := vault.DecodeSheet(screen(a, width, 400))
				if err != nil || len(got.Folders) != folders || len(got.Nodes) != 1 {
					t.Errorf("%d folders, QR code %v, %d columns: %v, %v", folders, qr, width, got, err)
				}
			}
		}
	}
}

// TestLossWithoutASheetIsSaid: whoever counts on an untrusted node as a
// backup reads what a sheet is for before putting it off (SPEC.md §14).
func TestLossWithoutASheetIsSaid(t *testing.T) {
	f := fixture()
	f.status.Problems = []node.Problem{{Level: "warning", Kind: "no-recovery-sheet", Folder: "docs-a1b2c", Action: "recovery-sheet"}}
	f.answer["POST /recovery-sheet"] = node.RecoverySheet{Text: vault.SheetPrefix + strings.Repeat("ABCDEFGH", 12), Created: t0}
	a := newApp(f)
	goTo(t, a, entProblem, problemKey(f.status.Problems[0]))
	for _, step := range []struct {
		name string
		key  any
	}{{"warning", nil}, {"confirmation", KeyEnter}, {"sheet", "o"}} {
		press(a, step.key)
		var shown []row
		if sv, ok := a.modal.(*sheetView); ok {
			shown = sheetRows(sv, 100)
		} else {
			shown = a.detailRows(60)
		}
		var text strings.Builder
		for _, r := range shown {
			for _, sp := range r.spans {
				text.WriteString(sp.text)
			}
			text.WriteByte('\n')
		}
		if !strings.Contains(oneLine(text.String()), fr.NoSheet) {
			t.Errorf("%s: nothing says what is lost without a sheet:\n%s", step.name, &text)
		}
	}
}

// TestKeepBothSaysWhatItDoes: the copy is renamed (engine.ResolveConflict).
func TestKeepBothSaysWhatItDoes(t *testing.T) {
	a := newApp(manyConflicts(1))
	goTo(t, a, entFolder, "docs-a1b2c")
	press(a, "c", KeyEnter)
	if s := oneLine(screen(a, 160, 24)); !strings.Contains(s, "la copie est renommée") {
		t.Errorf("choices:\n%s", s)
	}
}

// TestStartAdvice: the command is the one of the system.
func TestStartAdvice(t *testing.T) {
	for goos, want := range map[string]string{
		"linux":  "systemctl --user enable --now hlekkrd",
		"darwin": "launchctl bootstrap gui/$(id -u) ~/Library/LaunchAgents/fr.rvier.hlekkrd.plist",
	} {
		if got := startDaemon(goos); got != want {
			t.Errorf("%s: %q, want %q", goos, got, want)
		}
	}
}
