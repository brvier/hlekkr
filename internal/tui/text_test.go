package tui

import (
	"slices"
	"strings"
	"testing"
	"time"
)

// TestTextFromAnyTerminal: some terminals, the Linux console among them, do
// not tell what is pasted. Where it comes at once, no letter of a text is a
// command, and one that starts with a line break does not validate a prompt.
func TestTextFromAnyTerminal(t *testing.T) {
	for _, text := range []string{"projets/2026/devis.pdf\r", "rapport.odt", "\rligne", "sauvegarde", "xo", "oui\r"} {
		for name, open := range map[string]string{"list": "", "confirmation": "x", "choice": "s"} {
			f := fixture()
			a := newTypist(newApp(f))
			goTo(t, a.App, entFolder, "docs-a1b2c")
			press(a.App, open)
			before := a.modal
			a.send(time.Second, text, 256)
			if len(f.calls) != 0 || a.modal != before || !strings.Contains(a.msg, "gnorée") {
				t.Errorf("%q on a %s: requests %q, modal %T, message %q", text, name, f.calls, a.modal, a.msg)
			}
		}
	}
	a := newTypist(newApp(fixture()))
	goTo(t, a.App, entNewFolder, "")
	press(a.App, KeyEnter, "/srv")
	a.send(time.Second, "\r/photos\r", 256)
	if m, ok := a.modal.(*prompt); !ok || string(m.value) != "/srv/photos" {
		t.Errorf("in a prompt: %+v", a.modal)
	}
}

// TestTextLetterByLetter: the first letter may be a command, which nothing
// tells from a text yet. The screen says what it did, not that all was
// ignored.
func TestTextLetterByLetter(t *testing.T) {
	f := fixture()
	a := newTypist(newApp(f))
	goTo(t, a.App, entFolder, "docs-a1b2c")
	a.send(time.Second, "prune", 1)
	if want := []string{"POST /folders/docs-a1b2c/pause"}; !slices.Equal(f.calls, want) {
		t.Fatalf("requests %q, want %q", f.calls, want)
	}
	if !strings.HasPrefix(a.msg, "Dossier suspendu.") || !strings.Contains(a.msg, "gnorée") {
		t.Errorf("message %q", a.msg)
	}
	// The same when the daemon refused it.
	f.down = true
	a = newTypist(newApp(fixture()))
	goTo(t, a.App, entFolder, "docs-a1b2c")
	a.api = f
	a.send(time.Second, "prune", 1)
	if !strings.HasPrefix(a.err, "daemon not reachable") || !strings.Contains(a.err, "gnorée") {
		t.Errorf("error %q, message %q", a.err, a.msg)
	}
}
