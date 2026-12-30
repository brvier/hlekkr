package engine

import "strings"

// StorageName makes one directory name out of a folder's label: what this
// device's storage refuses in a name becomes "_". Android refuses there more
// than the devices that named the folder, and a directory it did create
// under such a name takes no file.
func StorageName(label string) string {
	name := strings.Map(func(r rune) rune {
		if r == '/' || refusedChars != "" && (r < ' ' || r == 0x7f || strings.ContainsRune(refusedChars, r)) {
			return '_'
		}
		return r
	}, label)
	if refusedChars == "" {
		return name
	}
	// A memory card drops the dots and spaces at the end of a name.
	kept := strings.TrimRight(name, ". ")
	return kept + strings.Repeat("_", len(name)-len(kept))
}
