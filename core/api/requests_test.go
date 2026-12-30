package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"hlekkr/core/config"
	"hlekkr/core/node"
)

// newNode starts a node on loopback with these folders.
func newNode(t *testing.T, folders ...config.Folder) *node.Node {
	t.Helper()
	dir := t.TempDir()
	paths := config.Paths{ConfigFile: filepath.Join(dir, "config.toml"), StateDir: filepath.Join(dir, "state")}
	off := false
	cfg := &config.Config{Device: config.Device{Name: "alpha", Listen: []string{"127.0.0.1:0"}, LocalDiscovery: &off}, Folders: folders}
	if err := cfg.Save(paths.ConfigFile); err != nil {
		t.Fatal(err)
	}
	n, err := node.New(node.Options{Paths: paths, Log: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	if err := n.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(n.Stop)
	return n
}

// ask makes a request and returns the status code and the body, which is
// JSON whatever happens.
func ask(t *testing.T, h http.Handler, method, path, body string) (int, string) {
	t.Helper()
	var rd io.Reader
	if body != "" {
		rd = strings.NewReader(body)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(method, "http://local"+path, rd))
	got := strings.TrimSpace(w.Body.String())
	if !json.Valid([]byte(got)) || w.Header().Get("Content-Type") != "application/json" {
		t.Errorf("%s %s: %d, %s, %q; want JSON", method, path, w.Code, w.Header().Get("Content-Type"), got)
	}
	return w.Code, got
}

// TestRefusedRequestChangesNothing: a request with one invalid value is not
// applied in part.
func TestRefusedRequestChangesNothing(t *testing.T) {
	n := newNode(t, config.Folder{ID: "f", Path: filepath.Join(t.TempDir(), "f")})
	h := Handler(n)
	policy := func() string {
		f, err := n.Folder("f")
		if err != nil {
			t.Fatal(err)
		}
		return fmt.Sprintf("%s %d", f.Network, f.MobileMaxFileSize)
	}
	for _, tc := range []struct {
		body string
		code int
		want string
	}{
		{`{"network":"wifi-only","mobileMaxFileSize":-1}`, 400, "any 0"},
		{`{"network":"pigeon","mobileMaxFileSize":5}`, 400, "any 0"},
		{`{"network":"wifi-only","mobileMaxFileSize":5}`, 200, "wifi-only 5"},
		{`{"mobileMaxFileSize":7}`, 200, "wifi-only 7"}, // the policy stays
		{`{"network":"any"}`, 200, "any 7"},             // the size stays
		{`{"network":"wifi-only"}`, 200, "wifi-only 7"},
		{`{}`, 200, "any 7"}, // "any" is the default
		{`{"mobileMaxFileSize":0}`, 200, "any 0"},
	} {
		if code, body := ask(t, h, "POST", "/folders/f/network", tc.body); code != tc.code || policy() != tc.want {
			t.Errorf("%s: %d %s, now %q; want %d, %q", tc.body, code, body, policy(), tc.code, tc.want)
		}
	}
	if code, _ := ask(t, h, "POST", "/folders/none/network", `{"network":"any"}`); code != 404 {
		t.Errorf("unknown folder: %d", code)
	}
}

// TestErrorAnswers: every failure is JSON with a code that says whose fault
// it is.
func TestErrorAnswers(t *testing.T) {
	n := newNode(t, config.Folder{ID: "f", Path: filepath.Join(t.TempDir(), "f")})
	h := Handler(n)
	for _, tc := range []struct {
		method, path, body string
		code               int
	}{
		{"GET", "/folders/none", "", 404},
		{"GET", "/nothing", "", 404},
		{"PUT", "/status", "", 404},
		{"POST", "/folders/f", "", 404},
		{"POST", "/conflicts/resolve", `{"folder":"f","name":"a.conflict-ABCDEFG-20261206-120000.txt","keep":"both"}`, 404},
		{"POST", "/conflicts/resolve", `{"folder":"f","name":"a.txt","keep":"both"}`, 400},
		{"POST", "/folders", `{"id":"g","path":`, 400},
		{"POST", "/folders", "", 400},
		{"POST", "/folders", `{"id":"g","road":"/srv/g"}`, 400},
		// Decoded as it is, this name would become another one.
		{"POST", "/folders", "{\"id\":\"g\",\"path\":\"" + filepath.Join(t.TempDir(), "caf\xe9") + "\"}", 400},
		{"POST", "/pairing", `{"kind":"marry"}`, 400},
	} {
		code, body := ask(t, h, tc.method, tc.path, tc.body)
		var e Error
		if json.Unmarshal([]byte(body), &e); code != tc.code || e.Error == "" {
			t.Errorf("%s %s %q: %d %s, want %d and a message", tc.method, tc.path, tc.body, code, body, tc.code)
		}
	}
	if fs := n.Folders(); len(fs) != 1 {
		t.Errorf("a refused request added a folder: %+v", fs)
	}
	// What the device itself fails to do is not the fault of the request.
	w := httptest.NewRecorder()
	if writeErr(w, fmt.Errorf("save the configuration: %w", node.ErrInternal)); w.Code != 500 {
		t.Errorf("internal error: code %d", w.Code)
	}
	// Nor is an answer that has no JSON form a success.
	w = httptest.NewRecorder()
	writeJSON(w, http.StatusOK, node.Problem{Since: time.Date(10001, 1, 1, 0, 0, 0, 0, time.UTC)})
	var e Error
	if err := json.Unmarshal(w.Body.Bytes(), &e); err != nil || w.Code != 500 || e.Error == "" {
		t.Errorf("answer that cannot be encoded: %d %q", w.Code, w.Body)
	}
}

// TestPausedFolderRefusesOrders: a paused folder does nothing until it is
// resumed, so that "ok" would be a promise nobody keeps.
func TestPausedFolderRefusesOrders(t *testing.T) {
	h := Handler(newNode(t, config.Folder{ID: "f", Path: filepath.Join(t.TempDir(), "f"), Paused: true}))
	for _, order := range []string{"rescan", "confirm-deletions"} {
		if code, body := ask(t, h, "POST", "/folders/f/"+order, ""); code != 400 || !strings.Contains(body, "paused") {
			t.Errorf("%s: %d %s, want a refusal that says the folder is paused", order, code, body)
		}
	}
	for _, order := range []string{"resume", "rescan"} {
		if code, body := ask(t, h, "POST", "/folders/f/"+order, ""); code != 200 {
			t.Errorf("%s: %d %s", order, code, body)
		}
	}
}

// TestListsAreNeverNull: a client goes through the lists of an answer without
// asking first whether there is something in them, or whether the folder could
// be opened.
func TestListsAreNeverNull(t *testing.T) {
	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	other := newNode(t)
	n := newNode(t, config.Folder{ID: "broken", Path: filepath.Join(file, "f")}, config.Folder{ID: "f", Path: filepath.Join(t.TempDir(), "f")})
	if err := n.AddPeer(config.Peer{ID: other.ID().String()}); err != nil {
		t.Fatal(err)
	}
	h := Handler(n)
	for path, lists := range map[string][]string{
		"/status":              {"problems", "offered", "ignored", "listen"},
		"/folders":             {"devices", "errors", "conflicts", "originalsGone", "nodes"},
		"/folders/f":           {"devices", "errors", "conflicts", "originalsGone", "nodes"},
		"/folders/f/conflicts": nil,
		"/folders/f/files":     {"files"},
		"/devices":             {"addresses"},
	} {
		code, body := ask(t, h, "GET", path, "")
		if code != 200 || strings.Contains(body, "null") {
			t.Errorf("GET %s: %d %s", path, code, body)
		}
		for _, l := range lists {
			if !strings.Contains(body, `"`+l+`":[`) {
				t.Errorf("GET %s: no list %q in %s", path, l, body)
			}
		}
	}
}

// TestPath: whatever an identifier holds, a request goes to the route it was
// written for.
func TestPath(t *testing.T) {
	var got string
	mux := http.NewServeMux()
	mux.HandleFunc("POST /folders/{id}/rescan", func(w http.ResponseWriter, r *http.Request) { got = r.PathValue("id"); ok(w) })
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) { got = "elsewhere: " + r.URL.Path; ok(w) })
	c := onSocket(t, mux)
	for _, id := range []string{"docs", "a b", "a/b", "..", ".", "...", "../../pairing", "a?b=c", "a#b", "%2F", "caf\xe9", "é"} {
		got = ""
		if err := c.Do(t.Context(), "POST", Path("folders", id, "rescan"), nil, nil); err != nil || got != id {
			t.Errorf("identifier %q: the daemon reads %q (%v)", id, got, err)
		}
	}
}

// TestRedirectionIsAnError: followed, it would turn an order into a reading,
// and the failure into a success.
func TestRedirectionIsAnError(t *testing.T) {
	c := onSocket(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "GET" {
			ok(w)
			return
		}
		http.Redirect(w, r, "/elsewhere", http.StatusMovedPermanently)
	}))
	if err := c.Do(t.Context(), "POST", "/folders//rescan", nil, nil); err == nil {
		t.Error("a redirected request passes for done")
	}
}

// TestNameThatIsNotUTF8: JSON would replace the bytes it cannot carry, and
// the daemon create a directory with that other name.
func TestNameThatIsNotUTF8(t *testing.T) {
	asked := false
	c := onSocket(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { asked = true; ok(w) }))
	for _, body := range []any{
		FolderRequest{ID: "f", Path: "/srv/caf\xe9"},
		FolderRequest{ID: "f", Path: "/srv/f", Ignore: []string{"*.o", "caf\xe9"}},
		RestoreRequest{Dir: "/srv/caf\xe9"},
	} {
		if err := c.Do(t.Context(), "POST", "/folders", body, nil); err == nil || asked {
			t.Errorf("%+v was sent (%v)", body, err)
		}
	}
	if err := c.Do(t.Context(), "POST", "/folders", FolderRequest{ID: "f", Path: "/srv/é\ufffd"}, nil); err != nil || !asked {
		t.Errorf("a valid name is refused: %v", err)
	}
}

// TestNameThatLostItsBytes: a file dialog has already replaced the bytes that
// are not UTF-8. The directory it names instead is not created.
func TestNameThatLostItsBytes(t *testing.T) {
	n := newNode(t)
	h := Handler(n)
	path := filepath.Join(t.TempDir(), "caf\ufffd")
	add := `{"id":"f","path":"` + path + `"}`
	code, body := ask(t, h, "POST", "/folders", add)
	if _, err := os.Lstat(path); code != 400 || !strings.Contains(body, "UTF-8") || err == nil || len(n.Folders()) != 0 {
		t.Errorf("%d %s, on the disk: %v; want a refusal and nothing created", code, body, err)
	}
	// A directory that does have this name is the one that was meant.
	if err := os.Mkdir(path, 0o755); err != nil {
		t.Skipf("this filesystem refuses the name: %v", err)
	}
	if code, body := ask(t, h, "POST", "/folders", add); code != 200 {
		t.Errorf("existing directory: %d %s", code, body)
	}
}

// TestSecondDaemonIsRefused: a daemon does not take the socket of another
// one, and says so with an error its caller can tell from the others.
func TestSecondDaemonIsRefused(t *testing.T) {
	c := onSocket(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { ok(w) }))
	if err := Serve(t.Context(), nil, c.Socket); !errors.Is(err, ErrInUse) {
		t.Errorf("second daemon: %v, want ErrInUse", err)
	}
	if err := c.Do(t.Context(), "GET", "/status", nil, nil); err != nil {
		t.Errorf("the first daemon no longer answers: %v", err)
	}
}

// onSocket answers with h on a Unix socket and returns a client for it.
func onSocket(t *testing.T, h http.Handler) *Client {
	t.Helper()
	socket := filepath.Join(shortDir(t), "s")
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: h}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	return NewClient(socket)
}
