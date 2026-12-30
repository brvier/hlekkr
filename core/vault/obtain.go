package vault

import (
	"slices"

	"hlekkr/core/identity"
)

const needPage = 100

// Obtainable reports whether one of devices, those the vault is exchanged
// with now, has an entry the vault needs and may give its blocks.
func (f *Folder) Obtainable(devices []identity.DeviceID) (bool, error) {
	for after := []byte(nil); ; {
		page, err := f.store.Needs(after, needPage)
		if err != nil || len(page) == 0 {
			return false, err
		}
		for _, n := range page {
			after = n.FileID
			if slices.ContainsFunc(n.Candidates, func(c Candidate) bool {
				return slices.Contains(devices, c.Device) && f.allowed(c)
			}) {
				return true, nil
			}
		}
	}
}

// Changes counts what was written since the store was opened (index.Changes).
func (s *Store) Changes() (int64, error) {
	var n int64
	err := s.db.QueryRow(`SELECT total_changes()`).Scan(&n)
	return n, err
}
