package tui

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"hlekkr/core/brand"
	"hlekkr/core/config"
	"hlekkr/core/engine"
	"hlekkr/core/model"
	"hlekkr/core/node"
	"hlekkr/core/pairing"
	"hlekkr/core/vault"
)

// fakeAPI answers like the daemon from fixed data and records the other
// calls.
type fakeAPI struct {
	status  node.Status
	folders []node.FolderStatus
	devices []node.DeviceStatus
	down    bool
	calls   []string // "METHOD path body"
	answer  map[string]any
}

func (f *fakeAPI) Do(_ context.Context, method, path string, body, out any) error {
	if f.down {
		return errors.New("daemon not reachable")
	}
	var data any
	switch method + " " + path {
	case "GET /status":
		data = f.status
	case "GET /folders":
		data = f.folders
	case "GET /devices":
		data = f.devices
	default:
		b, _ := json.Marshal(body)
		if body == nil {
			b = nil
		}
		f.calls = append(f.calls, strings.TrimSpace(method+" "+path+" "+string(b)))
		data = f.answer[method+" "+path]
	}
	if out == nil || data == nil {
		return nil
	}
	b, err := json.Marshal(data)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, out)
}

var t0 = time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)

func fixture() *fakeAPI {
	return &fakeAPI{
		status: node.Status{State: "ok", Name: "xps", API: node.APIVersion, Devices: 2, Connected: 1,
			Offered: []model.OfferedFolder{{ID: "photos-k2j4h", Label: "Photos", Device: "PIXEL"}}},
		folders: []node.FolderStatus{
			{Status: engine.Status{ID: "docs-a1b2c", Label: "Documents", Type: "sendreceive", Path: "/home/u/Documents", LocalFiles: 3}, Devices: []string{"PIXEL"}},
			{Status: engine.Status{ID: "notes", Label: "Notes", Type: "sendreceive", Path: "/home/u/Notes", PendingDeletions: 40}},
		},
		devices: []node.DeviceStatus{
			{ID: "PIXEL", Name: "Pixel 8", Trust: "trusted", Connected: true},
			{ID: "PIHUB", Name: "pi", Trust: "trusted", Hub: true, LastSeen: t0.Add(-3 * time.Hour)},
		},
		answer: map[string]any{},
	}
}

func newApp(f *fakeAPI) *App {
	a := New(f, func() time.Time { return t0 })
	a.tail = func() string { return "abcde" }
	a.Refresh()
	return a
}

func press(a *App, keys ...any) {
	for _, k := range keys {
		switch k := k.(type) {
		case KeyCode:
			a.Key(Key{Code: k})
		case string:
			for _, r := range k {
				a.Key(Key{Code: KeyRune, Rune: r})
			}
		}
	}
}

// goTo selects the entry of kind and id.
func goTo(t *testing.T, a *App, kind entryKind, id string) {
	t.Helper()
	i := slices.Index(a.entries, entry{kind, id})
	if i < 0 {
		t.Fatalf("no entry %v %q in %v", kind, id, a.entries)
	}
	a.sel = i
}

func TestEntriesOrder(t *testing.T) {
	f := fixture()
	f.status.Problems = []node.Problem{{Level: "warning", Kind: "mass-deletion", Folder: "notes", Action: "confirm-deletions"}}
	a := newApp(f)
	var kinds []entryKind
	for _, e := range a.entries {
		kinds = append(kinds, e.kind)
	}
	want := []entryKind{entProblem, entFolder, entFolder, entNewFolder, entOffered, entDevice, entDevice, entAddDevice}
	if !slices.Equal(kinds, want) {
		t.Fatalf("entries %v, want %v", kinds, want)
	}
	// The selection follows its entry when the list changes.
	goTo(t, a, entDevice, "PIHUB")
	f.status.Problems = nil
	a.Refresh()
	if e, _ := a.current(); e != (entry{entDevice, "PIHUB"}) {
		t.Fatalf("selection moved to %v", e)
	}
}

func TestShareFolder(t *testing.T) {
	f := fixture()
	a := newApp(f)
	goTo(t, a, entFolder, "docs-a1b2c")
	press(a, "s")
	p, ok := a.modal.(*picker)
	if !ok || len(p.options) != 1 || p.options[0].value != "PIHUB" {
		t.Fatalf("share picker: %#v", a.modal)
	}
	press(a, " ", KeyEnter)
	want := []string{`POST /folders/docs-a1b2c/devices {"device":"PIHUB"}`}
	if !slices.Equal(f.calls, want) {
		t.Fatalf("calls %q, want %q", f.calls, want)
	}
	if a.modal != nil || !strings.Contains(a.msg, "pi") {
		t.Fatalf("after sharing: modal %v, message %q", a.modal, a.msg)
	}
}

func TestStopFolderAsksFirst(t *testing.T) {
	f := fixture()
	a := newApp(f)
	goTo(t, a, entFolder, "notes")
	press(a, "x")
	if _, ok := a.modal.(*confirm); !ok {
		t.Fatalf("no confirmation: %#v", a.modal)
	}
	press(a, KeyEnter, "n")
	if len(f.calls) != 0 || a.modal != nil {
		t.Fatalf("Enter then n: calls %q, modal %v", f.calls, a.modal)
	}
	press(a, "x", "o")
	if want := []string{"DELETE /folders/notes"}; !slices.Equal(f.calls, want) {
		t.Fatalf("calls %q, want %q", f.calls, want)
	}
}

func TestRevokeDeviceAsksFirst(t *testing.T) {
	f := fixture()
	a := newApp(f)
	goTo(t, a, entDevice, "PIHUB")
	press(a, "x", KeyEsc)
	press(a, "x", "y")
	if want := []string{"DELETE /devices/PIHUB"}; !slices.Equal(f.calls, want) {
		t.Fatalf("calls %q, want %q", f.calls, want)
	}
}

// TestRemovalForThisOneOnly: a device that is out of the group does not offer to
// take another one out of it, but for the one that removed it. It learns it from
// the answer, once the user has dismissed the warning.
func TestRemovalForThisOneOnly(t *testing.T) {
	const why = "ne fait plus partie du groupe"
	out := []node.Problem{{Level: "warning", Kind: "self-revoked", Device: "PIXEL", Action: "dismiss"}}
	f := fixture()
	f.status.Problems = out
	a := newApp(f)
	see := func(step string, want ...string) {
		t.Helper()
		text := oneLine(screen(a, 160, 30))
		for _, s := range want {
			if !strings.Contains(text, s) {
				t.Errorf("%s: no %q in\n%s", step, s, text)
			}
		}
	}
	goTo(t, a, entDevice, "PIHUB")
	see("pi", why, "x retirer d'ici")
	press(a, "x")
	see("question about pi", "Retirer pi d'ici ?", why)
	press(a, "o")
	see("pi removed", "pi est retiré d'ici seulement", why)

	goTo(t, a, entDevice, "PIXEL")
	see("the one that removed this one", "x retirer du groupe")
	press(a, "x", "o")
	see("it is removed", "Pixel 8 est retiré du groupe")

	f.status.Problems = nil
	a.Refresh()
	goTo(t, a, entDevice, "PIHUB")
	press(a, "x")
	see("without the warning", "Retirer pi du groupe ?")
	f.status.Problems = out // the daemon gives it again
	press(a, "o")
	see("pi removed all the same", "pi est retiré d'ici seulement", why)
	if want := []string{"DELETE /devices/PIHUB", "DELETE /devices/PIXEL", "DELETE /devices/PIHUB"}; !slices.Equal(f.calls, want) {
		t.Errorf("requests %q, want %q", f.calls, want)
	}
}

func TestNewFolder(t *testing.T) {
	f := fixture()
	a := newApp(f)
	goTo(t, a, entNewFolder, "")
	press(a, KeyEnter, "/srv/Été 2026", KeyEnter)
	pr, ok := a.modal.(*prompt)
	if !ok || string(pr.value) != "Été 2026" {
		t.Fatalf("label prompt: %#v", a.modal)
	}
	press(a, KeyEnter, KeyDown, KeyEnter) // send only
	press(a, KeyDown, " ", KeyEnter)      // shared with the pi
	want := []string{`POST /folders {"id":"ete-2026-abcde","label":"Été 2026","path":"/srv/Été 2026","type":"sendonly","devices":["PIHUB"]}`}
	if !slices.Equal(f.calls, want) {
		t.Fatalf("calls %q, want %q", f.calls, want)
	}
}

func TestAcceptOffered(t *testing.T) {
	f := fixture()
	f.status.Offered[0].Label = ".."
	a := newApp(f)
	goTo(t, a, entOffered, "photos-k2j4h")
	press(a, KeyEnter)
	pr, ok := a.modal.(*prompt)
	if !ok || string(pr.value) != "~/Sync" {
		t.Fatalf("path prompt: %#v", a.modal)
	}
	press(a, KeyCtrlU, "/data/photos", KeyEnter)
	if want := []string{`POST /folders {"id":"photos-k2j4h","path":"/data/photos"}`}; !slices.Equal(f.calls, want) {
		t.Fatalf("calls %q, want %q", f.calls, want)
	}
}

func TestIgnoreOfferedAsksFirst(t *testing.T) {
	f := fixture()
	a := newApp(f)
	goTo(t, a, entOffered, "photos-k2j4h")
	press(a, "x", KeyEsc)
	if len(f.calls) != 0 || a.modal != nil {
		t.Fatalf("x then Esc: calls %q, modal %v", f.calls, a.modal)
	}
	press(a, "x", "o")
	if want := []string{"POST /offered/photos-k2j4h/ignore"}; !slices.Equal(f.calls, want) {
		t.Fatalf("calls %q, want %q", f.calls, want)
	}
}

func TestAdoptTakesOnlyJoinStrings(t *testing.T) {
	f := fixture()
	f.answer["POST /pairing/adopt"] = node.PairResult{Device: "RPI2", Name: "rpi2"}
	a := newApp(f)
	goTo(t, a, entAddDevice, "")
	press(a, KeyEnter, KeyDown, KeyEnter) // adopt
	press(a, KeyDown, KeyEnter)           // untrusted
	press(a, KeyEnter)                    // no folder
	press(a, "hlekkr://pair?x=1", KeyEnter)
	if len(f.calls) != 0 || a.err == "" {
		t.Fatalf("a pair string was adopted: calls %q, error %q", f.calls, a.err)
	}
	press(a, KeyEnter, KeyDown, KeyEnter, KeyDown, KeyEnter, KeyEnter, "hlekkr://join?k=abc", KeyEnter)
	want := []string{`POST /pairing/adopt {"payload":"hlekkr://join?k=abc","trust":"untrusted"}`}
	if !slices.Equal(f.calls, want) {
		t.Fatalf("calls %q, want %q", f.calls, want)
	}
}

func TestPairingClosesWhenDeviceArrives(t *testing.T) {
	f := fixture()
	f.answer["POST /pairing"] = node.PairingOffer{Payload: "hlekkr://pair?t=1", Expires: t0.Add(5 * time.Minute),
		QR: pairing.QR{Size: 2, Rows: []string{"10", "01"}}}
	a := newApp(f)
	goTo(t, a, entAddDevice, "")
	press(a, KeyEnter, KeyEnter, KeyEnter, KeyEnter)
	if _, ok := a.modal.(*pairView); !ok {
		t.Fatalf("no pairing code: %#v", a.modal)
	}
	if !strings.Contains(a.Frame(100, 30), "Valable encore 5:00") {
		t.Fatal("the code's validity is not shown")
	}
	f.devices = append(f.devices, node.DeviceStatus{ID: "X13", Name: "x13", Trust: "trusted"})
	a.Refresh()
	if a.modal != nil {
		t.Fatal("the code stays shown after the pairing")
	}
	if e, _ := a.current(); e != (entry{entDevice, "X13"}) {
		t.Fatalf("selected %v, want the new device", e)
	}
}

func TestProblemAction(t *testing.T) {
	f := fixture()
	f.status.Problems = []node.Problem{{Level: "warning", Kind: "peer-error", Source: "PIXEL", Device: "PIXEL", Action: "dismiss"}}
	a := newApp(f)
	goTo(t, a, entProblem, problemKey(f.status.Problems[0]))
	press(a, KeyEnter)
	if want := []string{`POST /problems/dismiss {"kind":"peer-error","device":"PIXEL","source":"PIXEL"}`}; !slices.Equal(f.calls, want) {
		t.Fatalf("calls %q, want %q", f.calls, want)
	}
}

// TestRecoverySheet: the warning's action asks first, then creates the sheet
// and shows it until Escape.
func TestRecoverySheet(t *testing.T) {
	f := fixture()
	f.status.Problems = []node.Problem{{Level: "warning", Kind: "no-recovery-sheet", Folder: "docs-a1b2c", Action: "recovery-sheet"}}
	body := strings.Repeat("ABCDEFGH", 12)
	f.answer["POST /recovery-sheet"] = node.RecoverySheet{Text: vault.SheetPrefix + body, Folders: []string{"docs-a1b2c"},
		Nodes: []string{"pi"}, Created: t0}
	a := newApp(f)
	goTo(t, a, entProblem, problemKey(f.status.Problems[0]))
	press(a, KeyEnter, KeyEsc)
	if len(f.calls) != 0 || a.modal != nil {
		t.Fatalf("Enter then Escape: calls %q, modal %v", f.calls, a.modal)
	}
	press(a, KeyEnter, "o")
	if want := []string{"POST /recovery-sheet"}; !slices.Equal(f.calls, want) {
		t.Fatalf("calls %q, want %q", f.calls, want)
	}
	if _, ok := a.modal.(*sheetView); !ok {
		t.Fatalf("no sheet shown: %#v", a.modal)
	}
	screen := csi.ReplaceAllString(a.Frame(100, 40), "")
	for _, want := range []string{"Fiche de secours", "docs-a1b2c", "pi", body[:6] + " " + body[6:12]} {
		if !strings.Contains(screen, want) {
			t.Fatalf("sheet screen lacks %q:\n%s", want, screen)
		}
	}
	press(a, KeyEsc)
	if a.modal != nil || strings.Contains(csi.ReplaceAllString(a.Frame(100, 40), ""), body[:6]) {
		t.Fatal("the sheet stays on the screen after Escape")
	}
}

func TestDaemonDown(t *testing.T) {
	f := fixture()
	f.down = true
	a := newApp(f)
	if len(a.entries) != 0 || !strings.Contains(a.Frame(80, 24), "démon injoignable") {
		t.Fatal("a daemon that does not answer is not shown")
	}
	press(a, KeyEnter, "x")
	if a.Quit() {
		t.Fatal("quit without q")
	}
	press(a, "q")
	if !a.Quit() {
		t.Fatal("q does not quit")
	}
}

var csi = regexp.MustCompile(`\x1b\[[0-9;?]*[A-Za-z]`)

// TestFrameSize: every line takes the screen's width exactly, whatever the
// names, and what comes from other devices cannot reach the terminal.
// checkFrame draws the screen, which holds as many lines and columns as the
// window, and no control character but those of the interface.
func checkFrame(t *testing.T, a *App, w, h int) {
	t.Helper()
	body := strings.TrimSuffix(strings.TrimPrefix(a.Frame(w, h), "\x1b[?2026h\x1b[H"), "\x1b[?2026l")
	lines := strings.Split(body, "\r\n")
	if len(lines) != h {
		t.Fatalf("%dx%d: %d lines", w, h, len(lines))
	}
	for i, l := range lines {
		plain := csi.ReplaceAllString(l, "")
		if strings.ContainsAny(plain, "\x1b\x07\n\r\u202e") {
			t.Fatalf("%dx%d line %d: control characters reach the terminal: %q", w, h, i, plain)
		}
		if got := textWidth(plain); got != w {
			t.Fatalf("%dx%d line %d is %d columns: %q", w, h, i, got, plain)
		}
	}
}

func TestFrameSize(t *testing.T) {
	f := fixture()
	f.devices[0].Name = "evil\x1b]0;title\x07\u202eabc"
	f.folders[0].Label = strings.Repeat("très long 文件 ", 20)
	a := newApp(f)
	for _, size := range [][2]int{{80, 24}, {41, 10}, {200, 60}, {30, 5}} {
		for _, sel := range []int{0, 3, len(a.entries) - 1} {
			a.sel = sel
			checkFrame(t, a, size[0], size[1])
		}
	}
}

func TestParseKeys(t *testing.T) {
	for _, tc := range []struct {
		in   string
		keys []Key
		rest string
	}{
		{"\x1b[A\x1bOBj", []Key{{Code: KeyUp}, {Code: KeyDown}, {Code: KeyRune, Rune: 'j'}}, ""},
		{"\x1b[5~\x1b[3~\x1b[99~", []Key{{Code: KeyPgUp}, {Code: KeyDelete}}, ""},
		{"é\r\x7f\x15\x03", []Key{{Code: KeyRune, Rune: 'é'}, {Code: KeyEnter}, {Code: KeyBackspace}, {Code: KeyCtrlU}, {Code: KeyCtrlC}}, ""},
		{"\x1bq", []Key{{Code: KeyEsc}, {Code: KeyRune, Rune: 'q'}}, ""},
		{"a\x1b", []Key{{Code: KeyRune, Rune: 'a'}}, "\x1b"},
		{"\x1b[1", nil, "\x1b[1"},
		{"\x1b[" + strings.Repeat("1", 20), nil, ""},
		{"\x01\x1a", nil, ""},
	} {
		keys, rest := parseKeys([]byte(tc.in))
		if !slices.Equal(keys, tc.keys) || string(rest) != tc.rest {
			t.Errorf("parseKeys(%q) = %v, %q; want %v, %q", tc.in, keys, rest, tc.keys, tc.rest)
		}
	}
	// A sequence cut in two reads.
	_, rest := parseKeys([]byte("\x1b["))
	if keys, _ := parseKeys(append(rest, 'B')); !slices.Equal(keys, []Key{{Code: KeyDown}}) {
		t.Errorf("cut sequence gives %v", keys)
	}
}

func TestPadTo(t *testing.T) {
	r := line("abcdef", 0).add("文件文件", bold)
	for w := 1; w < 14; w++ {
		n := 0
		for _, sp := range padTo(r, w) {
			n += textWidth(sp.text)
		}
		if n != w {
			t.Errorf("padTo(%d) takes %d columns", w, n)
		}
	}
}

func TestWrap(t *testing.T) {
	got := wrap("un deux trois quatre", 9)
	if want := []string{"un deux", "trois", "quatre"}; !slices.Equal(got, want) {
		t.Errorf("wrap = %q, want %q", got, want)
	}
	if got := wrap("dans « Dossiers proposés » : oui", 12); !slices.Equal(got, []string{"dans", "«\u00a0Dossiers", "proposés\u00a0»\u00a0:", "oui"}) {
		t.Errorf("wrap quotes = %q", got)
	}
	// A wide character wider than the line still moves on.
	if got := wrap("文件", 1); !slices.Equal(got, []string{"文", "件"}) {
		t.Errorf("wrap wide = %q", got)
	}
}

func TestNewFolderID(t *testing.T) {
	for label, want := range map[string]string{
		"Été 2026/Photos":       "ete-2026-photos-t",
		"":                      "folder-t",
		"!!!":                   "folder-t",
		strings.Repeat("a", 60): strings.Repeat("a", 40) + "-t",
	} {
		if got := newFolderID(label, "t"); got != want {
			t.Errorf("newFolderID(%q) = %q, want %q", label, got, want)
		}
	}
	if r := randomTail(); len(r) != 5 {
		t.Errorf("tail %q", r)
	}
}

func TestSuggestedPath(t *testing.T) {
	for label, want := range map[string]string{"Musique": "~/Musique", "a/b": "~/a-b", "..": "~/Sync", ".config": "~/config"} {
		if got := suggestedPath(model.OfferedFolder{ID: "x", Label: label}); got != want {
			t.Errorf("suggestedPath(%q) = %q, want %q", label, got, want)
		}
	}
}

// TestHeaderShowsVersion: the daemon's version, and the advice to restart
// it when it is not the one of this command.
func TestHeaderShowsVersion(t *testing.T) {
	defer func(v string) { brand.Version = v }(brand.Version)
	f := fixture()
	f.status.Version = "0.9.0"
	brand.Version = "0.9.0"
	a := newApp(f)
	if h := a.Frame(120, 30); !strings.Contains(h, "0.9.0") || strings.Contains(h, "redémarrer") {
		t.Fatalf("same version: %q", strings.SplitN(h, "\n", 2)[0])
	}
	brand.Version = "0.10.0"
	if h := a.Frame(120, 30); !strings.Contains(h, "0.9.0") || !strings.Contains(h, "redémarrer le démon") {
		t.Fatalf("other version: %q", strings.SplitN(h, "\n", 2)[0])
	}
}

// TestHeaderCountsProblems: the daemon cuts its long lists, and one entry then
// stands for the others.
func TestHeaderCountsProblems(t *testing.T) {
	f := fixture()
	f.status.Problems = []node.Problem{{Level: "warning", Kind: "file-error", Folder: "docs", Name: "a"},
		{Level: "warning", Kind: "file-error", Folder: "docs", More: 70}}
	if h := strings.SplitN(newApp(f).Frame(120, 30), "\n", 2)[0]; !strings.Contains(h, " 71 problèmes") {
		t.Errorf("header %q", h)
	}
}

// TestDeviceSeenVia: a device never seen here but seen through another one
// says through which, and when (D64).
func TestDeviceSeenVia(t *testing.T) {
	a := newApp(fixture())
	d := node.DeviceStatus{Name: "coffre", Trust: "untrusted",
		SeenVia: &node.Sighting{At: t0.Add(-10 * time.Minute), Device: "XPS", Name: "xps"}}
	if got := a.deviceMeta(d); got != "vu via xps il y a 10 min · non fiable" {
		t.Fatalf("meta %q", got)
	}
	d.SeenVia = nil
	if got := a.deviceMeta(d); got != "vu jamais · non fiable" {
		t.Fatalf("meta %q", got)
	}
}

// TestChangesThatAreNotSent: a receive-only folder in which files were changed
// is up to date, and not the same as on the other devices: the list tells it,
// and the folder says why.
func TestChangesThatAreNotSent(t *testing.T) {
	f := fixture()
	f.folders[0].Type = "receiveonly"
	for changes, want := range map[int][2]string{
		0: {"Documents · à jour │", ""},
		1: {"Documents · à jour · 1 changement non", "1 changement fait ici n'est pas envoyé (réception seule)."},
		3: {"Documents · à jour · 3 changements no", "3 changements faits ici ne sont pas envoyés (réception seule)."},
	} {
		f.folders[0].ReceiveOnlyChanges = changes
		a := newApp(f)
		goTo(t, a, entFolder, "docs-a1b2c")
		text := oneLine(screen(a, 160, 30))
		if !strings.Contains(text, want[0]) || !strings.Contains(text, want[1]) || changes == 0 && strings.Contains(text, "envoyé") {
			t.Errorf("%d changes:\n%s", changes, text)
		}
	}
}

// TestRemovedVaultIsTakenBack: an untrusted node lists the folders that it was
// told to keep no more, and takes one back without asking for a path. A
// trusted device does not list the offers that it ignores.
func TestRemovedVaultIsTakenBack(t *testing.T) {
	f := fixture()
	f.status.Offered = nil
	f.status.Ignored = []config.IgnoredFolder{{ID: "old-x1y2z", Label: "old-x1y2z", Device: "PIHUB"}}
	a := newApp(f)
	if slices.Contains(a.entries, entry{entRemoved, "old-x1y2z"}) {
		t.Error("a trusted device lists an offer that it ignores")
	}

	f.status.Untrusted = true
	f.folders = []node.FolderStatus{{Status: engine.Status{ID: "docs", Label: "docs", Type: "vault"}, Devices: []string{"PIHUB"}}}
	a.Refresh()
	goTo(t, a, entFolder, "docs")
	press(a, "x")
	if text := oneLine(screen(a, 100, 30)); !strings.Contains(text, "copies chiffrées restent") {
		t.Errorf("before the removal: %s", text)
	}
	press(a, "o")
	goTo(t, a, entRemoved, "old-x1y2z")
	if text := oneLine(screen(a, 100, 30)); !strings.Contains(text, "Dossiers retirés") || !strings.Contains(text, "garder de nouveau") {
		t.Errorf("a removed folder: %s", text)
	}
	press(a, KeyEnter)

	// Neither does a folder that only a device restored from a sheet offers.
	f.status.Offered = []model.OfferedFolder{{ID: "photos-k2j4h", Label: "photos-k2j4h", Device: "PIXEL"}}
	a.Refresh()
	goTo(t, a, entOffered, "photos-k2j4h")
	press(a, KeyEnter)
	want := []string{`DELETE /folders/docs`, `POST /folders {"id":"old-x1y2z","path":"","type":"vault"}`,
		`POST /folders {"id":"photos-k2j4h","path":"","type":"vault"}`}
	if !slices.Equal(f.calls, want) {
		t.Errorf("requests %q, want %q", f.calls, want)
	}
}
