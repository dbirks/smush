package doctor

import (
	"runtime"
	"strings"
)

// goOS is the platform the binary runs on; permission-bit checks are Unix-only (S-02).
func goOS() string { return runtime.GOOS }

// goVersionNumber strips the leading "go" so versions can be compared numerically.
func goVersionNumber() string { return strings.TrimPrefix(runtime.Version(), "go") }
