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

// logBook keeps what is logged, for a test to read while the device runs.
type logBook struct {
	mu   sync.Mutex
	text strings.Builder
}

func (l *logBook) Write(b []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.text.Write(b)
}

// take returns what was logged since the last call.
func (l *logBook) take() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	defer l.text.Reset()
	return l.text.String()
}

// startUnconfigured starts a device again whose configuration is lost. It keeps
// to this machine: by default it would listen to the network, and look for the
// devices around.
func startUnconfigured(t *testing.T, a *tnode) *tnode {
	t.Helper()
	a.Stop()
	n, err := New(a.opts)
	must(t, err)
	off := false
	n.cfg.Device.Listen, n.cfg.Device.LocalDiscovery = []string{"127.0.0.1:0"}, &off
	must(t, n.Start(context.Background()))
	t.Cleanup(n.Stop)
	return &tnode{Node: n, dir: a.dir, folder: a.folder}
}

// configMissing returns the message about the configuration, "" if there is none.
func configMissing(n *tnode) string {
	for _, p := range n.Status().Problems {
		if p.Kind == "config-missing" {
			if p.Level != StateError || p.Action != "" {
				return "" // nothing syncs any more, and no button brings the file back
			}
			return p.Message
		}
	}
	return ""
}

// TestLostConfiguration: a device that lost its configuration has no folder
// and no device left, so nothing is late: it must not say that all is well.
// Nothing takes the place of the file, and once it is back all goes on.
func TestLostConfiguration(t *testing.T) {
	a, b := newTestNode(t, "alpha"), newTestNode(t, "beta")
	must(t, a.AddFolder(config.Folder{ID: "docs", Path: a.folder}))
	join, err := b.CreatePairing(pairing.KindJoin, pairing.Grant{})
	must(t, err)
	_, err = a.UsePairing(context.Background(), join.Payload, pairing.Grant{Trust: "trusted", Folders: []string{"docs"}})
	must(t, err)
	a.Stop()
	file := a.paths.ConfigFile
	whole := readFile(file)
	log := &logBook{}
	a.opts.Log = slog.New(slog.NewTextHandler(log, nil))

	for _, c := range []struct {
		name string
		lose func() error
	}{
		{"missing", func() error { return os.Remove(file) }},
		{"empty", func() error { return os.WriteFile(file, nil, 0o600) }},
		{"blank", func() error { return os.WriteFile(file, []byte(" \n\t\r\n"), 0o600) }},
		{"missing, with the state", func() error { os.Remove(file); return os.Remove(a.statePath()) }},
	} {
		t.Run(c.name, func(t *testing.T) {
			must(t, c.lose())
			left := readFile(file)
			log.take()
			a = startUnconfigured(t, a)
			for _, want := range []string{file, "beta", "docs"} {
				if msg := configMissing(a); !strings.Contains(msg, want) {
					t.Errorf("%q is not in the problem: %q", want, msg)
				}
			}
			if st := a.Status(); st.State != StateError {
				t.Errorf("state %q", st.State)
			}
			if said := log.take(); !strings.Contains(said, "level=ERROR") || !strings.Contains(said, file) {
				t.Errorf("not in the log:\n%s", said)
			}
			if err := a.SetMobileDataCap(1 << 30); err == nil {
				t.Error("a setting was saved: at the next start, the file is no longer missing")
			}
			if now := readFile(file); now != left || !exists(a.dbPath("docs")) {
				t.Errorf("the file is now %q, index still there: %v", now, exists(a.dbPath("docs")))
			}
			must(t, os.WriteFile(file, []byte(whole), 0o600))
			a = startAgain(t, a)
			if msg := configMissing(a); msg != "" {
				t.Errorf("the file is back: %q", msg)
			}
			if _, err := a.Folder("docs"); err != nil || !a.model.IsKnown(b.ID()) {
				t.Errorf("folder: %v, device known: %v", err, a.model.IsKnown(b.ID()))
			}
		})
	}
}

// TestLostConfigurationNamesTheNodes: the device that is to be declared again
// as an untrusted node is told apart from the others.
func TestLostConfigurationNamesTheNodes(t *testing.T) {
	a, b := newTestNode(t, "alpha"), newTestNode(t, "beta")
	join, err := b.CreatePairing(pairing.KindJoin, pairing.Grant{})
	must(t, err)
	_, err = a.UsePairing(context.Background(), join.Payload, pairing.Grant{Trust: "untrusted"})
	must(t, err)
	a.Stop()
	must(t, os.Remove(a.paths.ConfigFile))
	a = startUnconfigured(t, a)
	if msg := configMissing(a); !strings.Contains(msg, "beta (untrusted)") {
		t.Errorf("problem: %q", msg)
	}
}

// TestConfigurationMadeAgain: without the file, the folders and the devices
// are declared again. From the first one on, what the device does is what it
// was told to do.
func TestConfigurationMadeAgain(t *testing.T) {
	a := newTestNode(t, "alpha")
	must(t, a.AddFolder(config.Folder{ID: "docs", Path: a.folder}))
	a.Stop()
	must(t, os.Remove(a.paths.ConfigFile))
	a = startUnconfigured(t, a)
	if configMissing(a) == "" {
		t.Fatalf("problems %v", problemKinds(a))
	}
	must(t, a.AddFolder(config.Folder{ID: "docs", Path: a.folder}))
	must(t, a.SetMobileDataCap(1<<30))
	must(t, a.RemoveFolder("docs"))
	for range 2 {
		if kinds := problemKinds(a); len(kinds) != 0 {
			t.Fatalf("problems %v", kinds)
		}
		a = startAgain(t, a)
	}
}

// TestNeverConfigured: a device that has only an identity is not accused of
// having lost anything, nor one whose user removed everything.
func TestNeverConfigured(t *testing.T) {
	a := newTestNode(t, "alpha")
	a.Stop()
	must(t, os.Remove(a.paths.ConfigFile))
	a = startUnconfigured(t, a)
	if kinds := problemKinds(a); len(kinds) != 0 {
		t.Errorf("never had anything: %v", kinds)
	}
	must(t, a.SetMobileDataCap(1<<30))

	b, c := newTestNode(t, "beta"), newTestNode(t, "gamma")
	link(t, b, c)
	must(t, b.RemoveFolder("f"))
	must(t, b.RemovePeer(c.ID()))
	b = startAgain(t, b)
	if configMissing(b) != "" {
		t.Errorf("everything was removed: %v", problemKinds(b))
	}
}

// TestRestorationOutlivesALostConfiguration: with no device in the
// configuration, a restoration would seem to wait for nodes that were removed,
// and a node to have no use for what it knows of a restored device.
func TestRestorationOutlivesALostConfiguration(t *testing.T) {
	a, node := newBackup(t, config.Folder{ID: "docs"}, config.Folder{ID: "photos"})
	text := printSheet(t, a, node)
	d := newTestNode(t, "new")
	restored, err := d.Restore(text, filepath.Join(d.dir, "restore"))
	must(t, err)
	restoredFile(t, restored, "docs")
	waitFor(t, "the restoration settled", 20*time.Second, func() bool { return !hasProblem(d, "restore-pending") })
	node.Stop()

	// Another device waits for the node, which is away.
	late := newTestNode(t, "late")
	_, err = late.Restore(text, filepath.Join(late.dir, "restore"))
	must(t, err)
	for _, n := range []**tnode{&late, &node} {
		(*n).Stop()
		whole := readFile((*n).paths.ConfigFile)
		must(t, os.Remove((*n).paths.ConfigFile))
		*n = startUnconfigured(t, *n)
		(*n).Stop()
		must(t, os.WriteFile((*n).paths.ConfigFile, []byte(whole), 0o600))
		*n = startAgain(t, *n)
	}
	if !hasProblem(late, "restore-pending") {
		t.Error("the node is no longer waited for: its files would not come, and nothing says so")
	}
	if keys, _ := node.restoredKeys(d.ID()); len(keys) == 0 {
		t.Error("the node wants the sheet again")
	}
}
