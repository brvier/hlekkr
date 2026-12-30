package main

import (
	"os"
	"slices"
	"strings"
	"testing"

	"hlekkr/core/node"
	"hlekkr/core/pairing"
)

// TestStringFromTheInput: every user of the machine can read the arguments of
// a command, and whoever has a pairing string first enters the group with it.
// Given on the standard input, it does what the argument does.
func TestStringFromTheInput(t *testing.T) {
	res := node.PairResult{Device: idPi, Name: "pi", Trust: "untrusted"}
	d := newFakeDaemon(t, map[string]any{"POST /pairing/use": res, "POST /pairing/adopt": res})
	pair, join := payload(t, pairing.KindPair), payload(t, pairing.KindJoin)
	for _, c := range []struct{ typed, given []string }{
		{[]string{"pair", "-"}, []string{"pair", pair}},
		{[]string{"adopt", "-"}, []string{"adopt", join}},
		{[]string{"adopt", "--trust", "untrusted", "-", "--folder", "docs"}, []string{"adopt", join, "--trust", "untrusted", "--folder", "docs"}},
	} {
		wantOut, want, err := d.run(c.given...)
		if err != nil || len(want) != 1 {
			t.Fatalf("%q: %v, %q", c.given, err, want)
		}
		text := c.given[1]
		for _, in := range []string{text + "\n", text, "  " + text + "\t\r\n", text + "\nthe rest\n"} {
			out, calls, err := d.runWith(strings.NewReader(in), c.typed...)
			if err != nil || !slices.Equal(calls, want) || out != wantOut {
				t.Errorf("%q with %q: %v, requests %q, output %q", c.typed, in, err, calls, out)
			}
		}
	}
}

// TestSheetFromTheInput: a sheet has several lines, all of which count.
func TestSheetFromTheInput(t *testing.T) {
	d := newFakeDaemon(t, map[string]any{"POST /restore": node.RestoreResult{Folders: map[string]string{"docs": "/r/docs"}}})
	sheet, dir := "Fiche\n"+testSheet(t)+"\nfin", t.TempDir()
	_, calls, err := d.runWith(strings.NewReader(sheet), "restore", "-", dir)
	if err != nil || len(calls) != 1 || !strings.Contains(calls[0], strings.ReplaceAll(sheet, "\n", `\n`)) {
		t.Errorf("%v, requests %q", err, calls)
	}
}

// TestStringThatIsNotOne: nothing is sent for what is not a string of the
// other kind, nor without an end to what is read.
func TestStringThatIsNotOne(t *testing.T) {
	d := newFakeDaemon(t, nil)
	endless := strings.Repeat("x", 10<<20)
	for _, c := range []struct {
		in   string
		args []string
		why  string
	}{
		{"", []string{"pair", "-"}, "entrée standard"},
		{" \n", []string{"adopt", "-"}, "entrée standard"},
		{payload(t, pairing.KindJoin), []string{"pair", "-"}, "adopt"},
		{payload(t, pairing.KindPair), []string{"adopt", "-"}, "pair"},
		{"", []string{"adopt"}, "argument manquant"},
	} {
		if _, calls, err := d.runWith(strings.NewReader(c.in), c.args...); err == nil || !strings.Contains(err.Error(), c.why) || len(calls) != 0 {
			t.Errorf("%q with %q: %v, requests %q", c.args, c.in, err, calls)
		}
	}
	in := strings.NewReader(endless)
	if _, _, err := d.runWith(in, "adopt", "-"); err != nil && len(endless)-in.Len() > 1<<20 {
		t.Errorf("read %d bytes for a string: %v", len(endless)-in.Len(), err)
	}
	// It looks like a terminal, and nobody answers.
	null, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer null.Close()
	if _, calls, err := d.runWith(null, "adopt"); err == nil || len(calls) != 0 {
		t.Errorf("no answer: %v, requests %q", err, calls)
	}
}
