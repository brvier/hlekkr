package engine

import "errors"

// ErrNoAccess means the system hides part of the folder from this process:
// Android, without the permission to see every file, lists only those the app
// created itself, and reports no error. A file that is not seen is not gone:
// nothing is scanned, received or deleted until the access is back.
var ErrNoAccess = errors.New("the system no longer shows this app all the files of this folder")

// SetAccess gives the folder the function that tells whether the system shows
// all it holds, asked each time the folder is about to be used. It is set
// before Init.
func (f *Folder) SetAccess(fn func() bool) { f.access = fn }

func (f *Folder) checkAccess() error {
	if f.access == nil || f.access() {
		return nil
	}
	return ErrNoAccess
}
