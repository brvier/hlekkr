//go:build !darwin && (!linux || android)

package fsys

import (
	"errors"
	"os"
)

func syncFile(f *os.File) error { return f.Sync() }

func syncAll(*os.File) error { return errors.ErrUnsupported }

func writeError(*os.File) error { return nil } // it completes syncAll
