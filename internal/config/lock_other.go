//go:build !unix || solaris || aix

package config

import (
	"errors"
	"fmt"
	"os"
)

// lockPath is the fallback instance lock for platforms without flock(2) (Windows, Plan 9, wasm): create the
// lock file exclusively. The kernel refuses a second create while the file exists, which gives the same
// single-writer guarantee for cooperating processes. A lock file left behind by a killed process has to be
// deleted by hand; its contents name the PID that held it.
func lockPath(path string) (func() error, error) {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		if errors.Is(err, os.ErrExist) {
			return nil, ErrLocked
		}
		return nil, fmt.Errorf("config: open lock file: %w", err)
	}
	writePID(f)
	if err := f.Close(); err != nil {
		_ = os.Remove(path)
		return nil, fmt.Errorf("config: write lock file %s: %w", path, err)
	}
	released := false
	return func() error {
		if released {
			return nil
		}
		released = true
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("config: remove lock file %s: %w", path, err)
		}
		return nil
	}, nil
}
