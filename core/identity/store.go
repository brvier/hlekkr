package identity

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
)

// ErrNotFound is returned by SecretStore.Load for a missing secret.
var ErrNotFound = errors.New("secret not found")

// SecretStore persists small secrets (identity, folder keys). The Linux
// implementation is FileStore; Android provides one backed by the Keystore.
type SecretStore interface {
	Load(name string) ([]byte, error)
	Save(name string, data []byte) error
}

// FileStore stores each secret in its own 0600 file inside Dir (0700).
type FileStore struct {
	Dir string
}

func (s FileStore) path(name string) (string, error) {
	if name == "" || filepath.Base(name) != name || name[0] == '.' {
		return "", errors.New("secret store: invalid name")
	}
	return filepath.Join(s.Dir, name), nil
}

// Load reads a secret.
func (s FileStore) Load(name string) ([]byte, error) {
	p, err := s.path(name)
	if err != nil {
		return nil, err
	}
	st, err := os.Lstat(p)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if !st.Mode().IsRegular() || (runtime.GOOS != "windows" && st.Mode().Perm() != 0o600) {
		return nil, fmt.Errorf("secret store: %s is not a private regular file", p)
	}
	b, err := os.ReadFile(p)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, ErrNotFound
	}
	return b, err
}

// Save writes a secret atomically (temporary file, fsync, rename).
func (s FileStore) Save(name string, data []byte) error {
	p, err := s.path(name)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(s.Dir, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(s.Dir, ".tmp-"+name+"-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp) // no-op after a successful rename
	if err := f.Chmod(0o600); err != nil {
		f.Close()
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp, p); err != nil {
		return err
	}
	if d, err := os.Open(s.Dir); err == nil {
		d.Sync()
		d.Close()
	}
	return nil
}

// IdentityFile is the secret name of the device identity.
const IdentityFile = "identity.key"

// LoadOrCreate loads the identity from the store, or generates and saves a
// new one. created reports whether a new identity was generated.
func LoadOrCreate(store SecretStore) (id *Identity, created bool, err error) {
	b, err := store.Load(IdentityFile)
	switch {
	case err == nil:
		id, err = Unmarshal(b)
		return id, false, err
	case errors.Is(err, ErrNotFound):
		id, err = Generate()
		if err != nil {
			return nil, false, err
		}
		if err := store.Save(IdentityFile, id.Marshal()); err != nil {
			return nil, false, err
		}
		return id, true, nil
	default:
		return nil, false, err
	}
}
