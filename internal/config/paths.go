// Package config resolves Smush's on-disk layout (S-01, S-02), loads the non-secret server configuration
// file and provides the single-writer instance lock.
package config

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// Paths are the three absolute directories a Smush instance uses. Cache holds only rebuildable data: deleting
// it must never remove enrollment or application state (S-02).
type Paths struct {
	Config string
	Data   string
	Cache  string
}

// EnvHome overrides the whole layout: when set (or when ResolvePaths is given a non-empty home) the instance
// keeps everything under <home>/{config,data,cache}. Used by containers and tests.
const EnvHome = "SMUSH_HOME"

func getenv(key string) string { return os.Getenv(key) }

func userHomeDir() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("config: cannot resolve the user home directory, set %s: %w", EnvHome, err)
	}
	return home, nil
}

// ResolvePaths returns the instance directories for home (an explicit SMUSH_HOME value; empty falls back to
// the environment and then to the platform default locations).
func ResolvePaths(home string) (Paths, error) {
	return resolvePaths(runtime.GOOS, home)
}

// resolvePaths is the testable core: goos lets cross-platform layouts be exercised on one host.
func resolvePaths(goos, home string) (Paths, error) {
	if home == "" {
		home = getenv(EnvHome)
	}
	if home != "" {
		h, err := expandHome(home)
		if err != nil {
			return Paths{}, err
		}
		return Paths{
			Config: filepath.Join(h, "config"),
			Data:   filepath.Join(h, "data"),
			Cache:  filepath.Join(h, "cache"),
		}, nil
	}

	switch goos {
	case "darwin":
		h, err := userHomeDir()
		if err != nil {
			return Paths{}, err
		}
		base := filepath.Join(h, "Library", "Application Support", "Smush")
		return Paths{
			Config: filepath.Join(base, "config"),
			Data:   filepath.Join(base, "data"),
			Cache:  filepath.Join(h, "Library", "Caches", "Smush"),
		}, nil
	case "windows":
		appData := firstEnv("AppData")
		local := firstEnv("LocalAppData")
		if appData == "" || local == "" {
			h, err := userHomeDir()
			if err != nil {
				return Paths{}, err
			}
			if appData == "" {
				appData = filepath.Join(h, "AppData", "Roaming")
			}
			if local == "" {
				local = filepath.Join(h, "AppData", "Local")
			}
		}
		return Paths{
			Config: filepath.Join(appData, "Smush", "config"),
			Data:   filepath.Join(local, "Smush", "data"),
			Cache:  filepath.Join(local, "Smush", "cache"),
		}, nil
	default: // Linux and other Unix: XDG Base Directory specification
		h, err := userHomeDir()
		if err != nil {
			return Paths{}, err
		}
		return Paths{
			Config: xdg(getenv("XDG_CONFIG_HOME"), filepath.Join(h, ".config"), "smush"),
			Data:   xdg(getenv("XDG_DATA_HOME"), filepath.Join(h, ".local", "share"), "smush"),
			Cache:  xdg(getenv("XDG_CACHE_HOME"), filepath.Join(h, ".cache"), "smush"),
		}, nil
	}
}

func firstEnv(keys ...string) string {
	for _, k := range keys {
		if v := getenv(k); v != "" {
			return v
		}
	}
	return ""
}

// xdg returns the XDG directory for dir, falling back to <defaultRoot>/name when unset or relative
// (the specification requires absolute paths, so a relative value is ignored).
func xdg(dir, defaultRoot, name string) string {
	if filepath.IsAbs(dir) {
		return filepath.Join(dir, name)
	}
	return filepath.Join(defaultRoot, name)
}

// expandHome makes path absolute and resolves a leading ~ / ~/ using the user home directory.
func expandHome(path string) (string, error) {
	if path == "~" || strings.HasPrefix(path, "~"+string(filepath.Separator)) || strings.HasPrefix(path, "~/") {
		h, err := userHomeDir()
		if err != nil {
			return "", err
		}
		rest := strings.TrimPrefix(strings.TrimPrefix(path, "~"), "/")
		rest = strings.TrimPrefix(rest, "\\")
		if rest == "" {
			path = h
		} else {
			path = filepath.Join(h, filepath.FromSlash(rest))
		}
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", fmt.Errorf("config: resolve %s: %w", path, err)
	}
	return filepath.Clean(abs), nil
}

// Ensure creates the three directories with 0700 permissions (owner-only).
func (p Paths) Ensure() error {
	for _, d := range []string{p.Config, p.Data, p.Cache} {
		if err := os.MkdirAll(d, 0700); err != nil {
			return fmt.Errorf("config: create %s: %w", d, err)
		}
		if err := os.Chmod(d, 0700); err != nil && !isWindows() {
			return fmt.Errorf("config: chmod %s: %w", d, err)
		}
	}
	return nil
}

func isWindows() bool { return runtime.GOOS == "windows" }

// DBPath is the control database file.
func (p Paths) DBPath() string { return filepath.Join(p.Data, "smush.db") }

// ObjectsDir holds content-addressed application objects.
func (p Paths) ObjectsDir() string { return filepath.Join(p.Data, "objects") }

// KeysDir holds signing and master keys (0600 files).
func (p Paths) KeysDir() string { return filepath.Join(p.Data, "keys") }

// AdminTokenFile is the CLI/admin bearer token written at bootstrap (0600).
func (p Paths) AdminTokenFile() string { return filepath.Join(p.Config, "admin-token") }
