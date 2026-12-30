package tui

import (
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

// TestStateReadBeforeACommand: the state is read in the background. When a
// command goes by meanwhile, what was read says how things were before it: it
// is not shown, or the folder just paused would look as if it still ran.
func TestStateReadBeforeACommand(t *testing.T) {
	p := runInTerminal(t)
	p.waitFor(0, "Documents")
	p.api.hold("GET /devices") // the last one: the folders are read already
	p.until("the reading of the state", p.api.holding)
	p.api.mu.Lock()
	p.api.held = ""
	p.api.fake.folders = slices.Clone(p.api.fake.folders)
	p.api.fake.folders[0].Paused = true
	p.api.mu.Unlock()
	p.press("p", "Documents · suspendu")
	from := len(p.shown())
	// The next reading comes after the end of that one.
	p.api.hold("GET /status")
	p.api.free <- struct{}{}
	p.until("the next reading of the state", p.api.holding)
	if s := csi.ReplaceAllString(p.shown()[from:], ""); strings.Contains(s, "Documents · à jour") {
		t.Errorf("the state of before the command is shown: %q", s)
	}
	p.master.WriteString("\x03")
	p.ends("Ctrl-C")
}

// TestTextThatGoesOnAfterTheAnswer: what is typed while the daemon answers is
// forgotten. When it is a text, so is the end of it, which comes afterwards.
func TestTextThatGoesOnAfterTheAnswer(t *testing.T) {
	out, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	api := newSlowAPI()
	term := &terminal{api: api, out: out, input: make(chan chunk)}
	term.app = New(term, time.Now)
	term.app.Refresh()
	goTo(t, term.app, entFolder, "docs-a1b2c")
	api.hold("POST /folders/docs-a1b2c/rescan")
	at := time.Now().Add(time.Hour) // long after the answer
	go func() {
		term.input <- chunk{[]byte("uelque texte"), at}
		api.free <- struct{}{}
	}()
	term.app.Input([]Key{{Code: KeyRune, Rune: 'r'}}, at.Add(-time.Second))
	want := []string{"POST /folders/docs-a1b2c/rescan"}
	term.app.Input([]Key{{Code: KeyRune, Rune: 'p'}}, at.Add(silence/2))
	if !slices.Equal(api.calls(), want) {
		t.Errorf("the end of the text is a command: requests %q", api.calls())
	}
	term.app.Input([]Key{{Code: KeyRune, Rune: 'p'}}, at.Add(2*silence))
	if want = append(want, "POST /folders/docs-a1b2c/pause"); !slices.Equal(api.calls(), want) {
		t.Errorf("a key after a silence does not count: requests %q", api.calls())
	}
	if !strings.HasPrefix(term.app.msg, "Dossier suspendu") {
		t.Errorf("message %q", term.app.msg)
	}
}
