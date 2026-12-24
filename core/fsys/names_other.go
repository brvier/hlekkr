//go:build !darwin

package fsys

import "io/fs"

// composed: elsewhere the two Unicode forms of a name are two files.
func composed(_ string, info fs.FileInfo) fs.FileInfo { return info }
