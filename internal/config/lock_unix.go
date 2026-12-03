//go:build unix && !solaris && !aix

package config

import (
	"fmt"
	"os"
	"syscall"
)

// lockPath takes an advisory exclusive lock on path using flock(2), which is held by the open file
// description: a second Lock call in the same process, or one from another process, fails with ErrLocked.
// The lock is released by the OS when the descriptor is closed, including on a crash.
func lockPath(path string) (func() error, error) {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0600)
	if err != nil {
		return nil, fmt.Errorf("config: open lock file: %w", err)
	}
	if err := f.Chmod(0600); err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("config: chmod lock file: %w", err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		if err == syscall.EWOULDBLOCK || err == syscall.EAGAIN {
			return nil, ErrLocked
		}
		return nil, fmt.Errorf("config: lock %s: %w", path, err)
	}
	if err := f.Truncate(0); err == nil {
		writePID(f)
	}
	released := false
	return func() error {
		if released {
			return nil
		}
		released = true
		// Close releases the lock; unlock explicitly so a failed close is still reported.
		ugo := syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		cf := f.Close()
		switch {
		case ugo != nil:
			return fmt.Errorf("config: unlock %s: %w", path, ugo)
		case cf != nil:
			return fmt.Errorf("config: close lock file %s: %w", path, cf)
		}
		return nil
	}, nil
}
