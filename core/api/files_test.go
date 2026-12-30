package api

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"hlekkr/core/config"
	"hlekkr/core/node"
)

// serve starts a node of its own, with no discovery and listening on this
// machine only, and returns a function that calls its API.
func serve(t *testing.T) (n *node.Node, get func(path string, out any) (status int)) {
	t.Helper()
	dir := t.TempDir()
	paths := config.Paths{ConfigFile: filepath.Join(dir, "config.toml"), StateDir: filepath.Join(dir, "state")}
	off := false
	cfg := &config.Config{Device: config.Device{Name: "phone", Listen: []string{"127.0.0.1:0"}, LocalDiscovery: &off}}
	if err := cfg.Save(paths.ConfigFile); err != nil {
		t.Fatal(err)
	}
	n, err := node.New(node.Options{Paths: paths, Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatal(err)
	}
	if err := n.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(n.Stop)
	h := Handler(n)
	return n, func(path string, out any) int {
		t.Helper()
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("GET", path, nil))
		if out != nil {
			if err := json.Unmarshal(rec.Body.Bytes(), out); err != nil {
				t.Fatalf("GET %s: %v: %s", path, err, rec.Body)
			}
		}
		return rec.Code
	}
}

// TestFilesRecentFirst: a phone's photos are named by date, the oldest
// first in name order; sorted by "recent", the latest come in the first
// page, and the following pages give each of the others once.
func TestFilesRecentFirst(t *testing.T) {
	n, get := serve(t)
	dir := filepath.Join(t.TempDir(), "Camera")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	const photos = 45
	start := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
	var want []string
	for i := range photos {
		name := fmt.Sprintf("IMG_%04d.jpg", i)
		if err := os.WriteFile(filepath.Join(dir, name), []byte(name), 0o644); err != nil {
			t.Fatal(err)
		}
		taken := start.Add(time.Duration(i) * time.Hour)
		if err := os.Chtimes(filepath.Join(dir, name), taken, taken); err != nil {
			t.Fatal(err)
		}
		want = append(want, name)
	}
	slices.Reverse(want)
	if err := n.AddFolder(config.Folder{ID: "camera", Path: dir}); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(time.Minute); ; time.Sleep(50 * time.Millisecond) {
		var st struct {
			LocalFiles int `json:"localFiles"`
		}
		get("/folders/camera", &st)
		if st.LocalFiles == photos {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d photos indexed", st.LocalFiles)
		}
	}

	var got []string
	for after := ""; ; {
		var page struct {
			Files []struct {
				Name string `json:"name"`
			} `json:"files"`
			Next string `json:"next"`
		}
		if code := get("/folders/camera/files?sort=recent&limit=20&after="+url.QueryEscape(after), &page); code != http.StatusOK {
			t.Fatalf("status %d", code)
		}
		if len(page.Files) > 20 {
			t.Fatalf("%d files in a page of 20", len(page.Files))
		}
		for _, f := range page.Files {
			got = append(got, f.Name)
		}
		if after = page.Next; after == "" || len(got) > photos {
			break
		}
	}
	if !slices.Equal(got, want) {
		t.Fatalf("files by date: %s", strings.Join(got, " "))
	}
}

// TestFilesUnknownOrder: an order or a filter this version does not know is
// refused, not answered with another list.
func TestFilesUnknownOrder(t *testing.T) {
	n, get := serve(t)
	if err := n.AddFolder(config.Folder{ID: "f", Path: filepath.Join(t.TempDir(), "f")}); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{"sort=size", "only=trusted", "sort=recent&after=IMG_0001.jpg"} {
		if code := get("/folders/f/files?"+q, nil); code != http.StatusBadRequest {
			t.Errorf("%s: status %d", q, code)
		}
	}
}
