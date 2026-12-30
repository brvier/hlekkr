package engine

import (
	"errors"
	"fmt"
	"runtime"
	"strings"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"

	"hlekkr/core/fsys"
)

// checkName reports why a name found on the disk cannot be synchronized, nil
// if it can: the other devices would reject its entry (ValidateRemote).
func checkName(name string) error {
	switch {
	case !utf8.ValidString(name) || !norm.NFC.IsNormalString(name):
		return errors.New("name is not valid NFC Unicode, not synchronized")
	case strings.Contains(name, `\`):
		return errors.New(`name contains a backslash (\), not synchronized`)
	case !fsys.ValidName(name):
		return errors.New("invalid name, not synchronized")
	}
	return nil
}

// checkTarget is checkName for the target of a link.
func checkTarget(target string) error {
	if target == "" || !utf8.ValidString(target) || strings.ContainsRune(target, 0) {
		return errors.New("the target of this link is not valid Unicode, not synchronized")
	}
	return nil
}

// refusedChars are characters the filesystem of this platform refuses in a
// name: Android's shared storage refuses those of FAT. A remote entry with
// one is reported at once, before its blocks are downloaded, instead of
// failing once in place (on mobile data, after the whole download).
var refusedChars = platformRefusedChars()

func platformRefusedChars() string {
	if runtime.GOOS == "android" {
		return `"*:<>?\|`
	}
	return ""
}

func refusedName(name string) error {
	if refusedChars == "" {
		return nil
	}
	if i := strings.IndexAny(name, refusedChars); i >= 0 {
		return fmt.Errorf("name not allowed on this device's storage: %q is refused (as are %s)",
			name[i:i+1], strings.Join(strings.Split(refusedChars, ""), " "))
	}
	return nil
}
