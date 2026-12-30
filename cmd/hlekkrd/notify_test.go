package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"hlekkr/core/model"
	"hlekkr/core/node"
)

// desktop stands for notify-send: it takes for an option whatever starts with
// a dash, even after the title, unless "--" comes first; it waits for ever
// when told to with --wait, and keeps one line per notification. While the
// file "stuck" exists, it does not end; while "absent" does, it fails. The end
// of the test ends it.
type desktop struct {
	*notifier
	dir string
}

func newDesktop(t *testing.T) *desktop {
	t.Helper()
	d := &desktop{dir: t.TempDir()}
	script := filepath.Join(d.dir, "notify")
	os.WriteFile(script, []byte(`#!/bin/sh
cd "$(dirname "$0")"
options=1 urgency= wait= title= body=
for arg; do
	case "$options$arg" in
	1--) options= ;;
	1--wait) wait=1 ;;
	1--urgency=*) urgency=${arg#*=} ;;
	1-*) ;;
	*) if [ -z "$title" ]; then title=$arg; else body=$arg; fi ;;
	esac
done
touch called
[ ! -e absent ] || { echo >> refused; exit 1; }
while [ -e notify ] && { [ -n "$wait" ] || [ -e stuck ]; }; do sleep 0.05; done
printf '%s [%s] %s\n' "$urgency" "$title" "$(printf %s "$body" | tr '\n' '/')" >> sent
`), 0o755)
	d.notifier = newNotifier(script, slog.New(slog.DiscardHandler))
	if d.notifier == nil {
		t.Skip("no shell")
	}
	return d
}

func (d *desktop) sent() []string {
	b, _ := os.ReadFile(filepath.Join(d.dir, "sent"))
	if len(b) == 0 {
		return nil
	}
	return strings.Split(strings.TrimSuffix(string(b), "\n"), "\n")
}

// leave has the notifications fail, as before the session of a user, until
// come. refused counts those that did.
func (d *desktop) leave() { os.WriteFile(filepath.Join(d.dir, "absent"), nil, 0o600) }
func (d *desktop) come()  { os.Remove(filepath.Join(d.dir, "absent")) }
func (d *desktop) refused() int {
	b, _ := os.ReadFile(filepath.Join(d.dir, "refused"))
	return len(b)
}

func (d *desktop) stick()   { os.WriteFile(filepath.Join(d.dir, "stuck"), nil, 0o600) }
func (d *desktop) unstick() { os.Remove(filepath.Join(d.dir, "stuck")) }

// TestNotificationTextIsText: what another device named or wrote is shown as
// it is, never taken for an option of the command or for markup.
func TestNotificationTextIsText(t *testing.T) {
	for message, want := range map[string]string{
		"--wait":                      "--wait",
		"-pi added by alpha":          "-pi added by alpha",
		`<a href="http://x">open</a>`: `&lt;a href="http://x">open&lt;/a>`,
		"a\x1b[2Jb\nc":                "a?[2Jb?c",
	} {
		d := newDesktop(t)
		p := node.Problem{Level: "error", Kind: "vault-block-corrupt", Message: message, Source: "VPS", SourceName: "vps"}
		done := make(chan struct{})
		go func() {
			defer close(done)
			d.check([]node.Problem{p})
			d.check([]node.Problem{p})
		}()
		select {
		case <-done:
		case <-time.After(30 * time.Second):
			t.Fatalf("message %q: the notification does not end", message)
		}
		if got := d.sent(); len(got) != 1 || got[0] != "critical [Hlekkr : bloc chiffré abîmé sur le disque de ce nœud (vps)] "+want {
			t.Errorf("message %q: notified %q", message, got)
		}
	}
}

// TestNotificationsAreGrouped: one cause that touches hundreds of files is
// one notification that says how many, and what comes just after waits.
func TestNotificationsAreGrouped(t *testing.T) {
	d := newDesktop(t)
	now := time.Now()
	d.now = func() time.Time { return now }
	unreadable := func(n int) (ps []node.Problem) {
		for i := range n {
			ps = append(ps, node.Problem{Level: "warning", Kind: "file-error", Folder: "f", Name: fmt.Sprintf("file-%03d", i), Message: "permission denied"})
		}
		return ps
	}
	conflict := node.Problem{Level: "warning", Kind: "conflict", Folder: "docs", Name: "a.conflict-X.txt", Message: "conflict copy"}
	step := func(name string, after time.Duration, ps []node.Problem, want ...string) {
		t.Helper()
		before := len(d.sent())
		now = now.Add(after)
		d.check(ps)
		if got := d.sent()[before:]; strings.Join(got, "\n") != strings.Join(want, "\n") {
			t.Errorf("%s: notified %q, want %q", name, got, want)
		}
	}
	step("first sight", 0, unreadable(300))
	step("many files", 5*time.Second, append(unreadable(300), conflict),
		"normal [Hlekkr : fichier en erreur] 300 fois, dont :/f/file-000 : permission denied/f/file-001 : permission denied/f/file-002 : permission denied")
	step("another kind does not wait", 5*time.Second, append(unreadable(302), conflict),
		"normal [Hlekkr : conflit] docs/a.conflict-X.txt : conflict copy")
	step("more of the same waits", 5*time.Second, append(unreadable(303), conflict))
	step("a minute later", time.Minute, append(unreadable(303), conflict),
		"normal [Hlekkr : fichier en erreur] f/file-300 : permission denied/f/file-301 : permission denied/f/file-302 : permission denied")
	step("nothing new", time.Hour, append(unreadable(303), conflict))
	// An untrusted node decides when some problems come and go.
	step("solved", 5*time.Second, nil)
	step("there again", 5*time.Second, []node.Problem{conflict})
	step("and told", 5*time.Second, []node.Problem{conflict}, "normal [Hlekkr : conflit] docs/a.conflict-X.txt : conflict copy")
	step("solved again", 5*time.Second, nil)
	step("back at once", 5*time.Second, []node.Problem{conflict})
	step("within the minute", 5*time.Second, []node.Problem{conflict})
	step("after it", time.Minute, []node.Problem{conflict}, "normal [Hlekkr : conflit] docs/a.conflict-X.txt : conflict copy")
}

// TestNotificationCountsWhatIsNotListed: the status names about fifty files
// of a folder, and gives the number of the others.
func TestNotificationCountsWhatIsNotListed(t *testing.T) {
	d := newDesktop(t)
	ps := []node.Problem{
		{Level: "warning", Kind: "file-error", Folder: "f", Name: "a", Message: "permission denied"},
		{Level: "warning", Kind: "file-error", Folder: "f", More: 299, Message: "299 more files in error"},
	}
	d.check(ps)
	d.check(ps)
	if got := d.sent(); len(got) != 1 || !strings.Contains(got[0], "] 300 fois, dont :/f/a : permission denied") {
		t.Errorf("notified %q", got)
	}
}

// TestStuckNotificationLosesNoEvent: while the command does not return, the
// events are still taken; the change of the group that comes after hundreds
// of others is told once the command ends.
func TestStuckNotificationLosesNoEvent(t *testing.T) {
	d := newDesktop(t)
	n := newNode(t)
	d.stick()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go d.run(ctx, n, 10*time.Millisecond)
	// The subscription is taken by the goroutine above.
	waitUntil(t, "the first notification", func() bool {
		n.Events().Publish(model.Event{Type: "device-paired", Message: "phone paired"})
		_, err := os.Stat(filepath.Join(d.dir, "called"))
		return err == nil
	})
	// By batches that the bus keeps for a subscriber: it is the command that
	// must not hold the events up, not the speed of this loop.
	for refused := 0; refused < 1000; {
		for range 100 {
			n.Events().Publish(model.Event{Type: "pairing-refused", Message: "wrong token"})
			refused++
		}
		waitUntil(t, "the events to be taken", func() bool {
			d.mu.Lock()
			defer d.mu.Unlock()
			return d.events["pairing-refused"].count == refused
		})
	}
	n.Events().Publish(model.Event{Type: "device-revoked", Message: "phone revoked by alpha"})
	d.unstick()
	waitUntil(t, "the revocation", func() bool {
		sent := strings.Join(d.sent(), "\n")
		return strings.Contains(sent, "[Hlekkr : appareil révoqué] phone revoked by alpha") &&
			strings.Contains(sent, "[Hlekkr : appairage refusé] 1000 fois, dont :/wrong token/wrong token/wrong token")
	})
}

// TestStuckNotificationIsGivenUp: a command that never ends does not stop
// the next notifications.
func TestStuckNotificationIsGivenUp(t *testing.T) {
	d := newDesktop(t)
	d.limit = 200 * time.Millisecond
	d.stick()
	done := make(chan struct{})
	go func() { defer close(done); d.send("normal", "one", "x") }()
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		t.Fatal("the command is still waited for")
	}
	d.unstick()
	d.limit = 30 * time.Second
	d.now = func() time.Time { return time.Now().Add(quiet) }
	d.send("normal", "two", "y")
	if got := d.sent(); len(got) != 1 || got[0] != "normal [two] y" {
		t.Errorf("notified %q", got)
	}
}
