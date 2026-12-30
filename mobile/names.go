package mobile

import "hlekkr/core/engine"

// StorageName makes a directory name that the phone's storage accepts out
// of a folder's label. A name it returns unchanged is one the storage
// accepts.
func StorageName(label string) string { return engine.StorageName(label) }
