package engine

import (
	"errors"
	"fmt"
	"path"
	"strings"

	"golang.org/x/text/unicode/norm"

	"hlekkr/core/brand"
)

func isReserved(name string) bool {
	return name == brand.ReservedDir || strings.HasPrefix(name, brand.ReservedDir+"/")
}

// isMediaStoreTemp reports whether base is a file Android's media store keeps
// out of sight: a photo still being written (".pending-<expiry>-<name>"),
// renamed once complete, or one in the trash (".trashed-<expiry>-<name>").
func isMediaStoreTemp(base string) bool {
	rest, ok := strings.CutPrefix(base, ".pending-")
	if !ok {
		rest, ok = strings.CutPrefix(base, ".trashed-")
	}
	if !ok {
		return false
	}
	digits, _, ok := strings.Cut(rest, "-")
	return ok && digits != "" && strings.Trim(digits, "0123456789") == ""
}

// macNames are the files and directories macOS leaves in the folders it shows
// and at the root of the disks it mounts: the view of a folder in the Finder,
// its translated name and its icon, the search index, the trash, the journal
// of changes, the versions of documents.
var macNames = map[string]bool{
	".DS_Store": true, ".localized": true, "Icon\r": true,
	".Spotlight-V100": true, ".Trashes": true, ".fseventsd": true,
	".TemporaryItems": true, ".DocumentRevisions-V100": true,
}

// isMacMetadata reports whether base is one of them, or the companion file
// ("._<name>") where macOS keeps a file's attributes on a disk that has no
// place for them.
func isMacMetadata(base string) bool {
	return macNames[base] || strings.HasPrefix(base, "._") && len(base) > 2
}

// anyElements is the pattern element that stands for any number of names.
const anyElements = "**"

// pattern is an exclusion pattern, an element for each name of a path from
// the root of the folder.
type pattern []string

// covers reports whether the pattern names the path parts leads to, or a
// directory above it: what a directory holds is excluded with it.
func (p pattern) covers(parts []string) bool {
	// The last "**" met takes one more name each time what follows it does
	// not match; the ones before it need not change.
	i, any, taken := 0, -1, 0
	for j := 0; j < len(parts); {
		switch {
		case i == len(p):
			return true
		case p[i] == anyElements:
			any, taken = i, j
			i++
		case matches(p[i], parts[j]):
			i++
			j++
		case any >= 0:
			taken++
			i, j = any+1, taken
		default:
			return false
		}
	}
	for i < len(p) && p[i] == anyElements {
		i++
	}
	return i == len(p)
}

func matches(elem, name string) bool {
	ok, _ := path.Match(elem, name)
	return ok
}

// ignored reports whether name is not synchronized on this device: the scan,
// the decisions, the pull and the blocks served to the others all ask it.
func (f *Folder) ignored(name string) bool { return isReserved(name) || f.excludes.cover(name) }

// Excluded reports whether name, or a directory above it, is excluded on this
// device: it is neither announced nor received here.
func (f *Folder) Excluded(name string) bool { return f.ignored(name) }

// patterns are the exclusion patterns of a folder.
type patterns []pattern

func (ps patterns) cover(name string) bool {
	parts := strings.Split(norm.NFC.String(name), "/")
	for _, part := range parts {
		if isMacMetadata(part) || isMediaStoreTemp(part) {
			return true
		}
	}
	for _, p := range ps {
		if p.covers(parts) {
			return true
		}
	}
	return false
}

// parsePatterns reads the exclusion patterns of a folder. Those that cannot
// be used are left out and reported.
func parsePatterns(list []string) (patterns, error) {
	var ps patterns
	var errs []error
	for _, s := range list {
		p, err := parsePattern(s)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		ps = append(ps, p)
	}
	return ps, errors.Join(errs...)
}

// CheckPattern reports why an exclusion pattern cannot be used, nil if it
// can. A pattern is one of:
//
//   - a name, "*.log" or "node_modules", for what is called so anywhere in the
//     folder;
//   - a path from the root of the folder, "src/build" or "/build" ("/" says it
//     for a single name), where "**" stands for any number of directories.
//
// Each name is a glob (path.Match). A directory is excluded with all it
// holds; a "/" at the end changes nothing. What other tools write otherwise
// is refused rather than understood as something else.
//
// A folder whose configuration has such a pattern is not synchronized until it
// is corrected, and says so (Init): what the user wanted to keep here would
// leave otherwise.
func CheckPattern(s string) error {
	_, err := parsePattern(s)
	return err
}

func parsePattern(s string) (pattern, error) {
	fail := func(why string) (pattern, error) {
		return nil, fmt.Errorf("exclusion pattern %q: %s", s, why)
	}
	// The names of the index are composed (SPEC.md §7).
	rest := strings.TrimRight(norm.NFC.String(s), "/")
	rest, anchored := strings.CutPrefix(rest, "/")
	switch {
	case rest == "":
		return fail("it is empty")
	case strings.HasPrefix(s, "!"):
		return fail(`exceptions are not supported (a name that starts with "!" is written "\!")`)
	case strings.HasPrefix(s, "#") && !(len(s) > 1 && strings.HasSuffix(s, "#")):
		// "#*#" stays: the files Emacs saves on its own.
		return fail(`comments are not supported (a name that starts with "#" is written "\#")`)
	case strings.HasPrefix(s, "(?"):
		return fail(`options "(?...)" are not supported`)
	}
	var p pattern
	if !anchored && !strings.Contains(rest, "/") {
		p = append(p, anyElements)
	}
	for elem := range strings.SplitSeq(rest, "/") {
		if why := unusable(elem); why != "" {
			return fail(why)
		}
		p = append(p, elem)
	}
	return p, nil
}

// unusable says what is wrong with an element of a pattern, "" if nothing is.
func unusable(elem string) string {
	switch elem {
	case "":
		return "a name is empty"
	case ".", "..":
		return fmt.Sprintf("%q leads nowhere: paths start at the root of the folder", elem)
	}
	if _, err := path.Match(elem, ""); err != nil {
		return err.Error()
	}
	inClass, inBraces := false, false
	for i := 0; i < len(elem); i++ {
		switch c := elem[i]; {
		case c == '\\':
			i++ // path.Match has checked that something follows
			if !strings.ContainsRune(`*?[]\!#{}(),-^ `, rune(elem[i])) {
				return `names are separated by "/", and "\" only comes before a special character`
			}
		case inClass:
			inClass = c != ']'
		case c == '[':
			if inClass = true; strings.HasPrefix(elem[i:], "[!") {
				return `a class of all characters but some is written "[^...]"`
			}
		case c == '{':
			inBraces = true
		case c == '}':
			inBraces = false
		case c == ',' && inBraces:
			return `"{a,b}" is not supported: write one pattern for each`
		}
	}
	return ""
}
