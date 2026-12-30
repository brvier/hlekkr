package engine

import (
	"runtime"
	"testing"
)

// TestStorageName: on a phone, a folder named elsewhere gets a directory
// name that Android accepts; on a computer it keeps its own.
func TestStorageName(t *testing.T) {
	old := refusedChars
	t.Cleanup(func() { refusedChars = old })
	for _, tc := range []struct{ label, phone, computer string }{
		{"Projets: 2026", "Projets_ 2026", "Projets: 2026"},
		{`a"b*c:d<e>f?g\h|i`, "a_b_c_d_e_f_g_h_i", `a"b*c:d<e>f?g\h|i`},
		{"Musique/Live", "Musique_Live", "Musique_Live"},
		{"tab\tbell\x07del\x7f", "tab_bell_del_", "tab\tbell\x07del\x7f"},
		{"Etc...", "Etc___", "Etc..."},
		{"Divers ", "Divers_", "Divers "},
		{"..", "__", ".."},
		{"Été à la mer", "Été à la mer", "Été à la mer"},
		{"", "", ""},
	} {
		refusedChars = `"*:<>?\|`
		if got := StorageName(tc.label); got != tc.phone {
			t.Errorf("on a phone, %q: %q, want %q", tc.label, got, tc.phone)
		} else if again := StorageName(got); again != got {
			t.Errorf("on a phone, %q: %q, then %q", tc.label, got, again)
		} else if refusedName(got) != nil {
			t.Errorf("on a phone, %q: %q is refused by the scan", tc.label, got)
		}
		refusedChars = ""
		if got := StorageName(tc.label); got != tc.computer {
			t.Errorf("on a computer, %q: %q, want %q", tc.label, got, tc.computer)
		}
	}
	if runtime.GOOS != "android" && old != "" {
		t.Errorf("characters refused on %s: %q", runtime.GOOS, old)
	}
}
