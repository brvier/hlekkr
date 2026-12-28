package identity

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path/filepath"

	"hlekkr/internal/securefs"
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

// Load reads a secret through an open directory descriptor. Both the name
// and the opened file are checked, so a symlink or a substitution cannot be
// used to read a file outside the secret store.
func (s FileStore) Load(name string) ([]byte, error) {
	if _, err := s.path(name); err != nil {
		return nil, err
	}
	root, err := securefs.OpenDirRepair(s.Dir, false)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	defer root.Close()
	f, err := securefs.OpenRegular(root, name, true)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("secret store: %s: %w", name, err)
	}
	defer f.Close()
	b, err := io.ReadAll(f)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, ErrNotFound
	}
	return b, err
}

// Save writes a secret atomically through the same directory descriptor used
// for validation: temporary file, fsync, then rename within that directory.
func (s FileStore) Save(name string, data []byte) error {
	if _, err := s.path(name); err != nil {
		return err
	}
	root, err := securefs.OpenDirRepair(s.Dir, true)
	if err != nil {
		return err
	}
	defer root.Close()
	return securefs.WriteFileAtomic(root, name, data)
}

// Repair makes an owned legacy regular file private. The strict Load path
// still rejects it; this method is used only by LoadWithRepair during daemon
// migration. The descriptor checks prevent repairing a symlink or another
// user's file.
func (s FileStore) Repair(name string) error {
	if _, err := s.path(name); err != nil {
		return err
	}
	root, err := securefs.OpenDirRepair(s.Dir, false)
	if err != nil {
		return err
	}
	defer root.Close()
	f, err := securefs.OpenRegular(root, name, false)
	if err != nil {
		return err
	}
	if err := f.Chmod(0o600); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// LoadWithRepair loads a secret strictly, with a one-time migration for an
// owned legacy file whose permissions are too broad. Stores without Repair
// retain the original error.
func LoadWithRepair(store SecretStore, name string) ([]byte, error) {
	b, err := store.Load(name)
	if !errors.Is(err, securefs.ErrInsecurePermissions) {
		return b, err
	}
	repairer, ok := store.(interface{ Repair(string) error })
	if !ok {
		return nil, err
	}
	if err := repairer.Repair(name); err != nil {
		return nil, err
	}
	return store.Load(name)
}

// IdentityFile is the secret name of the device identity.
const IdentityFile = "identity.key"

// LoadOrCreate loads the identity from the store, or generates and saves a
// new one. created reports whether a new identity was generated.
func LoadOrCreate(store SecretStore) (id *Identity, created bool, err error) {
	b, err := LoadWithRepair(store, IdentityFile)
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
