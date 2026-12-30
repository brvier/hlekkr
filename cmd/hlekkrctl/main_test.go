package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"hlekkr/core/api"
	"hlekkr/core/brand"
	"hlekkr/core/engine"
	"hlekkr/core/identity"
	"hlekkr/core/node"
	"hlekkr/core/pairing"
	"hlekkr/core/protocol/pb"
	"hlekkr/core/vault"
)

// runMain makes the test binary run as the program itself.
const runMain = "RUN_MAIN"

func TestMain(m *testing.M) {
	if os.Getenv(runMain) != "" {
		main()
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// fakeDaemon answers fixed values on a socket and records the requests.
type fakeDaemon struct {
	sock    string
	answers map[string]any // by "METHOD /path"; an error is a refusal
	notes   bytes.Buffer   // what the last command said aside

	mu    sync.Mutex
	calls []string // "METHOD /path body", the path as it was sent
}

func newFakeDaemon(t *testing.T, answers map[string]any) *fakeDaemon {
	t.Helper()
	// Not t.TempDir: with the test's name, a socket's path gets too long.
	dir, err := os.MkdirTemp("", "ctl")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	f := &fakeDaemon{sock: filepath.Join(dir, "s"), answers: answers}
	ln, err := net.Listen("unix", f.sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: f}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	return f
}

func (f *fakeDaemon) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	f.mu.Lock()
	f.calls = append(f.calls, strings.TrimSpace(r.Method+" "+r.URL.EscapedPath()+" "+string(body)))
	f.mu.Unlock()
	v, ok := f.answers[r.Method+" "+r.URL.Path]
	switch {
	case ok:
	case r.Method == "GET" && r.URL.Path == "/folders":
		v = []node.FolderStatus{}
	case r.Method == "GET" && r.URL.Path == "/devices":
		v = []node.DeviceStatus{}
	default:
		v = map[string]bool{"ok": true}
	}
	w.Header().Set("Content-Type", "application/json")
	if err, refused := v.(error); refused {
		w.WriteHeader(http.StatusBadRequest)
		v = api.Error{Error: err.Error()}
	}
	json.NewEncoder(w).Encode(v)
}

// run plays a command line against the fake daemon and returns the requests
// it made.
func (f *fakeDaemon) run(args ...string) (out string, calls []string, err error) {
	return f.runWith(strings.NewReader(""), args...)
}

// runWith is run with a standard input.
func (f *fakeDaemon) runWith(in io.Reader, args ...string) (out string, calls []string, err error) {
	f.mu.Lock()
	f.calls = nil
	f.mu.Unlock()
	var b bytes.Buffer
	f.notes.Reset()
	err = run(append([]string{"--socket", f.sock}, args...), in, &b, &f.notes)
	f.mu.Lock()
	defer f.mu.Unlock()
	return b.String(), slices.Clone(f.calls), err
}

var (
	idPixel = deviceID("pixel")
	idPi    = deviceID("pi")
)

// deviceID makes a valid identifier from a word.
func deviceID(seed string) string {
	var id identity.DeviceID
	copy(id[:], strings.Repeat(seed, 32))
	return id.String()
}

// payload is a pairing string of a kind, as another device shows it.
func payload(t *testing.T, kind pairing.Kind) string {
	t.Helper()
	id, err := identity.ParseDeviceID(idPi)
	if err != nil {
		t.Fatal(err)
	}
	s, err := pairing.Payload{Kind: kind, ID: id, Token: make([]byte, pairing.TokenSize), Addresses: []string{"192.0.2.1:22100"}}.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// TestDeviceAddSendsOnlyWhatIsGiven: declaring a known device again, to
// change its address, says nothing of its trust: the daemon keeps the one it
// has. Saying "trusted" would give an untrusted node the folder keys.
func TestDeviceAddSendsOnlyWhatIsGiven(t *testing.T) {
	d := newFakeDaemon(t, map[string]any{"GET /status": node.Status{API: node.APIVersion}, "GET /devices": []node.DeviceStatus{{ID: idPi}}})
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"device", "add", idPi, "--addr", "192.0.2.7:22100"},
			`POST /devices {"id":"` + idPi + `","addresses":["192.0.2.7:22100"]}`},
		{[]string{"device", "add", idPi, "--trust", "untrusted", "--name", "vps"},
			`POST /devices {"id":"` + idPi + `","name":"vps","trust":"untrusted"}`},
	} {
		if _, calls, err := d.run(tc.args...); err != nil || !slices.Equal(calls, []string{"GET /devices", "GET /status", tc.want}) {
			t.Errorf("%q: %q, %v; want %q", tc.args, calls, err, tc.want)
		}
	}
}

// TestAdoptSendsOnlyWhatIsGiven: a known device may be adopted again, for one
// more folder. The daemon keeps the trust it has when none is given; "trusted"
// would ask it to read what an untrusted node keeps encrypted.
func TestAdoptSendsOnlyWhatIsGiven(t *testing.T) {
	d := newFakeDaemon(t, map[string]any{"POST /pairing/adopt": node.PairResult{Device: idPi, Name: "pi", Trust: "untrusted", Already: true}})
	join := payload(t, pairing.KindJoin)
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"adopt", join, "--folder", "docs"}, `"folders":["docs"]}`},
		{[]string{"adopt", join, "--trust", "untrusted"}, `"trust":"untrusted"}`},
	} {
		_, calls, err := d.run(tc.args...)
		if err != nil || len(calls) != 1 || !strings.HasSuffix(calls[0], tc.want) || strings.Contains(calls[0], `"trusted"`) {
			t.Errorf("%q: %q, %v; want %s", tc.args, calls, err, tc.want)
		}
	}
}

// TestPairStringTakesNoGrant: the device that shows a "pair" string chooses
// what it grants; an option that would not be applied is refused, with what
// to do instead, rather than ignored.
func TestPairStringTakesNoGrant(t *testing.T) {
	d := newFakeDaemon(t, map[string]any{
		"POST /pairing/use":   node.PairResult{Device: idPi, Name: "pi", Trust: "trusted", SelfTrust: "untrusted"},
		"POST /pairing/adopt": node.PairResult{Device: idPi, Name: "pi", Trust: "untrusted"},
	})
	pair, join := payload(t, pairing.KindPair), payload(t, pairing.KindJoin)
	for _, args := range [][]string{
		{"pair", "--trust", "untrusted", pair},
		{"pair", pair, "--trust", "trusted"},
		{"pair", "--folder", "docs", pair},
		{"pair", join},
	} {
		if _, calls, err := d.run(args...); err == nil || len(calls) != 0 || !strings.Contains(err.Error(), brand.CLIName+" adopt") {
			t.Errorf("%q: requests %q, error %v; want a refusal that names adopt", args, calls, err)
		}
	}
	if _, calls, err := d.run("adopt", pair); err == nil || len(calls) != 0 || !strings.Contains(err.Error(), brand.CLIName+" pair") {
		t.Errorf("adopt with a pair string: requests %q, error %v; want a refusal that names pair", calls, err)
	}
	// What the string allows still works, and says what each side is now.
	out, calls, err := d.run("pair", pair)
	if err != nil || len(calls) != 1 || strings.Contains(calls[0], "trust") {
		t.Errorf("pair: requests %q, %v", calls, err)
	}
	if !strings.Contains(out, "pi ("+idPi[:7]+"), de confiance") || !strings.Contains(out, "non fiable") {
		t.Errorf("pair does not say the trust of both devices: %q", out)
	}
	_, calls, err = d.run("adopt", "--folder", "docs", join, "--trust", "untrusted")
	if err != nil || len(calls) != 1 || !strings.Contains(calls[0], `"trust":"untrusted","folders":["docs"]`) {
		t.Errorf("adopt: requests %q, %v", calls, err)
	}
}

// TestArgumentsAreChecked: a command does what its whole line says or
// nothing. An argument too many, an empty name or an unknown option is an
// error, and no request leaves.
func TestArgumentsAreChecked(t *testing.T) {
	d := newFakeDaemon(t, map[string]any{
		"GET /devices": []node.DeviceStatus{{ID: idPixel, Name: "Pixel"}, {ID: idPi}}, // one has no name
	})
	for _, args := range [][]string{
		{"status", "docs"}, {"status", "--all"}, {"overview", "x"}, {"id", "x"}, {"folders", "docs"}, {"devices", "pi"}, {"version", "x"},
		{"folder"}, {"folder", "docs", "pause"}, {"folder", "docs", "remove"}, {"folder", ""}, {"folder", "pause"},
		{"folder", "remove", ""}, {"folder", "remove", "docs", "photos"}, {"folder", "share", "docs"},
		{"folder", "add", "docs", "/srv/docs", "/srv/photos"}, {"folder", "add", "docs", "/srv/docs", "--devices", "pi"},
		{"rescan"}, {"rescan", ""}, {"rescan", "docs", "photos"}, {"rotate-key", "docs", "photos"}, {"conflicts", "docs", "a.txt"},
		{"confirm-deletions", "docs", "photos"}, {"confirm-deletions", "docs", "--count", "-1"},
		{"resolve", "docs", "a.txt"}, {"resolve", "docs", "", "--keep", "both"}, {"resolve", "docs", "a", "b", "--keep", "both"},
		{"join", "--trust", "untrusted"}, {"join", "docs"}, {"recovery-sheet", "docs"}, {"restore", "fiche.txt"},
		{"pair", "a", "b"}, {"pair", "cancel", "x"}, {"pair", "cancel", "--trust", "untrusted"}, {"adopt"}, {"adopt", ""},
		{"device"}, {"device", "add"}, {"device", "add", idPi, "vps"}, {"device", "remove"}, {"device", "remove", "Pixel", "x"},
		{"dismiss"}, {"dismiss", "conflict", "docs"}, {"events", "docs", "--follow"}, {"unknown"},
	} {
		if out, calls, err := d.run(args...); err == nil || len(calls) != 0 {
			t.Errorf("%q: requests %q, output %q, error %v; want a refusal before any request", args, calls, out, err)
		}
	}
	// An empty name is nobody's, not that of the device which has none.
	for _, args := range [][]string{
		{"device", "remove", ""}, {"device", "remove", "  "}, {"folder", "share", "docs", ""}, {"folder", "unshare", "docs", ""},
		{"folder", "add", "docs", "/srv/docs", "--device", ""}, {"dismiss", "self-revoked", "--device", ""}, {"dismiss", "conflict", "--source", ""},
	} {
		_, calls, err := d.run(args...)
		if calls = slices.DeleteFunc(calls, func(c string) bool { return strings.HasPrefix(c, "GET ") }); err == nil || len(calls) != 0 {
			t.Errorf("%q: requests %q, error %v; want a refusal", args, calls, err)
		}
	}
}

// TestHelp: asking for help is not an error, shows it, and does nothing
// else, whatever the command.
func TestHelp(t *testing.T) {
	d := newFakeDaemon(t, nil)
	for _, args := range [][]string{
		{"-h"}, {"--help"}, {"status", "-h"}, {"recovery-sheet", "--help"}, {"folder", "docs", "-h"}, {"folder", "add", "--help"},
		{"device", "remove", "pi", "-h"}, {"pair", "-h"}, {"events", "-h"},
	} {
		out, calls, err := d.run(args...)
		if err != nil || len(calls) != 0 || !strings.Contains(out, "Usage : "+brand.CLIName) {
			t.Errorf("%q: requests %q, output %.40q, error %v", args, calls, out, err)
		}
	}
}

// TestJSONAfterTheCommand: --json means the same before and after it.
func TestJSONAfterTheCommand(t *testing.T) {
	d := newFakeDaemon(t, map[string]any{"GET /status": node.Status{Name: "xps"}, "GET /folders/docs": node.FolderStatus{}})
	for _, args := range [][]string{{"--json", "status"}, {"status", "--json"}, {"folder", "docs", "--json"}, {"rescan", "--json", "docs"}} {
		if out, _, err := d.run(args...); err != nil || !json.Valid([]byte(out)) {
			t.Errorf("%q: output %q, error %v; want JSON", args, out, err)
		}
	}
}

// TestIdentifiersStayInTheirPlace: what is typed as an identifier cannot
// become another request.
func TestIdentifiersStayInTheirPlace(t *testing.T) {
	d := newFakeDaemon(t, nil)
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"rescan", "docs-a1b2c"}, "POST /folders/docs-a1b2c/rescan"},
		{[]string{"rescan", "docs?"}, "POST /folders/docs%3F/rescan"},
		{[]string{"rescan", "a b"}, "POST /folders/a%20b/rescan"},
		{[]string{"rotate-key", "docs/../../pairing"}, "POST /folders/docs%2F..%2F..%2Fpairing/rotate-key"},
		{[]string{"folder", "remove", ".."}, "DELETE /folders/%2E%2E"},
		{[]string{"folder", "ignore", "x#y"}, "POST /offered/x%23y/ignore"},
		{[]string{"conflicts", "../status"}, "GET /folders/..%2Fstatus/conflicts"},
	} {
		if _, calls, _ := d.run(tc.args...); !slices.Equal(calls, []string{tc.want}) {
			t.Errorf("%q: requests %q, want %q", tc.args, calls, tc.want)
		}
	}
}

// evil is a text another device can choose: it would write into the
// clipboard, move the cursor and add a line of its own.
const evil = "vps\x1b]52;c;cm0=\x07\x1b[2K\x1b[1A\n  forgé\t\u202e"

// fill puts evil in every text of v, and one element in every list.
func fill(v reflect.Value) {
	switch v.Kind() {
	case reflect.String:
		v.SetString(evil)
	case reflect.Int, reflect.Int64:
		v.SetInt(3)
	case reflect.Uint32, reflect.Uint64:
		v.SetUint(3)
	case reflect.Bool:
		v.SetBool(true)
	case reflect.Pointer:
		v.Set(reflect.New(v.Type().Elem()))
		fill(v.Elem())
	case reflect.Slice:
		v.Set(reflect.MakeSlice(v.Type(), 1, 1))
		fill(v.Index(0))
	case reflect.Map:
		k, e := reflect.New(v.Type().Key()).Elem(), reflect.New(v.Type().Elem()).Elem()
		fill(k)
		fill(e)
		v.Set(reflect.MakeMap(v.Type()))
		v.SetMapIndex(k, e)
	case reflect.Struct:
		if v.Type() == reflect.TypeFor[time.Time]() {
			v.Set(reflect.ValueOf(time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)))
			return
		}
		if v.Type() == reflect.TypeFor[pairing.QR]() {
			return // drawn by this program, not shown as text
		}
		for i := range v.NumField() {
			if v.Field(i).CanSet() {
				fill(v.Field(i))
			}
		}
	}
}

func filled[T any]() T {
	var v T
	fill(reflect.ValueOf(&v).Elem())
	return v
}

// TestTextFromOtherDevicesIsFiltered: whatever a device calls itself, its
// files or its problems, a terminal gets characters to show and nothing to
// act on, and a table keeps its lines.
func TestTextFromOtherDevicesIsFiltered(t *testing.T) {
	d := newFakeDaemon(t, map[string]any{
		"GET /status":                 filled[node.Status](),
		"GET /folders":                []node.FolderStatus{filled[node.FolderStatus]()},
		"GET /folders/docs":           filled[node.FolderStatus](),
		"GET /folders/docs/conflicts": []node.Conflict{filled[node.Conflict]()},
		"GET /devices":                []node.DeviceStatus{filled[node.DeviceStatus]()},
		"GET /events":                 filled[node.Event](),
		"POST /pairing/use":           filled[node.PairResult](),
		"POST /pairing/adopt":         node.PairResult{Device: evil, Name: evil, Trust: "untrusted"},
		"POST /conflicts/resolve":     map[string]string{"kept": evil},
		"POST /recovery-sheet":        node.RecoverySheet{Text: vault.SheetPrefix + "ABCDEF", Folders: []string{evil}, Nodes: []string{evil}},
		"POST /restore":               node.RestoreResult{Folders: map[string]string{evil: evil}, Present: []string{evil}, Warnings: []string{evil}},
		"POST /pairing":               node.PairingOffer{Kind: pairing.KindPair, Payload: evil},
	})
	sheet := filepath.Join(t.TempDir(), "fiche.txt")
	os.WriteFile(sheet, []byte("x"), 0o600)
	for _, args := range [][]string{
		{"status"}, {"id"}, {"folders"}, {"folder", "docs"}, {"conflicts", "docs"}, {"devices"}, {"events"},
		{"pair", payload(t, pairing.KindPair)}, {"adopt", payload(t, pairing.KindJoin)}, {"pair"}, {"join"},
		{"resolve", "docs", "a", "--keep", "both"}, {"recovery-sheet"}, {"restore", sheet, "/srv/x"},
	} {
		out, _, err := d.run(args...)
		if err != nil {
			t.Errorf("%q: %v", args, err)
		}
		if strings.ContainsAny(out, "\x1b\x07\t\u202e") {
			t.Errorf("%q: control characters reach the terminal: %q", args, out)
		}
		for _, l := range strings.Split(out, "\n") {
			if strings.HasPrefix(l, "  forgé") {
				t.Errorf("%q: a name adds a line of its own: %q", args, out)
			}
		}
	}
	// The JSON output stays as the daemon gave it.
	out, _, _ := d.run("--json", "devices")
	var ds []node.DeviceStatus
	if err := json.Unmarshal([]byte(out), &ds); err != nil || len(ds) != 1 || ds[0].Name != evil {
		t.Errorf("--json devices changed the name: %q (%v)", out, err)
	}
}

// TestErrorIsOneCleanLine: an error may quote a name as well, or hold several
// errors. The desktop panel shows the last line of it.
func TestErrorIsOneCleanLine(t *testing.T) {
	d := newFakeDaemon(t, map[string]any{"POST /folders/docs/rescan": errors.New("a: " + evil + "\nb: refused")})
	cmd := exec.Command(os.Args[0], "--socket", d.sock, "rescan", "docs")
	cmd.Env = append(os.Environ(), runMain+"=1")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	err := cmd.Run()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 1 {
		t.Errorf("the command ends with %v, want exit status 1", err)
	}
	line := stderr.String()
	if !strings.HasPrefix(line, "erreur : a: vps") || !strings.HasSuffix(line, "b: refused\n") ||
		strings.Count(line, "\n") != 1 || strings.ContainsAny(line, "\x1b\x07\t\u202e") {
		t.Errorf("error shown as %q", line)
	}
}

// TestSuggestedCommands: the command shown for a conflict, pasted into a
// shell, names that file whatever its name and runs nothing else. It does
// not choose for the user either: pasted as it is, it is refused.
func TestSuggestedCommands(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no shell")
	}
	for _, name := range []string{
		"notes.conflict-ABCDEFG-20261206-120000.txt",
		"Relevé d'identité.conflict-ABCDEFG-20261206-120000.pdf",
		"a.conflict-'$(touch pwned)'.txt",
		"- à trier.conflict-ABCDEFG-20261206-120000.txt",
		"--keep=both.conflict-ABCDEFG-20261206-120000.txt",
		"dir/a b.conflict-ABCDEFG-20261206-120000.txt",
	} {
		d := newFakeDaemon(t, map[string]any{
			"GET /status":                 node.Status{Problems: []node.Problem{{Level: "warning", Kind: "conflict", Folder: "docs", Name: name, Action: "resolve-conflict"}}},
			"GET /folders/docs/conflicts": []node.Conflict{{ConflictInfo: engine.ConflictInfo{Name: name, Original: "x"}}},
			"POST /conflicts/resolve":     map[string]string{"kept": "x"},
		})
		for _, args := range [][]string{{"status"}, {"conflicts", "docs"}} {
			out, _, err := d.run(args...)
			i := strings.Index(out, brand.CLIName+" resolve")
			if err != nil || i < 0 {
				t.Fatalf("%q: no command in %q (%v)", args, out, err)
			}
			line, _, _ := strings.Cut(out[i:], "\n")
			// The words the shell makes of the line, one per line.
			dir := t.TempDir()
			cmd := exec.Command(sh, "-c", brand.CLIName+` () { for a in "$@"; do printf '%s\n' "$a"; done; }`+"\n"+line)
			cmd.Dir = dir
			b, err := cmd.Output()
			if err != nil {
				t.Errorf("%q: the shell refuses %q: %v", name, line, err)
				continue
			}
			if left, _ := os.ReadDir(dir); len(left) != 0 {
				t.Errorf("%q: the pasted line ran something: %v", name, left)
			}
			words := strings.Split(strings.TrimSuffix(string(b), "\n"), "\n")
			if _, calls, err := d.run(words...); err == nil || len(calls) != 0 {
				t.Errorf("%q: pasted as it is, %q asks for %q (%v)", name, line, calls, err)
			}
			i = slices.Index(words, "CHOIX")
			if i < 0 {
				t.Errorf("%q: no choice to fill in %q", name, line)
				continue
			}
			words[i] = "original"
			_, calls, err := d.run(words...)
			var got api.ResolveRequest
			if err != nil || len(calls) != 1 || json.Unmarshal([]byte(strings.TrimPrefix(calls[0], "POST /conflicts/resolve ")), &got) != nil ||
				got != (api.ResolveRequest{Folder: "docs", Name: name, Keep: "original"}) {
				t.Errorf("%q: pasted %q with a choice: requests %q, error %v", name, line, calls, err)
			}
		}
	}
	// A name that cannot be shown as it is cannot be pasted.
	if got := resolveCommand("docs", "a\x1b[2K.conflict-x"); got != brand.CLIName+" ui" {
		t.Errorf("a name with an escape sequence: %q", got)
	}
}

// TestNameStartingWithADash: after "--" everything is an argument.
func TestNameStartingWithADash(t *testing.T) {
	d := newFakeDaemon(t, map[string]any{"POST /conflicts/resolve": map[string]string{"kept": "x"}})
	for _, args := range [][]string{
		{"resolve", "docs", "--keep", "original", "--", "- à trier.txt"},
		{"resolve", "--keep", "original", "--", "docs", "- à trier.txt"},
	} {
		_, calls, err := d.run(args...)
		if want := []string{`POST /conflicts/resolve {"folder":"docs","name":"- à trier.txt","keep":"original"}`}; err != nil || !slices.Equal(calls, want) {
			t.Errorf("%q: requests %q, error %v; want %q", args, calls, err, want)
		}
	}
	if _, calls, err := d.run("resolve", "docs", "--", "a.txt", "--keep", "original"); err == nil || len(calls) != 0 {
		t.Errorf("an option after -- was read as one: requests %q", calls)
	}
}

// TestConfirmDeletionsSaysHowMany: the number goes with the confirmation, so
// that deletions which came since are not confirmed with the others.
func TestConfirmDeletionsSaysHowMany(t *testing.T) {
	pending := node.FolderStatus{Status: engine.Status{ID: "docs", PendingDeletions: 640}}
	d := newFakeDaemon(t, map[string]any{"GET /status": node.Status{API: node.APIVersion}, "GET /folders/docs": pending})
	out, calls, err := d.run("confirm-deletions", "docs")
	want := []string{"GET /status", "GET /folders/docs", `POST /folders/docs/confirm-deletions {"count":640}`}
	if err != nil || !slices.Equal(calls, want) || !strings.Contains(out, "640") {
		t.Errorf("requests %q, output %q, error %v; want %q", calls, out, err, want)
	}
	// The number the user was shown is the one that counts.
	if _, calls, err = d.run("confirm-deletions", "docs", "--count", "12"); err != nil || !slices.Equal(calls, []string{"GET /status", `POST /folders/docs/confirm-deletions {"count":12}`}) {
		t.Errorf("--count: requests %q, error %v", calls, err)
	}
	// The command that "status" and "folder" show gives that number back.
	d.answers["GET /folders"] = []node.FolderStatus{pending}
	d.answers["GET /status"] = node.Status{API: node.APIVersion, Problems: []node.Problem{{Level: "warning", Kind: "mass-deletion", Folder: "docs", Action: "confirm-deletions"}}}
	for _, args := range [][]string{{"status"}, {"folder", "docs"}} {
		if out, _, err := d.run(args...); err != nil || !strings.Contains(out, brand.CLIName+" confirm-deletions docs --count 640\n") {
			t.Errorf("%q does not show the command with the number: %q (%v)", args, out, err)
		}
	}
	// Nothing waits: nothing is confirmed ahead of what may come.
	d.answers["GET /folders/docs"] = node.FolderStatus{Status: engine.Status{ID: "docs"}}
	if _, calls, err := d.run("confirm-deletions", "docs"); err == nil || !slices.Equal(calls, []string{"GET /status", "GET /folders/docs"}) {
		t.Errorf("nothing pending: requests %q, error %v; want a refusal", calls, err)
	}
}

// TestPausedFolderSaysSo: a folder that exchanges nothing is not "up to
// date".
func TestPausedFolderSaysSo(t *testing.T) {
	paused := node.FolderStatus{Status: engine.Status{ID: "docs", Label: "Documents", State: engine.StateIdle}, Paused: true}
	d := newFakeDaemon(t, map[string]any{
		"GET /status":       node.Status{State: "ok", Name: "xps", Folders: 2},
		"GET /folders":      []node.FolderStatus{paused, {Status: engine.Status{ID: "photos", State: engine.StateIdle}}},
		"GET /folders/docs": paused,
	})
	out, _, err := d.run("folders")
	line := ""
	for _, l := range strings.Split(out, "\n") {
		if strings.HasPrefix(l, "docs ") {
			line = l
		}
	}
	if err != nil || !strings.Contains(line, "suspendu") || strings.Contains(line, "à jour") {
		t.Errorf("folders: %q (%v)", out, err)
	}
	if out, _, err = d.run("folder", "docs"); err != nil || !strings.Contains(out, "État : suspendu") || strings.Contains(out, "à jour") {
		t.Errorf("folder docs: %q (%v)", out, err)
	}
	if out, _, err = d.run("status"); err != nil || !strings.Contains(out, "Dossiers : 2, dont 1 suspendu") {
		t.Errorf("status: %q (%v)", out, err)
	}
}

// TestWaitingFolderSaysSo: a folder that waits for a device, or for another
// network, does nothing, and is not up to date for all that.
func TestWaitingFolderSaysSo(t *testing.T) {
	waiting := node.FolderStatus{Status: engine.Status{ID: "docs", State: engine.StateIdle, NeedDeletions: 1}}
	d := newFakeDaemon(t, map[string]any{"GET /folders": []node.FolderStatus{waiting}, "GET /folders/docs": waiting})
	for _, args := range [][]string{{"folders"}, {"folder", "docs"}} {
		if out, _, err := d.run(args...); err != nil || !strings.Contains(out, "en attente") || strings.Contains(out, "à jour") {
			t.Errorf("%q: %v\n%s", args, err, out)
		}
	}
}

// TestChangesThatAreNotSent: a receive-only folder in which files were changed
// has all that the others have, and is not the same as theirs. Both are said.
func TestChangesThatAreNotSent(t *testing.T) {
	d := newFakeDaemon(t, map[string]any{})
	for changes, want := range map[int]struct{ state, sentence string }{
		0: {"à jour ", "envoyé"},
		1: {"à jour, 1 changement non envoyé ", "\n1 changement fait ici n'est pas envoyé (réception seule)\n"},
		3: {"à jour, 3 changements non envoyés ", "\n3 changements faits ici ne sont pas envoyés (réception seule)\n"},
	} {
		f := node.FolderStatus{Status: engine.Status{ID: "docs", Type: "receiveonly", State: engine.StateIdle, ReceiveOnlyChanges: changes}}
		d.answers["GET /folders"], d.answers["GET /folders/docs"] = []node.FolderStatus{f}, f
		if out, _, err := d.run("folders"); err != nil || !strings.Contains(out, want.state) {
			t.Errorf("%d changes, folders: %v\n%s", changes, err, out)
		}
		out, _, err := d.run("folder", "docs")
		if err != nil || !strings.Contains(out, "État : à jour\n") || strings.Contains(out, want.sentence) != (changes > 0) {
			t.Errorf("%d changes, folder: %v\n%s", changes, err, out)
		}
	}
}

// TestFileOfTheDevice: a file of the device itself is in no folder, and must
// not look like one at the root of the disk.
func TestFileOfTheDevice(t *testing.T) {
	d := newFakeDaemon(t, map[string]any{
		"GET /status": node.Status{Problems: []node.Problem{{Level: "warning", Kind: "state-unreadable", Name: "state.json.bad"}}},
		"GET /events": node.Event{Type: "file-error", Name: "state.json.bad"},
	})
	for _, cmd := range []string{"status", "events"} {
		if out, _, err := d.run(cmd); err != nil || !strings.Contains(out, " state.json.bad") {
			t.Errorf("%s: %v\n%s", cmd, err, out)
		}
	}
}

// TestStatusCountsProblems: the daemon cuts its long lists, and one entry then
// stands for the others.
func TestStatusCountsProblems(t *testing.T) {
	d := newFakeDaemon(t, map[string]any{"GET /status": node.Status{Problems: []node.Problem{
		{Level: "warning", Kind: "file-error", Folder: "docs", Name: "a"}, {Level: "warning", Kind: "file-error", Folder: "docs", More: 70}}}})
	if out, _, err := d.run("status"); err != nil || !strings.Contains(out, "Problèmes (71) :") {
		t.Errorf("%v\n%s", err, out)
	}
}

// TestTextThatIsNotUTF8: JSON cannot carry such a name. The daemon would
// get another one, and synchronize another directory.
func TestTextThatIsNotUTF8(t *testing.T) {
	d := newFakeDaemon(t, nil)
	sheet := filepath.Join(t.TempDir(), "fiche.txt")
	os.WriteFile(sheet, []byte("x"), 0o600)
	for _, args := range [][]string{
		{"folder", "add", "docs", "/srv/caf\xe9"},
		{"folder", "add", "docs", "/srv/docs", "--label", "caf\xe9"},
		{"folder", "add", "docs", "/srv/docs", "--ignore", "caf\xe9*"},
		{"restore", sheet, "/srv/caf\xe9"},
		{"resolve", "docs", "caf\xe9", "--keep", "both"},
		{"device", "add", idPi, "--name", "caf\xe9"},
	} {
		_, calls, err := d.run(args...)
		if err == nil || slices.ContainsFunc(calls, func(c string) bool { return !strings.HasPrefix(c, "GET ") }) {
			t.Errorf("%q: requests %q, error %v; want a refusal", args, calls, err)
		}
	}
	// The directory the command runs in counts as well.
	dir := filepath.Join(t.TempDir(), "caf\xe9")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Skipf("this filesystem refuses the name: %v", err)
	}
	t.Chdir(dir)
	if _, calls, err := d.run("folder", "add", "docs", "docs"); err == nil || len(calls) != 0 {
		t.Errorf("relative path: requests %q, error %v; want a refusal", calls, err)
	}
}

// TestRecoverySheetReadsBack: the whole output of the command, with what a
// terminal adds after it, is a sheet that restores; and it says what is lost
// without it.
func TestRecoverySheetReadsBack(t *testing.T) {
	d := newFakeDaemon(t, map[string]any{
		"POST /recovery-sheet": node.RecoverySheet{Text: testSheet(t), Folders: []string{"docs"}, Nodes: []string{"vps"}},
		"GET /status":          node.Status{Problems: []node.Problem{{Level: "warning", Kind: "no-recovery-sheet", Folder: "docs", Action: "recovery-sheet"}}},
	})
	out, _, err := d.run("recovery-sheet")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := vault.DecodeSheet(out + "moi@portable ~> "); err != nil {
		t.Errorf("the output of the command does not read back: %v\n%s", err, out)
	}
	const lost = "illisible pour toujours"
	if !strings.Contains(out, lost) {
		t.Errorf("the sheet does not say what is lost without it:\n%s", out)
	}
	if out, _, err = d.run("status"); err != nil || !strings.Contains(out, lost) {
		t.Errorf("the warning does not say what is lost without a sheet (%v):\n%s", err, out)
	}
}

// TestSheetSavedInAnotherEncoding: the accents of the text around the sheet
// must not refuse it to somebody who lost all their devices.
func TestSheetSavedInAnotherEncoding(t *testing.T) {
	d := newFakeDaemon(t, map[string]any{
		"POST /recovery-sheet": node.RecoverySheet{Text: testSheet(t), Folders: []string{"docs"}, Nodes: []string{"vps"}},
		"POST /restore":        node.RestoreResult{},
	})
	printed, _, err := d.run("recovery-sheet")
	if err != nil {
		t.Fatal(err)
	}
	var latin1 []byte
	for _, r := range printed + "\nRangée à la cave" {
		latin1 = append(latin1, byte(r))
	}
	if utf8.Valid(latin1) {
		t.Fatal("no accent in the text: nothing is tested")
	}
	file := filepath.Join(t.TempDir(), "fiche.txt")
	os.WriteFile(file, latin1, 0o600)
	_, calls, err := d.run("restore", file, "/srv/restored")
	if err != nil || len(calls) != 1 {
		t.Fatalf("requests %q, %v", calls, err)
	}
	var req api.RestoreRequest
	if err := json.Unmarshal([]byte(strings.TrimPrefix(calls[0], "POST /restore ")), &req); err != nil {
		t.Fatal(err)
	}
	if _, err := vault.DecodeSheet(req.Sheet); err != nil {
		t.Errorf("the daemon receives a sheet it cannot read: %v", err)
	}
}

// testSheet is the text of a valid recovery sheet.
func testSheet(t *testing.T) string {
	t.Helper()
	secret, err := vault.NewSecret()
	if err != nil {
		t.Fatal(err)
	}
	s, err := vault.EncodeSheet(&pb.RecoverySheet{Secret: secret, CreatedNs: 1})
	if err != nil {
		t.Fatal(err)
	}
	return s
}
