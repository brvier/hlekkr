package node

import (
	"errors"
	"os"
	"os/exec"
	"strings"
	"testing"
)

// TestIDsOnADiskThatIgnoresCase is TestIDsThatDifferByCase on a disk that
// ignores case, as that of a Mac does. Linux makes one in memory, in a mount
// namespace of its own.
func TestIDsOnADiskThatIgnoresCase(t *testing.T) {
	const script = `mount -t tmpfs -o casefold,mode=700 disk "$1" && mkdir "$1/d" && chattr +F "$1/d" || exit 77
TMPDIR="$1/d" exec "$2" -test.run '^TestIDsThatDifferByCase$' -test.count 1 -test.v`
	out, err := exec.Command("unshare", "-rm", "sh", "-c", script, "sh", t.TempDir(), os.Args[0]).CombinedOutput()
	var exit *exec.ExitError
	switch {
	case errors.As(err, &exit) && !strings.Contains(string(out), "=== RUN"), errors.Is(err, exec.ErrNotFound):
		t.Skipf("no such disk here: %v %s", err, out)
	case err != nil:
		t.Fatalf("%v\n%s", err, out)
	case !strings.Contains(string(out), "ignores case: true"):
		t.Fatalf("not on such a disk:\n%s", out)
	}
}
