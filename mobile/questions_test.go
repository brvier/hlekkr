package mobile

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// enclosed is what comes before the end of a pair, of which s follows the
// beginning.
func enclosed(s string, begin, end byte) string {
	for i, depth := 0, 1; i < len(s); i++ {
		switch s[i] {
		case begin:
			depth++
		case end:
			depth--
		}
		if depth == 0 {
			return s[:i]
		}
	}
	return s
}

// TestAndroidQuestions: a card of a list holds nothing that is asked. What it
// saves goes with its place, which another card takes when the list changes,
// and is gone while the card is off the screen: the question is the screen's,
// with the ID of what it is about.
func TestAndroidQuestions(t *testing.T) {
	files, err := filepath.Glob(appSource + "ui/*.kt")
	if err != nil || len(files) == 0 {
		t.Fatalf("no source found: %v", err)
	}
	var all strings.Builder
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		all.Write(b)
	}
	source := all.String()
	// The lists that are drawn as they come on the screen, one card for each
	// element: items(...) { card }, and forEach { item { card } }.
	var lists []string
	for _, after := range strings.Split(source, " items(")[1:] {
		_, content, _ := strings.Cut(after[len(enclosed(after, '(', ')')):], "{")
		lists = append(lists, enclosed(content, '{', '}'))
	}
	for _, after := range strings.Split(source, ".forEach {")[1:] {
		if content := enclosed(after, '{', '}'); regexp.MustCompile(`\bitem[ (]`).MatchString(content) {
			lists = append(lists, content)
		}
	}
	cards := map[string]bool{}
	for _, l := range lists {
		for _, c := range regexp.MustCompile(`\b[A-Z]\w+\(`).FindAllString(l, -1) {
			cards[c] = true
		}
	}
	for _, known := range []string{"ProblemCard(", "ConflictCard(", "FileItem("} {
		if !cards[known] {
			t.Errorf("%s...) is not found in a list, among %v", known, cards)
		}
	}
	for card := range cards {
		if _, body, found := strings.Cut(source, "fun "+card); found {
			body, _, _ = strings.Cut(body, "\n}\n")
			if strings.Contains(body, "rememberSaveable") || strings.Contains(body, "mutableStateOf") {
				t.Errorf("%s...), a card of a list, holds a state of its own", card)
			}
		}
	}
}
