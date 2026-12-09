package node

import (
	"path/filepath"
	"strings"

	"hlekkr/core/brand"
)

// reservedPath tells whether p is the reserved directory of the folder at
// root, or lies in it. The daemon writes there itself and nothing in it is
// synchronized: a change there is not worth a scan.
func reservedPath(root, p string) bool {
	rel, err := filepath.Rel(root, p)
	if err != nil {
		return true
	}
	return rel == brand.ReservedDir || strings.HasPrefix(rel, brand.ReservedDir+string(filepath.Separator))
}
