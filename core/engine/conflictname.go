package engine

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"path"
	"strings"
	"time"
	"unicode/utf8"

	"hlekkr/core/brand"
	"hlekkr/core/fsys"
	"hlekkr/core/identity"
	"hlekkr/core/protocol/pb"
)

const (
	// maxName is how long a name may be, in bytes, on every disk.
	maxName = 255
	// maxExt is how long an extension may be: past that, it is the end of a
	// sentence with a dot in it.
	maxExt = 16
	// maxCopyNames bounds the names tried for one conflict copy.
	maxCopyNames = 100
	// maxCopySuffix is what the longest of them add: ".conflict-", the author
	// and the date, "-", 8 digits of a digest, "-" and a number.
	maxCopySuffix = len(brand.ConflictMarker) + conflictSuffixLen + 1 + 8 + 1 + 2
)

// ConflictName returns the deterministic name of the conflict copy of a
// losing version: name.conflict-<author>-<YYYYMMDD-HHMMSS>.ext, using the
// losing version's author and modification time, so that every device that
// resolves the same conflict produces the same file.
func ConflictName(name string, loser *pb.FileInfo) string { return copyName(name, loser, "") }

// conflictNameAlt is the name of the conflict copy when ConflictName is taken
// by a file that holds something else (two conflicts of one author on a file
// whose date does not change, or a copy the user has edited): the same, with
// the start of the content's digest, so that every device still agrees.
func conflictNameAlt(name string, loser *pb.FileInfo) string {
	return copyName(name, loser, "-"+hex.EncodeToString(ContentDigest(loser)[:4]))
}

// conflictNameN is the i-th name tried for the conflict copy of loser.
func conflictNameN(name string, loser *pb.FileInfo, i int) string {
	switch i {
	case 0:
		return ConflictName(name, loser)
	case 1:
		return conflictNameAlt(name, loser)
	}
	return copyName(name, loser, fmt.Sprintf("-%x-%d", ContentDigest(loser)[:4], i))
}

func copyName(name string, loser *pb.FileInfo, more string) string {
	dir, base := path.Split(name)
	suffix := brand.ConflictMarker + identity.ShortString(loser.ModifiedBy) + "-" +
		time.Unix(0, loser.ModifiedNs).UTC().Format(stampLayout) + more
	stem, ext := splitExt(base)
	if len(stem)+len(suffix)+len(ext) > maxName {
		stem, ext = shortened(base)
	}
	return dir + stem + suffix + ext
}

func splitExt(base string) (stem, ext string) {
	ext = path.Ext(base)
	if len(ext) == len(base) { // ".bashrc": no extension
		return base, ""
	}
	return base[:len(base)-len(ext)], ext
}

// shortened returns what stands for base, a name too long for what a conflict
// copy adds to it: its start, and a digest of the whole, which tells it from
// other names with the same start and lets conflictOrigin find it again.
func shortened(base string) (stem, ext string) {
	stem, ext = splitExt(base)
	if len(ext) > maxExt {
		stem, ext = base, ""
	}
	digest := sha256.Sum256([]byte(base))
	id := "~" + hex.EncodeToString(digest[:4])
	n := min(len(stem), maxName-maxCopySuffix-len(id)-len(ext))
	for n > 0 && n < len(stem) && !utf8.RuneStart(stem[n]) {
		n--
	}
	return stem[:n] + id, ext
}

// IsConflictName reports whether name is that of a conflict copy.
func IsConflictName(name string) bool {
	if !strings.Contains(name, brand.ConflictMarker) { // for almost every name
		return false
	}
	_, _, err := splitConflictName(name)
	return err == nil
}

// conflictOrigin returns the name of the file that a conflict copy is a copy
// of. That of the copy of a very long name does not hold all of it: the file
// is looked for next to it. If it is gone, what is left of its name is
// returned.
func (f *Folder) conflictOrigin(name string) (string, error) {
	original, _, err := splitConflictName(name)
	if err != nil {
		return "", err
	}
	dir, short := path.Split(original)
	if !strings.Contains(short, "~") {
		return original, nil
	}
	entries, err := f.fs.ReadDir(parentOf(original))
	if partly := (*fsys.EntryError)(nil); err != nil && !errors.As(err, &partly) {
		return "", err
	}
	for _, e := range entries {
		if stem, ext := shortened(e.Name()); stem+ext == short {
			return dir + e.Name(), nil
		}
	}
	return original, nil
}
