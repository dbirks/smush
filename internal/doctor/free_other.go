//go:build !unix

package doctor

import "errors"

// VolumeFree is not implemented for this platform; the data-dir check reports free space as unknown
// instead of guessing.
func (osFileSystem) VolumeFree(dir string) (uint64, error) {
	return 0, errors.New("free space is not reported on " + goOS())
}
