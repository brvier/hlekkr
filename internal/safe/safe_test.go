package safe

import (
	"os/exec"
	"testing"
)

func TestText(t *testing.T) {
	for in, want := range map[string]string{
		"Été 2026 文件":                "Été 2026 文件",
		"vps\x1b]52;c;QQ==\x07":      "vps?]52;c;QQ==?",
		"a\nÉtat : à jour\r\tb":      "a?État : à jour??b",
		"\u009b2J\u0085":             "?2J?",
		"photo\u202egpj.exe\u2066":   "photo?gpj.exe?",
		"caf\xe9":                    "caf\ufffd",
		"\u200e\u200f\u061c\x7f\x00": "?????",
	} {
		if got := Text(in); got != want {
			t.Errorf("Text(%q) = %q, want %q", in, got, want)
		}
	}
}

// TestShellWord: a shell gives back each word as it was.
func TestShellWord(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no shell")
	}
	for _, s := range []string{"a", "", "d'identité.pdf", "''", "a'$(echo pwned)'b", "`id`", "$HOME", "- x", `\'`, "a b\tc", "*?[", "!!"} {
		out, err := exec.Command(sh, "-c", "printf %s "+ShellWord(s)).Output()
		if err != nil || string(out) != s {
			t.Errorf("ShellWord(%q) = %s: the shell reads %q (%v)", s, ShellWord(s), out, err)
		}
	}
}
