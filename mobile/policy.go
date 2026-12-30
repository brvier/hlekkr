package mobile

import (
	"hlekkr/core/config"
	"hlekkr/core/engine"
)

// BackgroundPolicy tells the app which wakes to arm (SPEC.md §10): "none"
// when no folder exchanges anything, "unmetered" when those that do all wait
// for an unmetered network, "any" otherwise.
func (c *Core) BackgroundPolicy() string { return backgroundPolicy(c.n.Config().Folders) }

// backgroundPolicy reads the configuration and not the state of the folders:
// one that could not be opened, or that is in error, is to be tried again.
func backgroundPolicy(folders []config.Folder) string {
	policy := "none"
	for _, f := range folders {
		switch {
		case len(f.Devices) == 0 || f.Paused || f.Type == engine.Vault.String():
		case f.WiFiOnly():
			policy = "unmetered"
		default:
			return "any"
		}
	}
	return policy
}
