package main

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
)

// maxLog is the size from which a log is set aside when the daemon starts.
const maxLog = 10 << 20

// openLog opens the log for a daemon whose starter writes none for it: the
// agent inside the macOS application, which cannot name the home directory
// (docs/DECISIONS.md D241). A crash of the program is written there too. A
// log grown large is kept once, as "<name>.old".
func openLog(name string) (*os.File, error) {
	if rest, ok := strings.CutPrefix(name, "~/"); ok {
		home, err := os.UserHomeDir()
		if err != nil {
			return nil, err
		}
		name = filepath.Join(home, rest)
	}
	if err := os.MkdirAll(filepath.Dir(name), 0o700); err != nil {
		return nil, err
	}
	st, err := os.Stat(name)
	switch {
	case err == nil && st.Size() > maxLog:
		if err := os.Rename(name, name+".old"); err != nil {
			return nil, err
		}
	case err != nil && !errors.Is(err, fs.ErrNotExist):
		return nil, err
	}
	f, err := os.OpenFile(name, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, err
	}
	if err := debug.SetCrashOutput(f, debug.CrashOptions{}); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}
