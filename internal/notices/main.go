// Command notices writes NOTICES: the license of every Go module linked into
// the binaries (the daemon and the CLI, and the Android library), which those
// licenses ask to reproduce alongside a binary distribution (docs/DECISIONS.md
// D15). The Android libraries of the app are listed by app/build.gradle.kts.
//
//	go run ./internal/notices -o NOTICES    (make notices)
package main

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
)

// A build whose binaries are distributed.
type target struct {
	env     []string
	pkgs    []string
	android bool
}

var targets = []target{
	{env: []string{"GOOS=linux"}, pkgs: []string{"./cmd/..."}},
	// gomobile bind links the package with gobind's support code, which
	// needs cgo; listing packages runs no C compiler.
	{env: []string{"GOOS=android", "GOARCH=arm64", "CGO_ENABLED=1"},
		pkgs: []string{"./mobile", "golang.org/x/mobile/bind/java", "golang.org/x/mobile/bind/seq"}, android: true},
}

const header = `Avis des composants tiers
=========================

Ce logiciel est distribué sous licence MIT (fichier LICENSE). Ses binaires
contiennent les composants Go ci-dessous, chacun sous sa propre licence,
dont le texte suit. L'application Android contient en plus des
bibliothèques Android, listées dans l'application (Réglages, Licences).

Fichier produit par « make notices » : ne pas le modifier à la main.
`

// A component and its license text.
type component struct {
	name    string
	android bool // only in the Android app
	text    string
}

func main() {
	out := flag.String("o", "", "file to write (default: standard output)")
	flag.Parse()
	b, err := generate()
	if err == nil && *out != "" {
		err = os.WriteFile(*out, b, 0o644)
	} else if err == nil {
		_, err = os.Stdout.Write(b)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "notices:", err)
		os.Exit(1)
	}
}

// generate returns the contents of NOTICES. It runs inside the module's
// directory tree (go run, go test).
func generate() ([]byte, error) {
	gomod, err := goCmd("", nil, "env", "GOMOD")
	if err != nil {
		return nil, err
	}
	root := filepath.Dir(strings.TrimSpace(gomod))
	goroot, err := goCmd(root, nil, "env", "GOROOT")
	if err != nil {
		return nil, err
	}
	std, err := os.ReadFile(filepath.Join(strings.TrimSpace(goroot), "LICENSE"))
	if errors.Is(err, os.ErrNotExist) {
		// Homebrew keeps it beside GOROOT (libexec), not in it.
		std, err = os.ReadFile(filepath.Join(filepath.Dir(strings.TrimSpace(goroot)), "LICENSE"))
	}
	if err != nil {
		return nil, fmt.Errorf("license of the Go standard library: %w", err)
	}
	comps := []component{{name: "Go (bibliothèque standard et runtime)", text: string(std)}}
	seen := map[string]int{} // module path -> index in comps
	for _, t := range targets {
		args := append([]string{"list", "-deps", "-f",
			"{{if and .Module (not .Module.Main)}}{{.Module.Path}}\t{{with .Module.Replace}}{{.Dir}}{{else}}{{.Module.Dir}}{{end}}{{end}}"},
			t.pkgs...)
		list, err := goCmd(root, t.env, args...)
		if err != nil {
			return nil, err
		}
		for line := range strings.Lines(list) {
			path, dir, ok := strings.Cut(strings.TrimSpace(line), "\t")
			if !ok {
				continue
			}
			if i, ok := seen[path]; ok {
				comps[i].android = comps[i].android && t.android
				continue
			}
			text, err := licenseText(dir)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", path, err)
			}
			seen[path] = len(comps)
			comps = append(comps, component{name: path, android: t.android, text: text})
		}
	}
	slices.SortStableFunc(comps[1:], func(a, b component) int { return strings.Compare(a.name, b.name) })

	// One copy of each text, after the components that share it.
	var order []string
	names := map[string][]string{}
	for _, c := range comps {
		text := strings.TrimSpace(strings.ReplaceAll(c.text, "\r\n", "\n"))
		if _, ok := names[text]; !ok {
			order = append(order, text)
		}
		name := c.name
		if c.android {
			name += " (application Android seulement)"
		}
		names[text] = append(names[text], name)
	}
	var b bytes.Buffer
	b.WriteString(header)
	for _, text := range order {
		for _, n := range names[text] {
			fmt.Fprintf(&b, "\n-- %s", n)
		}
		fmt.Fprintf(&b, "\n\n%s\n", text)
	}
	return b.Bytes(), nil
}

// licenseText reads a module's license file.
func licenseText(dir string) (string, error) {
	for _, name := range []string{"LICENSE", "LICENSE.txt", "LICENSE.md", "LICENCE", "COPYING"} {
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err == nil {
			return string(b), nil
		}
		if !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
	}
	return "", fmt.Errorf("no license file in %s", dir)
}

// goCmd runs the go command in dir.
func goCmd(dir string, env []string, args ...string) (string, error) {
	cmd := exec.Command("go", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), env...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("go %s: %v: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return string(out), nil
}
