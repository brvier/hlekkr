package tui

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"

	"hlekkr/core/node"
)

// typist sends what a terminal does to an interface, and when.
type typist struct {
	*App
	keys keyReader
	at   time.Time
}

func newTypist(a *App) *typist { return &typist{App: a, at: t0} }

// send has s arrive after a pause, in reads of at most size bytes that follow
// each other at once.
func (t *typist) send(pause time.Duration, s string, size int) {
	t.at = t.at.Add(pause)
	for b := range slices.Chunk([]byte(s), size) {
		t.Input(t.keys.read(b), t.at)
		t.at = t.at.Add(time.Millisecond)
	}
}

// halfRefusing answers as the daemon does to half an adoption string.
type halfRefusing struct{ *fakeAPI }

func (r halfRefusing) Do(ctx context.Context, method, path string, body, out any) error {
	err := r.fakeAPI.Do(ctx, method, path, body, out)
	if err == nil && path == "/pairing/adopt" && !strings.Contains(r.calls[len(r.calls)-1], "token=") {
		return errors.New("invalid pairing payload")
	}
	return err
}

// TestPastedLinesAreText: a string that was copied from a terminal which had
// cut it in two is whole again in a prompt, waits there for Enter, and is not
// a series of commands on the list behind. "kkr…x…o" would go up two lines,
// ask to remove a device, and confirm.
func TestPastedLinesAreText(t *testing.T) {
	const whole = "hlekkr://join?addr=192.168.1.20%3A22100&hub=hlekkr.example.org%3A22100&id=ABCD&token=ABCDEF"
	for _, lineEnd := range []string{"\n", "\r", "\r\n"} {
		pasted := strings.Replace(whole, "hlekkr.example", "hle"+lineEnd+"kkr.example", 1) + lineEnd
		for _, marked := range []bool{true, false} {
			text := pasted
			if marked {
				text = pasteStart + pasted + pasteEnd
			}
			for _, size := range []int{1, 7, 256} {
				for _, inPrompt := range []bool{true, false} {
					name := fmt.Sprintf("%q, marked %v, by %d, in a prompt %v", lineEnd, marked, size, inPrompt)
					f := fixture()
					a := newTypist(New(halfRefusing{f}, func() time.Time { return t0 }))
					a.Refresh()
					goTo(t, a.App, entAddDevice, "")
					var want []string
					if inPrompt {
						press(a.App, KeyEnter, KeyDown, KeyEnter, KeyEnter, KeyEnter) // adopt, trusted, no folder
						want = []string{`POST /pairing/adopt {"payload":"` + strings.ReplaceAll(whole, "&", `\u0026`) + `","trust":"trusted"}`}
					}
					a.send(time.Second, text, size)
					if len(f.calls) != 0 {
						t.Errorf("%s: requests before Enter: %q", name, f.calls)
					}
					a.send(time.Second, "\r", 1)
					if !slices.Equal(f.calls, want) {
						t.Errorf("%s: requests %q, want %q", name, f.calls, want)
					}
				}
			}
		}
	}
}

// TestKeysThatComeTogether: over a slow link, keys pressed one after the
// other arrive at once. Several letters are taken for a text, and none of them
// acts. What a key did just before has not been seen yet: the next ones do not
// act on it.
func TestKeysThatComeTogether(t *testing.T) {
	remove := []string{"DELETE /devices/PIHUB"}
	type sent struct {
		pause time.Duration
		keys  string
	}
	for _, tc := range []struct {
		name  string
		kind  entryKind
		id    string
		sent  []sent
		calls []string
		modal bool
	}{
		{"pressed one by one", entDevice, "PIHUB", []sent{{time.Second, "x"}, {100 * time.Millisecond, "o"}}, remove, false},
		{"together", entDevice, "PIHUB", []sent{{time.Second, "xo"}}, nil, false},
		{"just after", entDevice, "PIHUB", []sent{{time.Second, "x"}, {time.Millisecond, "o"}}, nil, true},
		{"together, then again", entDevice, "PIHUB", []sent{{time.Second, "xo"}, {time.Second, "x"}, {time.Second, "o"}}, remove, false},
		{"just after, then again", entDevice, "PIHUB", []sent{{time.Second, "x"}, {time.Millisecond, "o"}, {time.Second, "o"}}, remove, false},
		{"a text goes on", entDevice, "PIHUB", []sent{{time.Second, "x"}, {time.Millisecond, "xo"}, {100 * time.Millisecond, "o"}, {100 * time.Millisecond, "o"}}, nil, true},
		{"a word", entFolder, "docs-a1b2c", []sent{{time.Second, "prune"}}, nil, false},
		{"a word and Enter", entFolder, "docs-a1b2c", []sent{{time.Second, "p\r"}}, nil, false},
		{"a letter twice", entFolder, "docs-a1b2c", []sent{{time.Second, "pp"}}, []string{"POST /folders/docs-a1b2c/pause"}, false},
		{"a word that starts like a move", entFolder, "docs-a1b2c", []sent{{time.Second, "jp"}}, nil, false},
		{"a key held", entFolder, "docs-a1b2c", []sent{{time.Second, "jj"}, {time.Second, "\r"}}, nil, true},
		{"behind a pasted text", entFolder, "docs-a1b2c", []sent{{time.Second, pasteStart + "a" + pasteEnd + "p"}}, nil, false},
		{"an arrow and Enter", entFolder, "notes", []sent{{time.Second, "\x1b[B\r"}}, nil, true},
	} {
		f := fixture()
		a := newTypist(newApp(f))
		goTo(t, a.App, tc.kind, tc.id)
		for _, s := range tc.sent {
			a.send(s.pause, s.keys, 256)
		}
		if !slices.Equal(f.calls, tc.calls) || (a.modal != nil) != tc.modal {
			t.Errorf("%s: requests %q, modal %v; want %q, %v", tc.name, f.calls, a.modal, tc.calls, tc.modal)
		}
	}
}

// TestPasteElsewhere: outside a prompt a pasted text does nothing, which is
// said.
func TestPasteElsewhere(t *testing.T) {
	f := fixture()
	f.folders[0].Conflicts = []string{"a.conflict-ABCDEFG-20261206-120000.txt", "b.conflict-ABCDEFG-20261206-120000.txt"}
	for name, open := range map[string]string{"list": "", "choice": "c", "confirmation": "x"} {
		a := newTypist(newApp(f))
		goTo(t, a.App, entFolder, "docs-a1b2c")
		press(a.App, open)
		before := a.modal
		a.send(time.Second, pasteStart+"o\n"+pasteEnd, 256)
		if len(f.calls) != 0 || a.modal != before || !strings.Contains(a.msg, "collé") {
			t.Errorf("%s: requests %q, modal %v, message %q", name, f.calls, a.modal, a.msg)
		}
	}
}

// TestPasteRefusedWhole: a path that lost a part names another place. What a
// prompt cannot take is refused, not cut.
func TestPasteRefusedWhole(t *testing.T) {
	for name, pasted := range map[string]string{
		"too long":                      "/data/" + strings.Repeat("a", 5000),
		"longer than what is kept":      "/data/" + strings.Repeat("a", 3*maxPaste),
		"not UTF-8":                     "/data/caf\xe9",
		"too long after what is there":  strings.Repeat("a", maxPrompt),
		"not UTF-8 at the very end too": "/data/\xc3",
	} {
		a := newTypist(newApp(fixture()))
		goTo(t, a.App, entNewFolder, "")
		press(a.App, KeyEnter, "/x")
		a.send(time.Second, pasteStart+pasted+pasteEnd, 256)
		if got := string(a.modal.(*prompt).value); got != "/x" || a.err == "" {
			t.Errorf("%s: value of %d bytes, error %q", name, len(got), a.err)
		}
		a.send(time.Second, pasteStart+"/été"+pasteEnd, 3)
		if got := string(a.modal.(*prompt).value); got != "/x/été" {
			t.Errorf("%s: then a good one: %q", name, got)
		}
	}
}

func TestKeyReader(t *testing.T) {
	letter := func(r rune) Key { return Key{Code: KeyRune, Rune: r} }
	pasted := func(s string) Key { return Key{Code: KeyPaste, Text: s} }
	for _, tc := range []struct {
		in   string
		keys []Key
	}{
		{"é文\x1b[A", []Key{letter('é'), letter('文'), {Code: KeyUp}}},
		{"a" + pasteStart + "x\né" + pasteEnd + "b", []Key{letter('a'), pasted("x\né"), letter('b')}},
		{pasteStart + pasteEnd + pasteStart + "\x1b[2" + pasteEnd, []Key{pasted(""), pasted("\x1b[2")}},
	} {
		// Whatever the reads, down to one byte each.
		for size := 1; size <= len(tc.in); size++ {
			var r keyReader
			var keys []Key
			for b := range slices.Chunk([]byte(tc.in), size) {
				keys = append(keys, r.read(b)...)
			}
			if !slices.Equal(keys, tc.keys) {
				t.Errorf("%q read %d by %d: %v, want %v", tc.in, len(tc.in), size, keys, tc.keys)
			}
		}
	}
	// A lone escape is the Escape key, if nothing follows.
	var r keyReader
	if keys := r.read([]byte("\x1b")); len(keys) != 0 || !r.escaped() {
		t.Errorf("lone escape: %v, %v", keys, r.escaped())
	}
	if keys := r.escape(); !slices.Equal(keys, []Key{{Code: KeyEsc}}) || r.escaped() {
		t.Errorf("escape: %v", keys)
	}
	// The start of a character, or of a paste, is not.
	for _, start := range []string{"\xc3", pasteStart[:3], pasteStart + "\x1b"} {
		var r keyReader
		if r.read([]byte(start)); r.escaped() {
			t.Errorf("%q passes for the Escape key", start)
		}
	}
	// A paste whose end never comes does not hold the user.
	r = keyReader{}
	if keys := append(r.read([]byte(pasteStart+"abc")), r.read([]byte("\x03"))...); !slices.Equal(keys, []Key{{Code: KeyCtrlC}}) {
		t.Errorf("Ctrl-C in a paste without end: %v", keys)
	}
}

// TestLongPathKeepsItsAccents: a path without one of its letters names
// another directory.
func TestLongPathKeepsItsAccents(t *testing.T) {
	path := "/data/" + strings.Repeat("a", 249) + "été"
	a := newTypist(newApp(fixture()))
	goTo(t, a.App, entNewFolder, "")
	press(a.App, KeyEnter)
	a.send(time.Second, path, 256) // cuts the first accent
	if got := string(a.modal.(*prompt).value); got != path {
		t.Errorf("typed %d bytes, received %d", len(path), len(got))
	}
}

// TestAnyKeysAnyNames: whatever is typed or pasted, whatever the names of the
// other devices hold, and though the state changes under an open choice, the
// interface stays up and draws a right screen.
func TestAnyKeysAnyNames(t *testing.T) {
	names := []string{"", " ", "漢字漢字漢字漢字漢字", "é̂́", "👨‍👩‍👧‍👦 famille", "\x1b]52;c;xx\a", strings.Repeat("W", 300), "a\nb\r\tc",
		"\u202egnp.exe", "\u200b", "»", ": : :", "../..", "\xff"}
	keys := []string{"\x1b[A", "\x1b[B", "\x1b[H", "\x1b[F", "\x1b[5~", "\x1b[6~", "\x1b[C", "\x1b", "\x1b[2", "\r", "\t", "\x7f", "\x15", " ",
		"é", "漢", "\xc3", "\xff", "/tmp/x", pasteStart + "a\no" + pasteEnd, pasteStart, pasteEnd, "xo"}
	for c := 'a'; c <= 'z'; c++ {
		keys = append(keys, string(c), string(c))
	}
	actions := []string{"", "dismiss", "rescan", "resolve-conflict", "confirm-deletions", "recovery-sheet", "rotate-key", "give-up-node"}
	r := rand.New(rand.NewPCG(1, 2))
	pick := func(from []string) string { return from[r.IntN(len(from))] }
	for range 60 {
		f := fixture()
		f.status.Name, f.status.Offered[0].Label = pick(names), pick(names)
		f.folders[0].Label, f.folders[0].Path = pick(names), pick(names)
		f.devices[0].Name, f.devices[1].Name = pick(names), pick(names)
		for range r.IntN(6) {
			f.status.Problems = append(f.status.Problems, node.Problem{Level: "warning", Kind: pick(names), Folder: "docs-a1b2c",
				Name: pick(names), Message: pick(names), Action: pick(actions)})
			f.folders[0].Conflicts = append(f.folders[0].Conflicts, pick(names))
		}
		a := newTypist(newApp(f))
		var typed []string
		t.Run("", func(t *testing.T) {
			defer func() {
				if t.Failed() {
					t.Logf("after %q", typed)
				}
			}()
			for range 40 {
				typed = append(typed, pick(keys))
				a.send(time.Duration(r.IntN(400))*time.Millisecond, typed[len(typed)-1], 1+r.IntN(8))
				if r.IntN(10) == 0 {
					f.folders, f.devices = f.folders[:r.IntN(len(f.folders)+1)], f.devices[:r.IntN(len(f.devices)+1)]
					a.Refresh()
				}
				checkFrame(t, a.App, 1+r.IntN(130), 1+r.IntN(40))
			}
		})
	}
}
