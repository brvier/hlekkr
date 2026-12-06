//go:build !linux

package tui

import (
	"errors"
	"os"
)

// Run is only written for Linux terminals.
func Run(c API, in, out *os.File) error {
	return errors.New("ui : interface en terminal disponible sous Linux seulement")
}
