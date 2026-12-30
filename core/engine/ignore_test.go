package engine

import (
	"fmt"
	"math/rand/v2"
	"path"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"hlekkr/core/index"
)

// TestExcludedDirectoryIsNotReceived: a pattern that names a directory covers
// what it holds. A device that excludes it receives none of it, and its scans
// say nothing of it to the others.
func TestExcludedDirectoryIsNotReceived(t *testing.T) {
	for _, pattern := range []string{"node_modules", "node_modules/", "/src/node_modules", "src/node_modules", "**/node_modules", "src/**/node_modules"} {
		t.Run(pattern, func(t *testing.T) {
			clock := &testClock{t: time.Unix(1700000000, 0)}
			a := newNode(t, "a", clock, Config{})
			b := newNode(t, "b", clock, Config{Ignores: []string{pattern}})
			a.write("src/main.js", "main")
			a.write("src/node_modules/x/index.js", "library x")
			a.write("src/node_modules/y/lib/index.js", "library y")
			before := liveTree(a)
			syncAll(t, a, b)
			if tree := liveTree(b); len(tree) != 2 || tree["src/main.js"] != "main" {
				t.Fatalf("received: %v", tree)
			}
			if after := liveTree(a); fmt.Sprint(after) != fmt.Sprint(before) {
				t.Fatalf("the device that shares the folder has lost files:\nbefore %v\nafter  %v", before, after)
			}
			if fi := b.entry("src/node_modules/x/index.js"); fi != nil {
				t.Fatalf("indexed: %v", fi)
			}
		})
	}
}

func TestPatterns(t *testing.T) {
	for _, tc := range []struct {
		pattern  string
		excluded []string
		kept     []string
	}{
		{"*.log", []string{"x.log", "a/b/x.log", "old.log/deep/file"}, []string{"x.log.gz", "xlog"}},
		{"build", []string{"build", "a/build", "build/x", "a/build/x/y"}, []string{"builds", "a/rebuild"}},
		{"build/", []string{"build", "a/build/x"}, []string{"builds/x"}},
		{"/build", []string{"build", "build/x/y"}, []string{"a/build", "a/build/x"}},
		{"a/b", []string{"a/b", "a/b/c/d"}, []string{"b", "x/a/b", "a/bc"}},
		{"a/*.txt", []string{"a/x.txt", "a/dir.txt/x"}, []string{"a/b/x.txt", "x.txt"}},
		{"**/.env", []string{".env", "web/.env", "web/api/.env", ".env/x"}, []string{"web/.envrc"}},
		{"docs/**/*.pdf", []string{"docs/x.pdf", "docs/a/b/x.pdf"}, []string{"x.pdf", "docs/a/x.txt"}},
		{"cache/**", []string{"cache", "cache/x", "cache/x/y"}, []string{"a/cache", "caches"}},
		{"[Tt]humbs.db", []string{"Thumbs.db", "a/thumbs.db"}, []string{"humbs.db"}},
		{"#*#", []string{"#notes.org#", "a/#x#"}, []string{"notes.org"}},
		{`\#x`, []string{"#x"}, []string{"x"}},
		// Typed on a Mac, decomposed; the index holds composed names.
		{"e\u0301te\u0301", []string{"\u00e9t\u00e9", "a/\u00e9t\u00e9/x"}, []string{"ete"}},
	} {
		if err := CheckPattern(tc.pattern); err != nil {
			t.Errorf("%q refused: %v", tc.pattern, err)
			continue
		}
		n := newNode(t, "n", &testClock{t: time.Unix(1700000000, 0)}, Config{Ignores: []string{tc.pattern}})
		for _, name := range tc.excluded {
			if !n.f.ignored(name) {
				t.Errorf("%q does not exclude %q", tc.pattern, name)
			}
		}
		for _, name := range tc.kept {
			if n.f.ignored(name) {
				t.Errorf("%q excludes %q", tc.pattern, name)
			}
		}
	}
}

// TestPatternsStillExclude: what a pattern excluded when it was compared with
// the whole path and with the last element only, up to 0.14.4, is excluded
// still: nothing the user kept to this device leaves it after an update.
func TestPatternsStillExclude(t *testing.T) {
	rng := rand.New(rand.NewPCG(1, 2))
	elem := func(alphabet []string) string {
		s := ""
		for range 1 + rng.IntN(3) {
			s += alphabet[rng.IntN(len(alphabet))]
		}
		return s
	}
	join := func(alphabet []string) string {
		var parts []string
		for range 1 + rng.IntN(3) {
			parts = append(parts, elem(alphabet))
		}
		return strings.Join(parts, "/")
	}
	clock := &testClock{t: time.Unix(1700000000, 0)}
	db, err := index.Open(filepath.Join(t.TempDir(), "f.db"), index.Options{Synchronous: "OFF"})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	matched := 0
	for range 20000 {
		pattern, name := join([]string{"a", "b", "*", "?", "[ab]", "**"}), join([]string{"a", "b"})
		whole, err := path.Match(pattern, name)
		if err != nil {
			t.Fatal(err)
		}
		last, _ := path.Match(pattern, path.Base(name))
		if !whole && !last {
			continue
		}
		matched++
		f := New(Config{ID: "f", Ignores: []string{pattern}}, nil, db, [32]byte{}, clock.now, nil)
		if !f.ignored(name) {
			t.Fatalf("%q does not exclude %q any more", pattern, name)
		}
	}
	if matched < 500 {
		t.Fatalf("only %d patterns tried matched", matched)
	}
}

func TestCheckPattern(t *testing.T) {
	for pattern, why := range map[string]string{
		"":                 "empty",
		"/":                "empty",
		"[secret":          "syntax error",
		"a/[b/c]":          "syntax error",
		`x\`:               "syntax error",
		"a//b":             "empty",
		"../other":         `".."`,
		"./x":              `"."`,
		"!keep.log":        "exceptions",
		"# comment":        "comment",
		"(?i)*.jpg":        "(?",
		`build\output`:     `"/"`,
		"*.{key,pem}":      "one pattern",
		"photo[!0-9].jpg":  "[^",
		"secrets/{a,b}/**": "one pattern",
	} {
		err := CheckPattern(pattern)
		if err == nil || !strings.Contains(err.Error(), why) {
			t.Errorf("%q: %v, want something about %s", pattern, err, why)
		}
	}
	for _, pattern := range []string{"*.log", "a b", "{x}", `\{a,b\}`, `\!x`, "~*", ".#*", "#*#", "*~", "$RECYCLE.BIN"} {
		if err := CheckPattern(pattern); err != nil {
			t.Errorf("%q: %v", pattern, err)
		}
	}
}

// TestUnusablePatternStopsTheFolder: with a pattern that cannot be followed,
// nothing is synchronized: what the user wanted to keep here would leave.
func TestUnusablePatternStopsTheFolder(t *testing.T) {
	n := newNode(t, "n", &testClock{t: time.Unix(1700000000, 0)}, Config{})
	n.cfg.Ignores = []string{"*.log", "[secret"}
	n.open()
	err := n.f.Init()
	if err == nil || !strings.Contains(err.Error(), `"[secret"`) {
		t.Fatalf("init: %v", err)
	}
	if st := n.status(); st.State != StateError || st.RootMissing || st.Error != err.Error() {
		t.Fatalf("status: %+v", st)
	}
}
