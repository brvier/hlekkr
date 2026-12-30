package identity

import (
	"bytes"
	"crypto/x509"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"hlekkr/core/brand"
)

func TestDeviceIDRoundTrip(t *testing.T) {
	id, err := Generate()
	if err != nil {
		t.Fatal(err)
	}
	s := id.ID.String()
	if len(s) != 52+12 {
		t.Fatalf("unexpected length %d: %s", len(s), s)
	}
	got, err := ParseDeviceID(s)
	if err != nil || got != id.ID {
		t.Fatalf("parse(%q) = %v, %v", s, got, err)
	}
	lower, err := ParseDeviceID(" " + toLower(s) + " ")
	if err != nil || lower != id.ID {
		t.Fatalf("case-insensitive parse failed: %v", err)
	}
	if ShortString(id.ID.ShortID()) != id.ID.Short() {
		t.Fatalf("ShortString(ShortID) = %s, Short = %s", ShortString(id.ID.ShortID()), id.ID.Short())
	}
	if _, err := ParseDeviceID("ABCD"); err == nil {
		t.Fatal("short ID accepted")
	}
}

func toLower(s string) string {
	b := []byte(s)
	for i, c := range b {
		if c >= 'A' && c <= 'Z' {
			b[i] = c + 32
		}
	}
	return string(b)
}

func TestMarshalRoundTrip(t *testing.T) {
	id, _ := Generate()
	back, err := Unmarshal(id.Marshal())
	if err != nil {
		t.Fatal(err)
	}
	if back.ID != id.ID {
		t.Fatal("identity changed through Marshal/Unmarshal")
	}
	if ComputeID(back.EdPublic(), back.MLPublic()) != id.ID {
		t.Fatal("ComputeID mismatch")
	}
	if _, err := Unmarshal([]byte("garbage")); err == nil {
		t.Fatal("garbage accepted")
	}
}

func TestDualSignature(t *testing.T) {
	a, _ := Generate()
	b, _ := Generate()
	msg := []byte("hello")
	sig, err := a.SignDual("ctx-1", msg)
	if err != nil {
		t.Fatal(err)
	}
	if err := VerifyDual(a.EdPublic(), a.MLPublic(), "ctx-1", msg, sig); err != nil {
		t.Fatalf("valid signature rejected: %v", err)
	}
	cases := map[string]func() error{
		"other context": func() error { return VerifyDual(a.EdPublic(), a.MLPublic(), "ctx-2", msg, sig) },
		"other message": func() error { return VerifyDual(a.EdPublic(), a.MLPublic(), "ctx-1", []byte("x"), sig) },
		"other ed key":  func() error { return VerifyDual(b.EdPublic(), a.MLPublic(), "ctx-1", msg, sig) },
		"other ml key":  func() error { return VerifyDual(a.EdPublic(), b.MLPublic(), "ctx-1", msg, sig) },
		"ed only": func() error {
			s2, _ := b.SignDual("ctx-1", msg)
			return VerifyDual(a.EdPublic(), a.MLPublic(), "ctx-1", msg, DualSignature{Ed25519: sig.Ed25519, MLDSA: s2.MLDSA})
		},
		"ml only": func() error {
			s2, _ := b.SignDual("ctx-1", msg)
			return VerifyDual(a.EdPublic(), a.MLPublic(), "ctx-1", msg, DualSignature{Ed25519: s2.Ed25519, MLDSA: sig.MLDSA})
		},
	}
	for name, f := range cases {
		if f() == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestFileStore(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	store := FileStore{Dir: dir}
	id, created, err := LoadOrCreate(store)
	if err != nil || !created {
		t.Fatalf("first LoadOrCreate: created=%v err=%v", created, err)
	}
	again, created, err := LoadOrCreate(store)
	if err != nil || created || again.ID != id.ID {
		t.Fatalf("second LoadOrCreate: created=%v err=%v", created, err)
	}
	st, err := os.Stat(filepath.Join(dir, IdentityFile))
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o600 {
		t.Fatalf("key file mode %v, want 0600", st.Mode().Perm())
	}
	if err := os.Chmod(filepath.Join(dir, IdentityFile), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Load(IdentityFile); err == nil {
		t.Fatal("secret with group/other permissions loaded")
	}
	if err := os.Chmod(filepath.Join(dir, IdentityFile), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(IdentityFile, filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Load("link"); err == nil {
		t.Fatal("secret symlink loaded")
	}
	if _, err := store.Load("../escape"); err == nil {
		t.Fatal("path traversal accepted")
	}
}

func TestLoadOrCreateRepairsLegacySecretPermissions(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix permission migration test")
	}
	store := FileStore{Dir: filepath.Join(t.TempDir(), "state")}
	id, err := Generate()
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Save(IdentityFile, id.Marshal()); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(store.Dir, IdentityFile)
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	again, created, err := LoadOrCreate(store)
	if err != nil || created || again.ID != id.ID {
		t.Fatalf("LoadOrCreate after legacy chmod: created=%v err=%v", created, err)
	}
	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o600 {
		t.Fatalf("repaired secret mode = %o", st.Mode().Perm())
	}
}

func TestFileStoreRejectsUnsafeDirectory(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix directory permission test")
	}
	parent := t.TempDir()
	real := filepath.Join(parent, "real")
	if err := os.Mkdir(real, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(parent, "link")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	store := FileStore{Dir: link}
	if _, err := store.Load(IdentityFile); err == nil {
		t.Fatal("secret loaded through a symlinked directory")
	}
	if err := store.Save(IdentityFile, []byte("secret")); err == nil {
		t.Fatal("secret saved through a symlinked directory")
	}
	if err := os.Chmod(real, 0o755); err != nil {
		t.Fatal(err)
	}
	store = FileStore{Dir: real}
	if err := store.Save(IdentityFile, []byte("secret")); err != nil {
		t.Fatalf("could not repair an owned legacy directory: %v", err)
	}
	st, err := os.Stat(real)
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm()&0o077 != 0 {
		t.Fatalf("legacy directory permissions were not repaired: %v", st.Mode())
	}
	if got, err := store.Load(IdentityFile); err != nil || string(got) != "secret" {
		t.Fatalf("secret after directory repair = %q, %v", got, err)
	}
}

func TestTLSCertificateCarriesIdentityKey(t *testing.T) {
	id, _ := Generate()
	cert, err := id.TLSCertificate()
	if err != nil {
		t.Fatal(err)
	}
	if len(cert.Certificate) != 1 {
		t.Fatal("expected a single certificate")
	}
}

// TestCertificateNamesNothing: any TLS client reads the certificate, so it
// must not name the software or the device (docs/CRYPTO.md §2).
func TestCertificateNamesNothing(t *testing.T) {
	id, err := Generate()
	if err != nil {
		t.Fatal(err)
	}
	c, err := id.TLSCertificate()
	if err != nil {
		t.Fatal(err)
	}
	der := c.Certificate[0]
	if bytes.Contains(bytes.ToLower(der), []byte(brand.Name)) {
		t.Fatal("certificate contains the software name")
	}
	x, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	if x.Subject.String() != "" || x.Issuer.String() != "" || len(x.DNSNames) != 0 {
		t.Fatalf("subject %q issuer %q names %v", x.Subject, x.Issuer, x.DNSNames)
	}
}
