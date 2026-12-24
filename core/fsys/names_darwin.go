//go:build darwin

package fsys

import (
	"io/fs"
	"os"
	"path/filepath"

	"golang.org/x/text/unicode/norm"
)

// composedInfo is a file described under the composed form of its name.
type composedInfo struct {
	fs.FileInfo
	name string
}

func (c composedInfo) Name() string { return c.name }

// composed returns info, an entry of dir, under the composed form (NFC) of
// its name, the one the index and the protocol use (SPEC.md §7).
// Applications on a Mac often write accented names decomposed; its own
// filesystems find the same file under both forms, so nothing on the disk
// is renamed (docs/DECISIONS.md D67). Where the composed name does not lead
// to this very file (a network or foreign disk that tells the forms apart),
// the name stays as it is, and the scan reports it.
func composed(dir string, info fs.FileInfo) fs.FileInfo {
	name := info.Name()
	if norm.NFC.IsNormalString(name) {
		return info
	}
	nfc := norm.NFC.String(name)
	same, err := os.Lstat(filepath.Join(dir, nfc))
	if err != nil || !os.SameFile(info, same) {
		return info
	}
	return composedInfo{FileInfo: info, name: nfc}
}
