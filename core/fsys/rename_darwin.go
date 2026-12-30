package fsys

import "golang.org/x/sys/unix"

func renameNoReplace(oldpath, newpath string) error {
	return unix.RenamexNp(oldpath, newpath, unix.RENAME_EXCL)
}

func exchange(a, b string) error { return unix.RenamexNp(a, b, unix.RENAME_SWAP) }
