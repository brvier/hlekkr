// Package sim is the multi-node simulation bench (SPEC.md §12, phase 1):
// several devices share a folder, random user operations, network
// partitions and crashes (including in the middle of a download) are
// injected, and after healing every device must converge without losing
// any content.
package sim

import (
	"fmt"
	"io/fs"
	"os"
	"strings"
	"sync"

	"hlekkr/core/brand"
	"hlekkr/core/fsys"
)

// GuardFS wraps the filesystem the engine uses and records every operation
// that could destroy user data outside the reserved directory: the engine
// may only move such data to the trash.
type GuardFS struct {
	fsys.FS
	mu         sync.Mutex
	violations []string
}

func reserved(name string) bool {
	return name == brand.ReservedDir || strings.HasPrefix(name, brand.ReservedDir+"/")
}

func (g *GuardFS) violate(format string, args ...any) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.violations = append(g.violations, fmt.Sprintf(format, args...))
}

// Violations returns the recorded violations.
func (g *GuardFS) Violations() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]string(nil), g.violations...)
}

func (g *GuardFS) OpenFile(name string, flag int, perm fs.FileMode) (fsys.File, error) {
	if !reserved(name) && flag&(os.O_WRONLY|os.O_RDWR|os.O_TRUNC|os.O_CREATE) != 0 {
		g.violate("write-open of user file %s", name)
	}
	return g.FS.OpenFile(name, flag, perm)
}

func (g *GuardFS) Remove(name string) error {
	if !reserved(name) {
		if st, err := g.FS.Lstat(name); err == nil && !st.IsDir() {
			g.violate("remove of user file %s", name)
		}
	}
	return g.FS.Remove(name)
}

func (g *GuardFS) RemoveAll(name string) error {
	if !reserved(name) {
		g.violate("removeall of %s", name)
	}
	return g.FS.RemoveAll(name)
}

func (g *GuardFS) Rename(oldname, newname string) error {
	if !reserved(newname) {
		if st, err := g.FS.Lstat(newname); err == nil && !st.IsDir() {
			g.violate("rename %s over existing user file %s", oldname, newname)
		}
	}
	return g.FS.Rename(oldname, newname)
}
