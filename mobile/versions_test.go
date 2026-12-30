package mobile

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// TestOneVersionEverywhere: the package, the phone's application and the panel
// say the version of the latest release of the changelog. One of them left
// behind would announce the version before, and a phone would not be offered
// the update.
func TestOneVersionEverywhere(t *testing.T) {
	version := func(file, pattern string) string {
		t.Helper()
		b, err := os.ReadFile(filepath.Join("..", file))
		if err != nil {
			t.Fatal(err)
		}
		m := regexp.MustCompile(pattern).FindSubmatch(b)
		if m == nil {
			t.Fatalf("%s: no version found", file)
		}
		return string(m[1])
	}
	want := version("CHANGELOG.md", `(?m)^## \[(\d+\.\d+\.\d+)\]`)
	for file, pattern := range map[string]string{
		"packaging/arch/PKGBUILD":      `(?m)^pkgver=(\S+)$`,
		"android/app/build.gradle.kts": `(?m)^\s*versionName = "([^"]+)"$`,
		"shell/manifest.json":          `"version":\s*"([^"]+)"`,
	} {
		if got := version(file, pattern); got != want {
			t.Errorf("%s says %s, CHANGELOG.md says %s", file, got, want)
		}
	}
}

// TestReleaseNeedsANewVersionCode: what the publication runs first (notes.sh)
// refuses a release whose application has the versionCode of the one before.
func TestReleaseNeedsANewVersionCode(t *testing.T) {
	git, err := exec.LookPath("git")
	if err != nil {
		t.Skip("no git here")
	}
	script, err := filepath.Abs("../.github/notes.sh")
	if err != nil {
		t.Fatal(err)
	}
	repo := t.TempDir()
	run := func(name string, args ...string) (string, string, error) {
		cmd := exec.Command(name, args...)
		cmd.Dir = repo
		// Neither the configuration of who runs the test nor its hooks.
		cmd.Env = append(os.Environ(), "HOME="+repo, "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1",
			"GIT_AUTHOR_NAME=x", "GIT_AUTHOR_EMAIL=x@example.org", "GIT_COMMITTER_NAME=x", "GIT_COMMITTER_EMAIL=x@example.org")
		var out, errs bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &errs
		err := cmd.Run()
		return out.String(), errs.String(), err
	}
	must := func(args ...string) {
		t.Helper()
		if _, errs, err := run(git, args...); err != nil {
			t.Fatalf("git %q: %v %s", args, err, errs)
		}
	}
	commit := func(version, code string) {
		t.Helper()
		for file, content := range map[string]string{
			"packaging/arch/PKGBUILD":      "pkgname=x\npkgver=" + version + "\n",
			"android/app/build.gradle.kts": "    versionCode = " + code + "\n    versionName = \"" + version + "\"\n",
			"CHANGELOG.md":                 "# Changelog\n\n## [" + version + "] - 2026-01-01\n\n- Changes of " + version + "\n\n## [0.0.1]\n\n- First\n",
		} {
			p := filepath.Join(repo, file)
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		must("add", "-A")
		must("commit", "-q", "-m", version)
	}
	refused := func(version, reason string) {
		t.Helper()
		if out, errs, err := run("sh", script, version); err == nil || out != "" || !strings.Contains(errs, reason) {
			t.Errorf("%s: %v, printed %q and %q, %q expected", version, err, out, errs, reason)
		}
	}
	accepted := func(version string) {
		t.Helper()
		out, errs, err := run("sh", script, version)
		if want := "- Changes of " + version; err != nil || strings.TrimSpace(out) != want {
			t.Errorf("%s: %v %s, printed %q", version, err, errs, out)
		}
	}

	must("init", "-q")
	commit("1.0.0", "7")
	must("tag", "v1.0.0")
	refused("1.0.0", "no tag before v1.0.0") // as in a clone without the history
	commit("1.1.0", "7")
	refused("1.1.0", "versionCode")
	refused("1.2.0", "PKGBUILD says 1.1.0")
	commit("1.1.0", "8")
	accepted("1.1.0") // before the tag, to see the notes
	must("tag", "v1.1.0")
	accepted("1.1.0")
	commit("1.2.0", "6")
	must("tag", "v1.2.0")
	refused("1.2.0", "versionCode")
}
