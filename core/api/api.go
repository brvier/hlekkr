// Package api is the local HTTP + JSON API (SPEC.md §11), served on a Unix
// socket by the daemon and called in-process by the mobile binding.
package api

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"hlekkr/core/brand"
	"hlekkr/core/config"
	"hlekkr/core/identity"
	"hlekkr/core/node"
	"hlekkr/core/pairing"
	"hlekkr/internal/securefs"
)

// Error is the body of every failed request.
type Error struct {
	Error string `json:"error"`
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	// A list without elements is written [], never null: clients go through
	// it without asking first.
	b, err := jsonv2.Marshal(v, json.DefaultOptionsV1(), jsonv2.FormatNilSliceAsNull(false), jsonv2.FormatNilMapAsNull(false))
	// Encoded before the code is sent: a value that has no JSON form, such
	// as a date after the year 9999, must not pass for a success.
	if err != nil {
		status = http.StatusInternalServerError
		b, _ = json.Marshal(Error{Error: "encode the answer: " + err.Error()})
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	w.Write(append(b, '\n'))
}

func writeErr(w http.ResponseWriter, err error) {
	status := http.StatusBadRequest
	switch {
	case errors.Is(err, node.ErrNotFound):
		status = http.StatusNotFound
	case errors.Is(err, node.ErrInternal):
		status = http.StatusInternalServerError
	case errors.Is(err, node.ErrNotReady):
		status = http.StatusServiceUnavailable
	}
	writeJSON(w, status, Error{Error: err.Error()})
}

func decode(r *http.Request, v any) error {
	b, err := io.ReadAll(http.MaxBytesReader(nil, r.Body, 1<<20))
	if err == nil && !utf8.Valid(b) {
		// The decoder would replace what is not UTF-8: a folder would be
		// created under another name than the one asked for.
		err = errors.New("not UTF-8")
	}
	if err == nil {
		dec := json.NewDecoder(bytes.NewReader(b))
		dec.DisallowUnknownFields()
		err = dec.Decode(v)
	}
	if err != nil {
		return fmt.Errorf("invalid request body: %w", err)
	}
	return nil
}

// checkPath refuses a directory that would be created under a damaged name:
// U+FFFD is what programs put in the place of bytes that are not UTF-8, and the
// directory that was meant is another one, next to it.
func checkPath(path string) error {
	if !strings.ContainsRune(path, utf8.RuneError) {
		return nil
	}
	p, err := config.ExpandPath(path)
	if err == nil {
		_, err = os.Stat(p)
	}
	if err != nil {
		return fmt.Errorf("a name in this path is not valid UTF-8, rename the directory first: %w", err)
	}
	return nil
}

// decodeOptional is decode for a request whose body may be absent.
func decodeOptional(r *http.Request, v any) error {
	if err := decode(r, v); err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	return nil
}

func ok(w http.ResponseWriter) { writeJSON(w, http.StatusOK, map[string]bool{"ok": true}) }

// FolderRequest is the body of POST /folders.
type FolderRequest struct {
	ID      string   `json:"id"`
	Label   string   `json:"label,omitempty"`
	Path    string   `json:"path"`
	Type    string   `json:"type,omitempty"`
	Devices []string `json:"devices,omitempty"`
	Ignore  []string `json:"ignore,omitempty"`
	Network string   `json:"network,omitempty"`
	// MobileMaxFileSize: files larger than this wait for an unmetered
	// network (0: no limit).
	MobileMaxFileSize int64 `json:"mobileMaxFileSize,omitempty"`
}

// ConfirmRequest is the optional body of POST /folders/{id}/confirm-deletions.
type ConfirmRequest struct {
	// Count is the number of deletions the user was shown: the confirmation
	// is refused if more wait now. Absent or 0: not checked.
	Count int `json:"count,omitempty"`
}

// NetworkRequest is the body of POST /network (the current network, sent
// by a phone) and of POST /folders/{id}/network (a folder's policy).
type NetworkRequest struct {
	Network   string   `json:"network"`
	Addresses []string `json:"addresses,omitempty"`
	// MobileMaxFileSize, for a folder: files larger than this wait for an
	// unmetered network (0: no limit); absent: unchanged.
	MobileMaxFileSize *int64 `json:"mobileMaxFileSize,omitempty"`
}

// MobileDataRequest is the body of POST /mobile-data.
type MobileDataRequest struct {
	Cap int64 `json:"cap"`
}

// FoundRequest is the body of POST /discovered: a device found by the
// host's own local discovery (Android).
type FoundRequest struct {
	Device string `json:"device"`
	Host   string `json:"host"`
	Port   int    `json:"port"`
}

// DeviceRequest is the body of POST /devices.
type DeviceRequest struct {
	ID        string   `json:"id"`
	Name      string   `json:"name,omitempty"`
	Addresses []string `json:"addresses,omitempty"`
	Trust     string   `json:"trust,omitempty"`
}

// PairingRequest is the body of POST /pairing.
type PairingRequest struct {
	// Kind is "pair" (default: this device is a member and shows a code)
	// or "join" (this device is new and waits to be adopted).
	Kind    string   `json:"kind,omitempty"`
	Trust   string   `json:"trust,omitempty"`
	Folders []string `json:"folders,omitempty"`
}

// PairingUseRequest is the body of POST /pairing/use and /pairing/adopt.
type PairingUseRequest struct {
	Payload string `json:"payload"`
	// Trust and Folders apply when adopting a new device ("join" payload).
	Trust   string   `json:"trust,omitempty"`
	Folders []string `json:"folders,omitempty"`
}

// ResolveRequest is the body of POST /conflicts/resolve.
type ResolveRequest struct {
	Folder string `json:"folder"`
	Name   string `json:"name"`
	// Keep is "original", "conflict" or "both".
	Keep string `json:"keep"`
}

// DismissRequest is the body of POST /problems/dismiss. Source is the
// device whose notices these are, when not this one (problems it reported).
type DismissRequest struct {
	Kind   string `json:"kind"`
	Folder string `json:"folder,omitempty"`
	Device string `json:"device,omitempty"`
	Source string `json:"source,omitempty"`
}

// ShareRequest is the body of POST /folders/{id}/devices.
type ShareRequest struct {
	Device string `json:"device"`
}

// RestoreRequest is the body of POST /restore: the text of a recovery sheet
// and the directory that receives one subdirectory per folder.
type RestoreRequest struct {
	Sheet string `json:"sheet"`
	Dir   string `json:"dir"`
}

// Handler serves the API for a node.
func Handler(n *node.Node) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		writeErr(w, fmt.Errorf("%w: no request %s %s", node.ErrNotFound, r.Method, r.URL.Path))
	})
	mux.HandleFunc("GET /status", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, n.Status())
	})
	mux.HandleFunc("GET /folders", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, n.Folders())
	})
	mux.HandleFunc("GET /folders/{id}", func(w http.ResponseWriter, r *http.Request) {
		f, err := n.Folder(r.PathValue("id"))
		if err != nil {
			writeErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, f)
	})
	mux.HandleFunc("POST /folders", func(w http.ResponseWriter, r *http.Request) {
		var req FolderRequest
		err := decode(r, &req)
		if err == nil {
			err = checkPath(req.Path)
		}
		if err != nil {
			writeErr(w, err)
			return
		}
		if err := n.AddFolder(config.Folder{ID: req.ID, Label: req.Label, Path: req.Path, Type: req.Type,
			Devices: req.Devices, Ignore: req.Ignore, Network: req.Network, MobileMaxFileSize: req.MobileMaxFileSize}); err != nil {
			writeErr(w, err)
			return
		}
		ok(w)
	})
	mux.HandleFunc("DELETE /folders/{id}", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		if err := n.RemoveFolder(id); err != nil {
			writeErr(w, err)
			return
		}
		// An untrusted node sets aside a vault that is removed.
		if slices.Contains(n.Config().IgnoredIDs(), id) {
			writeJSON(w, http.StatusOK, map[string]bool{"ok": true, "ignored": true})
			return
		}
		ok(w)
	})
	mux.HandleFunc("POST /offered/{id}/ignore", func(w http.ResponseWriter, r *http.Request) {
		if err := n.IgnoreOffer(r.PathValue("id")); err != nil {
			writeErr(w, err)
			return
		}
		ok(w)
	})
	mux.HandleFunc("POST /folders/{id}/rescan", func(w http.ResponseWriter, r *http.Request) {
		if err := n.Rescan(r.PathValue("id")); err != nil {
			writeErr(w, err)
			return
		}
		ok(w)
	})
	mux.HandleFunc("POST /folders/{id}/confirm-deletions", func(w http.ResponseWriter, r *http.Request) {
		var req ConfirmRequest
		if err := decodeOptional(r, &req); err != nil {
			writeErr(w, err)
			return
		}
		if err := n.ConfirmDeletions(r.PathValue("id"), req.Count); err != nil {
			writeErr(w, err)
			return
		}
		ok(w)
	})
	mux.HandleFunc("POST /folders/{id}/pause", func(w http.ResponseWriter, r *http.Request) {
		if err := n.SetPaused(r.PathValue("id"), true); err != nil {
			writeErr(w, err)
			return
		}
		ok(w)
	})
	mux.HandleFunc("POST /folders/{id}/resume", func(w http.ResponseWriter, r *http.Request) {
		if err := n.SetPaused(r.PathValue("id"), false); err != nil {
			writeErr(w, err)
			return
		}
		ok(w)
	})
	mux.HandleFunc("POST /folders/{id}/rotate-key", func(w http.ResponseWriter, r *http.Request) {
		gen, err := n.RotateKey(r.PathValue("id"))
		if err != nil {
			writeErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]uint32{"generation": gen})
	})
	mux.HandleFunc("POST /folders/{id}/devices", func(w http.ResponseWriter, r *http.Request) {
		var req ShareRequest
		if err := decode(r, &req); err != nil {
			writeErr(w, err)
			return
		}
		id, err := identity.ParseDeviceID(req.Device)
		if err == nil {
			err = n.ShareFolder(r.PathValue("id"), id)
		}
		if err != nil {
			writeErr(w, err)
			return
		}
		ok(w)
	})
	mux.HandleFunc("DELETE /folders/{id}/devices/{device}", func(w http.ResponseWriter, r *http.Request) {
		id, err := identity.ParseDeviceID(r.PathValue("device"))
		if err == nil {
			err = n.UnshareFolder(r.PathValue("id"), id)
		}
		if err != nil {
			writeErr(w, err)
			return
		}
		ok(w)
	})
	mux.HandleFunc("GET /folders/{id}/files", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		limit, _ := strconv.Atoi(q.Get("limit"))
		page, err := n.ListFiles(r.PathValue("id"), node.FilesQuery{After: q.Get("after"), Limit: limit, Sort: q.Get("sort"), Only: q.Get("only")})
		if err != nil {
			writeErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, page)
	})
	mux.HandleFunc("GET /folders/{id}/backup", func(w http.ResponseWriter, r *http.Request) {
		sum, err := n.FolderBackup(r.PathValue("id"))
		if err != nil {
			writeErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, sum)
	})
	mux.HandleFunc("POST /folders/{id}/network", func(w http.ResponseWriter, r *http.Request) {
		var req NetworkRequest
		if err := decode(r, &req); err != nil {
			writeErr(w, err)
			return
		}
		if req.Network == "" && req.MobileMaxFileSize == nil {
			req.Network = config.NetworkAny
		}
		if err := n.SetFolderNetwork(r.PathValue("id"), req.Network, req.MobileMaxFileSize); err != nil {
			writeErr(w, err)
			return
		}
		ok(w)
	})
	mux.HandleFunc("POST /mobile-data", func(w http.ResponseWriter, r *http.Request) {
		var req MobileDataRequest
		if err := decode(r, &req); err != nil {
			writeErr(w, err)
			return
		}
		if err := n.SetMobileDataCap(req.Cap); err != nil {
			writeErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, n.MobileData())
	})
	mux.HandleFunc("GET /folders/{id}/conflicts", func(w http.ResponseWriter, r *http.Request) {
		list, err := n.Conflicts(r.PathValue("id"))
		if err != nil {
			writeErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, list)
	})
	mux.HandleFunc("POST /network", func(w http.ResponseWriter, r *http.Request) {
		var req NetworkRequest
		if err := decode(r, &req); err != nil {
			writeErr(w, err)
			return
		}
		if err := n.SetNetwork(req.Network, req.Addresses); err != nil {
			writeErr(w, err)
			return
		}
		ok(w)
	})
	mux.HandleFunc("POST /discovered", func(w http.ResponseWriter, r *http.Request) {
		var req FoundRequest
		if err := decode(r, &req); err != nil {
			writeErr(w, err)
			return
		}
		if err := n.DeviceFound(req.Device, req.Host, req.Port); err != nil {
			writeErr(w, err)
			return
		}
		ok(w)
	})
	mux.HandleFunc("GET /exchanged", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, n.Exchanged())
	})
	mux.HandleFunc("POST /recovery-sheet", func(w http.ResponseWriter, r *http.Request) {
		sheet, err := n.CreateRecoverySheet()
		if err != nil {
			writeErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, sheet)
	})
	mux.HandleFunc("POST /restore", func(w http.ResponseWriter, r *http.Request) {
		var req RestoreRequest
		if err := decode(r, &req); err != nil {
			writeErr(w, err)
			return
		}
		res, err := n.Restore(req.Sheet, req.Dir)
		if err != nil {
			writeErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, res)
	})
	mux.HandleFunc("POST /conflicts/resolve", func(w http.ResponseWriter, r *http.Request) {
		var req ResolveRequest
		if err := decode(r, &req); err != nil {
			writeErr(w, err)
			return
		}
		kept, err := n.ResolveConflict(req.Folder, req.Name, req.Keep)
		if errors.Is(err, fs.ErrNotExist) {
			err = fmt.Errorf("%w: %w", node.ErrNotFound, err)
		}
		if err != nil {
			writeErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"kept": kept})
	})
	mux.HandleFunc("POST /problems/dismiss", func(w http.ResponseWriter, r *http.Request) {
		var req DismissRequest
		if err := decode(r, &req); err != nil {
			writeErr(w, err)
			return
		}
		removed, err := n.DismissAt(req.Source, req.Kind, req.Folder, req.Device)
		if err != nil {
			writeErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]int{"removed": removed})
	})
	mux.HandleFunc("POST /pairing", func(w http.ResponseWriter, r *http.Request) {
		var req PairingRequest
		if err := decodeOptional(r, &req); err != nil {
			writeErr(w, err)
			return
		}
		kind := pairing.KindPair
		if req.Kind != "" {
			kind = pairing.Kind(req.Kind)
		}
		offer, err := n.CreatePairing(kind, pairing.Grant{Trust: req.Trust, Folders: req.Folders})
		if err != nil {
			writeErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, offer)
	})
	mux.HandleFunc("DELETE /pairing", func(w http.ResponseWriter, r *http.Request) {
		n.CancelPairing()
		ok(w)
	})
	use := func(onlyJoin bool) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			var req PairingUseRequest
			if err := decode(r, &req); err != nil {
				writeErr(w, err)
				return
			}
			if onlyJoin {
				if p, err := pairing.Parse(req.Payload); err == nil && p.Kind != pairing.KindJoin {
					writeErr(w, fmt.Errorf("adopt expects a %s://%s payload", brand.URLScheme, pairing.KindJoin))
					return
				}
			}
			ctx, cancel := context.WithTimeout(r.Context(), time.Minute)
			defer cancel()
			res, err := n.UsePairing(ctx, req.Payload, pairing.Grant{Trust: req.Trust, Folders: req.Folders})
			if err != nil {
				writeErr(w, err)
				return
			}
			writeJSON(w, http.StatusOK, res)
		}
	}
	mux.HandleFunc("POST /pairing/use", use(false))
	mux.HandleFunc("POST /pairing/adopt", use(true))
	mux.HandleFunc("GET /devices", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, n.Devices())
	})
	mux.HandleFunc("POST /devices", func(w http.ResponseWriter, r *http.Request) {
		var req DeviceRequest
		if err := decode(r, &req); err != nil {
			writeErr(w, err)
			return
		}
		if err := n.AddPeer(config.Peer{ID: req.ID, Name: req.Name, Addresses: req.Addresses, Trust: req.Trust}); err != nil {
			writeErr(w, err)
			return
		}
		ok(w)
	})
	mux.HandleFunc("DELETE /devices/{id}", func(w http.ResponseWriter, r *http.Request) {
		id, err := identity.ParseDeviceID(r.PathValue("id"))
		if err != nil {
			writeErr(w, err)
			return
		}
		if err := n.RemovePeer(id); err != nil {
			writeErr(w, err)
			return
		}
		ok(w)
	})
	mux.HandleFunc("GET /events", func(w http.ResponseWriter, r *http.Request) {
		since, _ := strconv.ParseInt(r.URL.Query().Get("since"), 10, 64)
		follow := r.URL.Query().Get("follow") != ""
		replay, ch, cancel := n.Events().Subscribe(since)
		defer cancel()
		w.Header().Set("Content-Type", "application/x-ndjson")
		enc := json.NewEncoder(w)
		for _, e := range replay {
			enc.Encode(e)
		}
		if !follow {
			return
		}
		flusher, _ := w.(http.Flusher)
		if flusher != nil {
			flusher.Flush()
		}
		keepalive := time.NewTicker(30 * time.Second)
		defer keepalive.Stop()
		for {
			select {
			case <-r.Context().Done():
				return
			case e, open := <-ch:
				if !open {
					return
				}
				if err := enc.Encode(e); err != nil {
					return
				}
			case <-keepalive.C:
				// An empty line keeps idle connections and readers alive.
				if _, err := w.Write([]byte("\n")); err != nil {
					return
				}
			}
			if flusher != nil {
				flusher.Flush()
			}
		}
	})
	return mux
}

// ---------------------------------------------------------------- server

// ErrInUse: another daemon listens on the socket.
var ErrInUse = errors.New("another daemon is already listening")

// openSocketDir creates and verifies the socket's parent directory. The
// returned descriptor remains useful if the directory is renamed while the
// daemon is starting. The fallback socket location is the user's state
// directory, never a shared temporary directory. Others may list it, as a
// runtime directory often lets them: the socket has its own mode.
func openSocketDir(socket string) (*os.Root, error) {
	return securefs.OpenListedDir(filepath.Dir(socket), true)
}

// listen creates the socket, closed to the other accounts from the moment it has
// a name: in a directory that they can list, the chmod that follows would leave
// them the time to connect.
func listen(ctx context.Context, socket string) (*net.UnixListener, error) {
	lc := net.ListenConfig{Control: securefs.PrivateSocket}
	l, err := lc.Listen(ctx, "unix", socket)
	if err != nil {
		return nil, err
	}
	ln := l.(*net.UnixListener)
	ln.SetUnlinkOnClose(false)
	return ln, nil
}

// Serve listens on a Unix socket (mode 0600) until ctx ends. The directory
// entry's identity is checked after chmod, and cleanup never removes a
// different file that may have replaced its name.
func Serve(ctx context.Context, n *node.Node, socket string) error {
	root, err := openSocketDir(socket)
	if err != nil {
		return err
	}
	defer root.Close()
	name := filepath.Base(socket)
	if err := removeStaleSocket(root, name); err != nil {
		return err
	}
	ln, err := listen(ctx, socket)
	if err != nil {
		return err
	}
	var socketSt os.FileInfo
	defer func() {
		ln.Close()
		if socketSt != nil {
			removeSocketIfSame(root, name, socketSt)
		}
	}()
	// A socket descriptor and its directory entry have different inode
	// identities on Linux. Keep the directory entry's identity instead, and
	// check it again after chmod so cleanup cannot remove a replacement.
	socketSt, err = root.Lstat(name)
	if err != nil {
		return err
	}
	if socketSt.Mode()&os.ModeSymlink != 0 || socketSt.Mode()&os.ModeSocket == 0 {
		return fmt.Errorf("%s is not a socket", socket)
	}
	if err := securefs.ChmodNoFollow(root, name, 0o600); err != nil {
		return err
	}
	afterChmod, err := root.Lstat(name)
	if err != nil {
		return err
	}
	if afterChmod.Mode()&os.ModeSymlink != 0 || afterChmod.Mode()&os.ModeSocket == 0 || !os.SameFile(socketSt, afterChmod) {
		return fmt.Errorf("%s changed while the socket was created", socket)
	}
	socketSt = afterChmod
	if runtime.GOOS != "windows" && socketSt.Mode().Perm() != 0o600 {
		return fmt.Errorf("%s is not a private socket", socket)
	}
	if err := securefs.CheckOwner(socketSt); err != nil {
		return fmt.Errorf("%s: %w", socket, err)
	}
	srv := &http.Server{Handler: Handler(n), ReadHeaderTimeout: 10 * time.Second}
	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-ctx.Done():
			sctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			srv.Shutdown(sctx)
		case <-done:
		}
	}()
	err = srv.Serve(ln)
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

// removeStaleSocket removes a leftover socket file nobody listens on, and
// refuses to start a second daemon (ErrInUse).
func removeStaleSocket(root *os.Root, name string) error {
	st, err := root.Lstat(name)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if st.Mode()&os.ModeSymlink != 0 || st.Mode()&os.ModeSocket == 0 {
		return fmt.Errorf("%s exists and is not a socket", name)
	}
	if err := securefs.CheckOwner(st); err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	path := filepath.Join(root.Name(), name)
	c, err := net.DialTimeout("unix", path, time.Second)
	if err == nil {
		c.Close()
		return fmt.Errorf("%w on %s", ErrInUse, path)
	}
	// Only a refused connection proves that nobody is listening. A timeout or
	// another error must not turn into deletion of a potentially live socket.
	if !errors.Is(err, syscall.ECONNREFUSED) {
		return fmt.Errorf("cannot probe socket %s: %w", path, err)
	}
	// Do not unlink a name that changed while the probe was in progress.
	now, err := root.Lstat(name)
	if err != nil {
		return err
	}
	if now.Mode()&os.ModeSymlink != 0 || now.Mode()&os.ModeSocket == 0 || !os.SameFile(st, now) {
		return fmt.Errorf("%s changed while it was checked", name)
	}
	if err := securefs.CheckOwner(now); err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	return root.Remove(name)
}

// removeSocketIfSame removes name only while it still denotes the socket
// identified by st. A replaced socket or a symlink is left untouched.
func removeSocketIfSame(root *os.Root, name string, st os.FileInfo) {
	pathSt, err := root.Lstat(name)
	if err != nil || pathSt.Mode()&os.ModeSymlink != 0 || pathSt.Mode()&os.ModeSocket == 0 {
		return
	}
	if os.SameFile(st, pathSt) {
		root.Remove(name)
	}
}

// ---------------------------------------------------------------- client

// Client calls the API over its Unix socket.
type Client struct {
	Socket string
	http   *http.Client
}

// NewClient returns a client for the socket.
func NewClient(socket string) *Client {
	tr := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "unix", socket)
	}}
	return &Client{Socket: socket, http: &http.Client{Transport: tr,
		// The API redirects nothing. A redirection followed would turn a
		// POST into a GET, and what was asked into a success.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
}

// Path is the path of a request, from its elements: an identifier typed by
// the user stays one element whatever it holds, and never names another
// request.
func Path(elems ...string) string {
	path := ""
	for _, e := range elems {
		e = url.PathEscape(e)
		if strings.Trim(e, ".") == "" {
			// "." and ".." would be cleaned out of the path.
			e = strings.ReplaceAll(e, ".", "%2E")
		}
		path += "/" + e
	}
	return path
}

// Do performs a request. body and out may be nil.
func (c *Client) Do(ctx context.Context, method, path string, body, out any) error {
	resp, err := c.request(ctx, method, path, body)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if out != nil {
		return json.NewDecoder(resp.Body).Decode(out)
	}
	return nil
}

func (c *Client) request(ctx context.Context, method, path string, body any) (*http.Response, error) {
	var rd io.Reader
	if body != nil {
		// JSON only carries UTF-8. Another text, such as the name an old
		// system gave to a directory, would reach the daemon altered: it
		// would create and synchronize that other name.
		if !utf8.ValidString(fmt.Sprint(body)) {
			return nil, errors.New("a name in this request is not valid UTF-8")
		}
		b, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://local"+path, rd)
	if err != nil {
		return nil, err
	}
	if rd != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if errors.Is(err, context.DeadlineExceeded) {
		return nil, fmt.Errorf("the daemon on %s did not answer in time: %w", c.Socket, err)
	}
	if err != nil {
		return nil, fmt.Errorf("daemon not reachable on %s: %w", c.Socket, err)
	}
	if resp.StatusCode >= 300 {
		defer resp.Body.Close()
		var e Error
		if json.NewDecoder(resp.Body).Decode(&e) == nil && e.Error != "" {
			return nil, errors.New(e.Error)
		}
		return nil, fmt.Errorf("HTTP %s", resp.Status)
	}
	return resp, nil
}

// Events streams events to fn until ctx ends or fn returns false.
func (c *Client) Events(ctx context.Context, since int64, follow bool, fn func(raw []byte, e node.Event) bool) error {
	path := "/events?since=" + strconv.FormatInt(since, 10)
	if follow {
		path += "&follow=1"
	}
	resp, err := c.request(ctx, "GET", path, nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		line := sc.Bytes()
		if len(line) == 0 {
			continue
		}
		var e node.Event
		if err := json.Unmarshal(line, &e); err != nil {
			continue
		}
		if !fn(line, e) {
			return nil
		}
	}
	if ctx.Err() != nil {
		return nil
	}
	return sc.Err()
}
