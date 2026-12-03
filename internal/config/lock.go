package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// LockFile is the instance lock file name inside Paths.Data.
const LockFile = "smush.lock"

// ErrLocked reports that another smush server already holds the data directory.
var ErrLocked = errors.New("another smush server is using this data directory")

// Lock acquires the exclusive single-writer lock for p (S-02) and returns its release function. The caller
// must call release (deferred) to free the directory for the next start.
func Lock(p Paths) (release func() error, err error) {
	if err := os.MkdirAll(p.Data, 0700); err != nil {
		return nil, fmt.Errorf("config: create %s: %w", p.Data, err)
	}
	return lockPath(filepath.Join(p.Data, LockFile))
}

func writePID(f *os.File) {
	_, _ = fmt.Fprintf(f, "%d\n", os.Getpid())
}
