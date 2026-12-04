package engine

import (
	"fmt"
	"runtime"
	"strings"
)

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
