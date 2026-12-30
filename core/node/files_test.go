package node

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"hlekkr/core/config"
)

// allFiles goes through every page of a query and returns the names.
func allFiles(t *testing.T, n *tnode, q FilesQuery) []string {
	t.Helper()
	names := []string{}
	for {
		page, err := n.ListFiles("f", q)
		if err != nil {
			t.Fatal(err)
		}
		if len(page.Files) > q.Limit {
			t.Fatalf("%d files in a page of %d", len(page.Files), q.Limit)
		}
		for _, f := range page.Files {
			names = append(names, f.Name)
		}
		if q.After = page.Next; q.After == "" {
			return names
		}
	}
}

// TestFilesNowhere: the photos taken while the folder waits for Wi-Fi are
// listed on their own, the latest first, then no more once the hub has
// them (SPEC.md §10).
func TestFilesNowhere(t *testing.T) {
	phone, hub := newTestNode(t, "phone"), newTestNode(t, "hub")
	link(t, phone, hub)
	start := time.Date(2026, 7, 1, 8, 0, 0, 0, time.UTC)
	write := func(name string, minutes int) {
		t.Helper()
		path, at := filepath.Join(phone.folder, name), start.Add(time.Duration(minutes)*time.Minute)
		must(t, os.MkdirAll(filepath.Dir(path), 0o755))
		must(t, os.WriteFile(path, []byte(name), 0o644))
		must(t, os.Chtimes(path, at, at))
	}
	// Names and dates in opposite orders, and some dates shared.
	var sent []string
	for i := range 9 {
		name := fmt.Sprintf("old/%d.jpg", i)
		write(name, -10*(i/3))
		sent = append(sent, name)
	}
	must(t, phone.Rescan("f"))
	waitFor(t, "the first photos on the hub", time.Minute, func() bool {
		s, err := phone.FolderBackup("f")
		return err == nil && s.Files == len(sent) && s.Nowhere == 0
	})
	if got := allFiles(t, phone, FilesQuery{Limit: 4, Sort: "recent", Only: "nowhere"}); len(got) != 0 {
		t.Fatalf("nowhere else, although on the hub: %v", got)
	}

	must(t, phone.SetFolderNetwork("f", config.NetworkWiFiOnly, nil))
	must(t, phone.SetNetwork(NetworkMetered, nil))
	recent := []string{"c.jpg", "b.jpg", "a.jpg"}
	for i, name := range recent {
		write(name, 30-i)
	}
	must(t, phone.Rescan("f"))
	waitFor(t, "the new photos indexed", time.Minute, func() bool {
		s, err := phone.FolderBackup("f")
		return err == nil && s.Nowhere == len(recent)
	})
	for _, limit := range []int{1, 2, 3, 100} {
		if got := allFiles(t, phone, FilesQuery{Limit: limit, Sort: "recent", Only: "nowhere"}); !slices.Equal(got, recent) {
			t.Errorf("nowhere else, %d by page: %v", limit, got)
		}
		if got := allFiles(t, phone, FilesQuery{Limit: limit, Sort: "recent"}); !slices.Equal(got, append(slices.Clone(recent), sent...)) {
			t.Errorf("by date, %d by page: %v", limit, got)
		}
		if got := allFiles(t, phone, FilesQuery{Limit: limit, Only: "nowhere"}); !slices.Equal(got, []string{"a.jpg", "b.jpg", "c.jpg"}) {
			t.Errorf("nowhere else by name, %d by page: %v", limit, got)
		}
	}

	// What the app compares to know that its lists are to be read again
	// (ui/Folders.kt): it moves once the hub has said what it received.
	mark := func() string {
		s, err := phone.Folder("f")
		must(t, err)
		return fmt.Sprint(s.Sequence, s.LastPull, s.Devices)
	}
	var stale string
	must(t, phone.SetNetwork(NetworkUnmetered, nil))
	waitFor(t, "every photo on the hub", time.Minute, func() bool {
		seen := mark()
		if len(allFiles(t, phone, FilesQuery{Limit: 100, Only: "nowhere"})) == 0 {
			return true
		}
		stale = seen
		return false
	})
	waitFor(t, "a new state of the folder", time.Minute, func() bool { return mark() != stale })
}
