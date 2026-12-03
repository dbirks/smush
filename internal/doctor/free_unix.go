//go:build unix

package doctor

import (
	"fmt"
	"syscall"
)

// VolumeFree uses the bytes available to an unprivileged writer (f_bavail), not f_blocks-f_bfree:
// the root-reserved blocks are not room Smush can use (O-01 "filesystem").
func (osFileSystem) VolumeFree(dir string) (uint64, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err != nil {
		return 0, fmt.Errorf("statfs %s: %w", dir, err)
	}
	bsize := int64(st.Bsize)
	if bsize <= 0 {
		return 0, fmt.Errorf("statfs %s: unusable block size", dir)
	}
	return uint64(bsize) * uint64(st.Bavail), nil
}
