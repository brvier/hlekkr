package mobile

import (
	"bytes"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"unicode/utf8"
)

// The app's page in a store (D59): F-Droid reads it from the repository, at
// the commit of a release.
const storeDir = "../fastlane/metadata/android"

// storeScreenshots are the pictures of the page: copies of those of the
// documentation, which a picture taken again must not leave behind.
var storeScreenshots = map[string]string{
	"1.png": "android-accueil.png",
	"2.png": "android-dossier.png",
	"3.png": "android-premiers-pas.png",
	"4.png": "android-reglages.png",
}

// TestStoreListing: every language has its texts within the lengths F-Droid
// takes, and what the version being built changes: a release that forgets to
// say it fails here.
func TestStoreListing(t *testing.T) {
	gradle, err := os.ReadFile("../android/app/build.gradle.kts")
	if err != nil {
		t.Fatal(err)
	}
	found := regexp.MustCompile(`(?m)^\s*versionCode = (\d+)$`).FindSubmatch(gradle)
	if found == nil {
		t.Fatal("no versionCode in build.gradle.kts")
	}
	changelog := filepath.Join("changelogs", string(found[1])+".txt")

	for _, locale := range []string{"en-US", "fr-FR"} {
		for name, max := range map[string]int{
			"title.txt": 50, "short_description.txt": 80, "full_description.txt": 4000, changelog: 500,
		} {
			b, err := os.ReadFile(filepath.Join(storeDir, locale, name))
			if err != nil {
				t.Errorf("%s: %v", locale, err)
				continue
			}
			text := strings.TrimSpace(string(b))
			if n := utf8.RuneCountInString(text); n == 0 || n > max {
				t.Errorf("%s/%s: %d characters, between 1 and %d wanted", locale, name, n, max)
			}
			if name == "short_description.txt" && strings.HasSuffix(text, ".") {
				t.Errorf("%s/%s ends with a dot, which F-Droid refuses", locale, name)
			}
		}
		logs, _ := filepath.Glob(filepath.Join(storeDir, locale, "changelogs", "*"))
		for _, log := range logs {
			b, err := os.ReadFile(log)
			if err != nil {
				t.Fatal(err)
			}
			if !regexp.MustCompile(`^[1-9]\d*\.txt$`).MatchString(filepath.Base(log)) {
				t.Errorf("%s is not named after a version code", log)
			}
			if n := utf8.RuneCountInString(strings.TrimSpace(string(b))); n == 0 || n > 500 {
				t.Errorf("%s: %d characters, between 1 and 500 wanted", log, n)
			}
		}
	}
}

// TestStorePictures: the page has its icon and its screenshots, the same
// files as the documentation's. They are in English's directory only, the one
// F-Droid falls back on for every language.
func TestStorePictures(t *testing.T) {
	images := filepath.Join(storeDir, "en-US", "images")
	icon, err := os.ReadFile(filepath.Join(images, "icon.png"))
	if err != nil {
		t.Fatal(err)
	}
	// A PNG's header, then its width and height: 512 by 512.
	if len(icon) < 24 || !bytes.Equal(icon[:8], []byte("\x89PNG\r\n\x1a\n")) ||
		!bytes.Equal(icon[16:24], []byte{0, 0, 2, 0, 0, 0, 2, 0}) {
		t.Error("icon.png is not a PNG picture of 512 by 512")
	}
	shots, _ := filepath.Glob(filepath.Join(images, "phoneScreenshots", "*"))
	if len(shots) != len(storeScreenshots) {
		t.Errorf("%d screenshots, %d listed in storeScreenshots", len(shots), len(storeScreenshots))
	}
	for name, source := range storeScreenshots {
		shot, err := os.ReadFile(filepath.Join(images, "phoneScreenshots", name))
		if err != nil {
			t.Error(err)
			continue
		}
		doc, err := os.ReadFile(filepath.Join("../docs/img", source))
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(shot, doc) {
			t.Errorf("screenshot %s is not docs/img/%s: copy it again", name, source)
		}
	}
}
