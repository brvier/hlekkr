package e2e

import (
	"strings"
	"testing"
)

// TestFaultsAreSeenInALog: what a broken daemon leaves in its log fails the
// test that ran it; what a healthy one writes does not.
func TestFaultsAreSeenInALog(t *testing.T) {
	const healthy = `time=2026-01-01T00:00:00.000+01:00 level=INFO msg=started version=dev
time=2026-01-01T00:00:01.000+01:00 level=WARN msg="public address check failed" err="fatal"
`
	if f := faultIn(healthy); f != "" {
		t.Errorf("seen in a healthy log: %s", f)
	}
	for _, fault := range []string{
		"==================\nWARNING: DATA RACE\nRead at 0x00c000 by goroutine 7:\n  main.run()\n",
		"panic: runtime error: index out of range [1] with length 1\n\ngoroutine 1 [running]:\nmain.main()\n",
		"2026/01/01 00:00:02 http: panic serving @: boom\ngoroutine 12 [running]:\n",
		"fatal error: concurrent map writes\n\ngoroutine 9 [running]:\n",
	} {
		first, _, _ := strings.Cut(strings.TrimPrefix(fault, "==================\n"), "\n")
		if f := faultIn(healthy + fault); !strings.HasPrefix(f, first) || strings.Contains(f, "started") {
			t.Errorf("of %q, only %q is seen", first, f)
		}
	}
}
