package mobile

import (
	"encoding/xml"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"hlekkr/core/vault"
	"hlekkr/internal/fr"
)

const appSource = "../android/app/src/main/java/fr/rvier/hlekkr/"

// appStrings returns the texts of the app by name.
func appStrings(t *testing.T) map[string]string {
	t.Helper()
	b, err := os.ReadFile("../android/app/src/main/res/values/strings.xml")
	if err != nil {
		t.Fatal(err)
	}
	var res struct {
		Strings []struct {
			Name string `xml:"name,attr"`
			Text string `xml:",chardata"`
		} `xml:"string"`
	}
	if err := xml.Unmarshal(b, &res); err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, s := range res.Strings {
		out[s.Name] = strings.ReplaceAll(s.Text, `\'`, "'")
	}
	return out
}

// TestAndroidHelp: the app says what to do about every problem kind the
// core reports, and what a restoration noticed in the sheet, in texts listed
// in ui/Labels.kt like the labels.
func TestAndroidHelp(t *testing.T) {
	texts := appStrings(t)
	kt, err := os.ReadFile(appSource + "ui/Labels.kt")
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for kind := range fr.Problem {
		names = append(names, "help_"+strings.ReplaceAll(kind, "-", "_"))
	}
	for warning := range fr.RestoreWarning {
		names = append(names, "restore_"+strings.ReplaceAll(warning, "-", "_"))
	}
	for _, name := range names {
		if texts[name] == "" {
			t.Errorf("strings.xml: no %s", name)
		}
		if !strings.Contains(string(kt), "R.string."+name+",") {
			t.Errorf("Labels.kt: %s not listed", name)
		}
	}
}

// TestAndroidActions: the home screen does something for every action that the
// core gives to a problem (docs/API.md), and asks before those that lose or
// cost something.
func TestAndroidActions(t *testing.T) {
	b, err := os.ReadFile(appSource + "ui/Status.kt")
	if err != nil {
		t.Fatal(err)
	}
	for _, action := range []string{
		"confirm-deletions", "dismiss", "give-up-node", "recovery-sheet", "rescan", "resolve-conflict", "rotate-key",
	} {
		if !strings.Contains(string(b), `"`+action+`"`) {
			t.Errorf("Status.kt: nothing for %s", action)
		}
	}
	for _, question := range []string{"give_up_title", "rotate_key_title"} {
		if !strings.Contains(string(b), "R.string."+question+",") {
			t.Errorf("Status.kt: %s is not asked", question)
		}
	}
}

// TestAndroidLateSheet: a recovery sheet that comes once its screen is gone was
// seen by nobody, and no warning says any more that there is none: the app does.
func TestAndroidLateSheet(t *testing.T) {
	b, err := os.ReadFile(appSource + "ui/Sheet.kt")
	if err != nil {
		t.Fatal(err)
	}
	if text := appStrings(t)["sheet_lost"]; !strings.Contains(text, "perdue") || !strings.Contains(string(b), "R.string.sheet_lost") {
		t.Errorf("sheet_lost: %q, or not said by Sheet.kt", text)
	}
}

// TestAndroidConflicts: a file that is still to come from another device was not
// deleted, and its copy is not all there is to keep.
func TestAndroidConflicts(t *testing.T) {
	b, err := os.ReadFile(appSource + "ui/Folders.kt")
	if err != nil {
		t.Fatal(err)
	}
	_, card, _ := strings.Cut(string(b), "fun ConflictCard(")
	for _, read := range []string{
		`val here = c.optBoolean("originalExists")`, `val gone = c.optBoolean("originalGone")`,
		"here -> R.string.conflict_text\n", "gone -> R.string.conflict_text_alone\n", "else -> R.string.conflict_text_to_come\n",
	} {
		if !strings.Contains(card, read) {
			t.Errorf("Folders.kt: the card of a conflict does not have %q", read)
		}
	}
	if text := appStrings(t)["conflict_text_to_come"]; !strings.Contains(text, "pas encore") {
		t.Errorf("conflict_text_to_come: %q", text)
	}
}

// TestAndroidSheetGroup: the app finds, in the error of the core, the group
// of a sheet that was badly typed.
func TestAndroidSheetGroup(t *testing.T) {
	c, dir := start(t, "phone", "127.0.0.1:0", nil)
	_, err := c.Call("POST", "/restore", `{"sheet": "`+vault.SheetPrefix+` ABCDEF ABCDE ABCDEF", "dir": "`+dir+`"}`)
	kt, readErr := os.ReadFile(appSource + "ui/Common.kt")
	if err == nil || readErr != nil {
		t.Fatal(err, readErr)
	}
	pattern := regexp.MustCompile(`Regex\("(the group .*)"\)`).FindSubmatch(kt)
	if pattern == nil {
		t.Fatal("Common.kt: no pattern for the group")
	}
	got := regexp.MustCompile(strings.ReplaceAll(string(pattern[1]), `\\`, `\`)).FindStringSubmatch(err.Error())
	if !slices.Equal(got[min(1, len(got)):], []string{"ABCDE", "5", "6"}) {
		t.Errorf("%q in %q: %q", pattern[1], err, got)
	}
}

// saidInFrench lists the errors that the app has a sentence for, in the order
// it looks for them: the words of the core, and the name of the sentence.
func saidInFrench(t *testing.T) [][]string {
	t.Helper()
	kt, err := os.ReadFile(appSource + "ui/Common.kt")
	if err != nil {
		t.Fatal(err)
	}
	cases := regexp.MustCompile(`"([^"]+)" in raw -> R\.string\.(\w+)`).FindAllStringSubmatch(string(kt), -1)
	if len(cases) < 20 {
		t.Fatalf("Common.kt: %d errors are said in French", len(cases))
	}
	return cases
}

// TestAndroidErrors: the app finds in the errors of the core what it says in
// French, so the core must still say it.
func TestAndroidErrors(t *testing.T) {
	cases := saidInFrench(t)
	var core strings.Builder
	err := filepath.WalkDir("../core", func(path string, _ os.DirEntry, err error) error {
		if err != nil || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") || strings.HasSuffix(path, ".pb.go") {
			return err
		}
		b, err := os.ReadFile(path)
		core.Write(b)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	// A name in a message is written with a verb of fmt, and a long message
	// is made of pieces.
	said := strings.ReplaceAll(core.String(), "\"+\n\t\t\t\t\"", "")
	texts := appStrings(t)
	for _, c := range cases {
		if c[1] != "permission denied" && !strings.Contains(said, c[1]) { // that one is the system's
			t.Errorf("the core never says %q", c[1])
		}
		if texts[c[2]] == "" {
			t.Errorf("strings.xml: no %s", c[2])
		}
	}
}

// TestAndroidPlaces: no text sends the person to the tabs the app no longer
// has: everything starts from the home screen (D47).
func TestAndroidPlaces(t *testing.T) {
	for name, text := range appStrings(t) {
		for _, gone := range []string{"onglet", "écran État"} {
			if strings.Contains(text, gone) {
				t.Errorf("%s names a place that does not exist (%s): %s", name, gone, text)
			}
		}
	}
}

// TestAndroidCancellation: runCatching takes the end of a screen for a
// failure when it is around a call that suspends; attempt does not.
func TestAndroidCancellation(t *testing.T) {
	files, err := filepath.Glob(appSource + "ui/*.kt")
	if err != nil || len(files) == 0 {
		t.Fatalf("no source found: %v", err)
	}
	for _, f := range append(files, appSource+"MainActivity.kt") {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, after := range strings.Split(string(b), "runCatching {")[1:] {
			block := after
			for i, depth := 0, 1; i < len(after) && depth > 0; i++ {
				switch after[i] {
				case '{':
					depth++
				case '}':
					depth--
				}
				block = after[:i]
			}
			for _, call := range []string{".api(", "withContext(", "delay("} {
				if strings.Contains(block, call) {
					t.Errorf("%s: runCatching around %s…): %s", filepath.Base(f), call, strings.TrimSpace(block))
				}
			}
		}
	}
}
