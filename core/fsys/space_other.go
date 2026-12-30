//go:build !linux && !darwin

package fsys

import "errors"

func (b *BasicFS) Space() (free, total int64, err error) { return 0, 0, errors.ErrUnsupported }
