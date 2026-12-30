package config

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// TestVaultIsSharedWithTrustedDevicesOnly: a node keeps a vault for the
// trusted devices of the folder; two untrusted nodes never exchange anything
// (SPEC.md §14).
func TestVaultIsSharedWithTrustedDevicesOnly(t *testing.T) {
	peer := testID(t, "p")
	load := func(trust, folder string) error {
		path := filepath.Join(t.TempDir(), "config.toml")
		src := "[[peers]]\nid = \"" + peer + "\"\ntrust = \"" + trust + "\"\n" +
			"[[folders]]\nid = \"a\"\n" + folder + "\ndevices = [\"" + peer + "\"]\n"
		if err := os.WriteFile(path, []byte(src), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := Load(path)
		return err
	}
	const vault, plain = `type = "vault"`, `path = "/tmp/a"`
	if err := load("untrusted", vault); !errors.Is(err, ErrVaultUntrusted) {
		t.Errorf("a vault shared with an untrusted node: %v", err)
	}
	if err := load("trusted", vault); err != nil {
		t.Errorf("a vault shared with a trusted device: %v", err)
	}
	if err := load("untrusted", plain); err != nil {
		t.Errorf("a folder kept by an untrusted node: %v", err)
	}
}
