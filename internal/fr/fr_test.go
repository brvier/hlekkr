package fr

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"hlekkr/core/node"
)

// TestEveryProblemIsNamed: every kind of problem that the core reports has a
// label here, and a line in docs/API.md, and there is none for a kind that does
// not exist. The panel and the Android app have tests that compare their labels
// with these.
func TestEveryProblemIsNamed(t *testing.T) {
	files, err := filepath.Glob("../../core/node/*.go")
	if err != nil {
		t.Fatal(err)
	}
	var core strings.Builder
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		core.Write(b)
	}
	doc, err := os.ReadFile("../../docs/API.md")
	if err != nil {
		t.Fatal(err)
	}
	_, table, _ := strings.Cut(string(doc), "| `kind` | Meaning | `action` |")
	table, _, _ = strings.Cut(table, "\n## ")
	all := func(pattern, text string) (out []string) {
		for _, m := range regexp.MustCompile(pattern).FindAllStringSubmatch(text, -1) {
			out = append(out, m[1])
		}
		return out
	}
	reported, documented := all(`Kind: +"([a-z-]+)"`, core.String()), all("(?m)^\\| `([a-z-]+)` \\|", table)
	if len(reported) == 0 || len(documented) == 0 {
		t.Fatalf("%d kinds in the core, %d in docs/API.md", len(reported), len(documented))
	}
	for _, k := range slices.Concat(reported, documented) {
		if Problem[k] == "" {
			t.Errorf("%s: no label", k)
		}
	}
	for k := range Problem {
		if !slices.Contains(documented, k) {
			t.Errorf("%s: not in docs/API.md", k)
		}
		if !strings.Contains(core.String(), `"`+k+`"`) {
			t.Errorf("%s: not reported by the core", k)
		}
	}
}

// TestHereOnly: when the group follows the removal of B by this device, and when
// it does not.
func TestHereOnly(t *testing.T) {
	out := func(by, source string) node.Status {
		return node.Status{Problems: []node.Problem{{Kind: "stale-device", Device: "B"}, {Kind: "self-revoked", Device: by, Source: source}}}
	}
	for name, c := range map[string]struct {
		st   node.Status
		only bool
	}{
		"a member":                    {node.Status{}, false},
		"removed by A":                {out("A", ""), true},
		"removed by B":                {out("B", ""), false},
		"in another group since":      {out("", ""), false},
		"another device removed by A": {out("A", "C"), false},
		"an untrusted node":           {node.Status{Untrusted: true}, true},
		"an untrusted node, out by B": {node.Status{Untrusted: true, Problems: out("B", "").Problems}, true},
	} {
		if why := HereOnly(c.st, "B"); (why != "") != c.only {
			t.Errorf("%s: %q", name, why)
		}
	}
}
