//go:build !linux && !darwin

package tui

import (
	"errors"
	"os"
)

// Run is only written for Linux and macOS terminals.
func Run(c API, in, out *os.File) error {
	return errors.New("ui : interface en terminal disponible sous Linux et macOS seulement")
}
