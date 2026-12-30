package node

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"hlekkr/core/config"
	"hlekkr/core/pairing"
)

// TestDiskOfTheNodeThatRefuses: a node without a screen is looked at through
// its log and its events. When its disk takes no more blocks, both say why, as
// for any other folder, once and not at every attempt, and that it is over.
func TestDiskOfTheNodeThatRefuses(t *testing.T) {
	var logs journalText
	a := newTestNode(t, "alpha")
	c := newTestNodeWith(t, "vault", func(o *Options) { o.Log = slog.New(slog.NewTextHandler(&logs, nil)) })
	must(t, a.AddFolder(config.Folder{ID: "f", Path: a.folder}))
	must(t, os.WriteFile(filepath.Join(a.folder, "first"), []byte("first"), 0o644))
	must(t, a.Rescan("f"))
	join, err := c.CreatePairing(pairing.KindJoin, pairing.Grant{})
	must(t, err)
	_, err = a.UsePairing(context.Background(), join.Payload, pairing.Grant{Trust: "untrusted", Folders: []string{"f"}})
	must(t, err)
	entries := func(n int) func() bool {
		return func() bool {
			st, err := c.Folder("f")
			return err == nil && st.Vault != nil && st.Vault.Entries == n
		}
	}
	waitFor(t, "the first file", 60*time.Second, entries(1))

	allow := readOnlyDir(t, filepath.Join(c.vaultDir("f"), "tmp"))
	must(t, os.WriteFile(filepath.Join(a.folder, "second"), []byte("second"), 0o644))
	must(t, a.Rescan("f"))
	waitFor(t, "the failure shown", 60*time.Second, func() bool { return folderProblem(c, "f", "folder-error") != nil })
	told := func(kind string) (n int, last string) {
		events, _, cancel := c.Events().Subscribe(0)
		cancel()
		for _, e := range events {
			if e.Type == kind {
				n, last = n+1, e.Message
			}
		}
		return n, last
	}
	waitFor(t, "the event", 10*time.Second, func() bool { n, _ := told("folder-error"); return n == 1 })
	first, err := c.Folder("f")
	must(t, err)
	must(t, c.Rescan("f")) // another attempt, which fails the same way
	waitFor(t, "another attempt", 30*time.Second, func() bool {
		st, err := c.Folder("f")
		return err == nil && st.LastPull.After(first.LastPull)
	})
	if n, msg := told("folder-error"); n != 1 || !strings.Contains(msg, "permission denied") {
		t.Errorf("%d events, the last one: %q", n, msg)
	}
	if n := strings.Count(logs.String(), "folder not synchronized"); n != 1 || !strings.Contains(logs.String(), "permission denied") {
		t.Errorf("%d lines in the log:\n%s", n, logs.String())
	}
	allow()
	must(t, c.Rescan("f"))
	waitFor(t, "the second file", 60*time.Second, entries(2))
	waitFor(t, "the end of the problem", 10*time.Second, func() bool { return folderProblem(c, "f", "folder-error") == nil })
	waitFor(t, "the event of the end", 10*time.Second, func() bool { _, state := told("folder-state"); return state == "idle" })
}

type journalText struct {
	mu sync.Mutex
	strings.Builder
}

func (j *journalText) Write(b []byte) (int, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.Builder.Write(b)
}

func (j *journalText) String() string {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.Builder.String()
}
