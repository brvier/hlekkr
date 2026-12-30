package identity

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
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
	return s.write(name, data, securefs.WriteFileAtomic)
}

// Create is Save for a secret that must not exist yet (fs.ErrExist if it
// does, whoever wrote it in between).
func (s FileStore) Create(name string, data []byte) error {
	return s.write(name, data, securefs.CreateFileAtomic)
}

func (s FileStore) write(name string, data []byte, write func(*os.Root, string, []byte) error) error {
	if _, err := s.path(name); err != nil {
		return err
	}
	root, err := securefs.OpenDirRepair(s.Dir, true)
	if err != nil {
		return err
	}
	defer root.Close()
	return write(root, name, data)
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
// new one. created reports whether a new identity was generated. Two
// processes that find none at the same time end up with the same: the second
// to save its own reads the one of the first.
func LoadOrCreate(store SecretStore) (id *Identity, created bool, err error) {
	id, err = load(store)
	if !errors.Is(err, ErrNotFound) {
		return id, false, err
	}
	if id, err = Generate(); err != nil {
		return nil, false, err
	}
	save := store.Save
	if s, ok := store.(interface{ Create(string, []byte) error }); ok {
		save = s.Create
	}
	err = save(IdentityFile, id.Marshal())
	if errors.Is(err, fs.ErrExist) {
		id, err = load(store)
		return id, false, err
	}
	if err != nil {
		return nil, false, err
	}
	return id, true, nil
}

func load(store SecretStore) (*Identity, error) {
	b, err := LoadWithRepair(store, IdentityFile)
	if err != nil {
		return nil, err
	}
	return Unmarshal(b)
}
