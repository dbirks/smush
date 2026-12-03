package snapshots

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// Source archive rules (G-01). Archives are deterministic: sorted paths, relative names, mode 0644,
// mtime 0, no owner names — the same directory always produces the same bytes and therefore the same
// content hash.
const (
	// MaxArchiveFileBytes is the largest file that goes into a source archive.
	MaxArchiveFileBytes = 1 << 20
	// MaxArchiveBytes bounds an archive read back into memory.
	MaxArchiveBytes = 64 << 20
	// epochZero is the fixed mtime of every archive entry.
	epochZero = 0
)

// excludedNames are directory names never archived; anything starting with .smush is build state.
var excludedNames = map[string]bool{"node_modules": true, ".git": true, "dist": true}

// excludedDir reports whether a directory entry must be skipped, together with its subtree.
func excludedDir(name string) bool {
	if excludedNames[name] {
		return true
	}
	return strings.HasPrefix(name, ".smush")
}

// SourceArchive builds the deterministic source tar for the project dir dir (G-01). node_modules,
// .git, dist and .smush* are excluded, so are symlinks, non-regular files and files over 1 MiB.
func SourceArchive(dir string) ([]byte, error) {
	info, err := os.Stat(dir)
	if err != nil {
		return nil, fmt.Errorf("snapshots: source dir: %w", err)
	}
	if !info.IsDir() {
		return nil, errInvalid("snapshots: %s is not a directory", redactID(dir))
	}
	var (
		buf   bytes.Buffer
		want  []string
		files = map[string]string{} // archive name -> filesystem path
		dirs  = map[string]bool{}
	)
	err = filepath.WalkDir(dir, func(full string, d fs.DirEntry, werr error) error {
		if werr != nil {
			return werr
		}
		name := filepath.ToSlash(mustRel(dir, full))
		if name == "." || name == "" {
			return nil
		}
		if d.Type()&fs.ModeSymlink != 0 {
			return nil // symlinks are never archived: they can point outside the project
		}
		if d.IsDir() {
			if excludedDir(d.Name()) {
				return filepath.SkipDir
			}
			dirs[name] = true
			want = append(want, name)
			return nil
		}
		if !d.Type().IsRegular() {
			return nil
		}
		fi, ierr := d.Info()
		if ierr != nil {
			return ierr
		}
		if fi.Size() > MaxArchiveFileBytes {
			return nil
		}
		if excludedDir(d.Name()) {
			return nil // a file named like build state (e.g. a ".smushrc") is not source either
		}
		files[name] = full
		want = append(want, name)
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("snapshots: walk source dir: %w", err)
	}
	slices.Sort(want)

	tr := tar.NewWriter(&buf)
	for _, name := range want {
		if dirs[name] {
			if err := writeHeader(tr, name, tar.TypeDir, 0o755, 0); err != nil {
				return nil, err
			}
			continue
		}
		path := files[name]
		b, err := os.ReadFile(path)
		if err != nil {
			return nil, fmt.Errorf("snapshots: read %s: %w", redactID(name), err)
		}
		if len(b) > MaxArchiveFileBytes {
			continue // grew past the limit while we were walking
		}
		if err := writeHeader(tr, name, tar.TypeReg, 0o644, int64(len(b))); err != nil {
			return nil, err
		}
		if _, err := tr.Write(b); err != nil {
			return nil, fmt.Errorf("snapshots: archive %s: %w", redactID(name), err)
		}
	}
	if err := tr.Close(); err != nil {
		return nil, fmt.Errorf("snapshots: close archive: %w", err)
	}
	return buf.Bytes(), nil
}

func writeHeader(tr *tar.Writer, name string, typ byte, mode int64, size int64) error {
	hdr := &tar.Header{
		Name:     name,
		Typeflag: typ,
		Mode:     mode,
		Size:     size,
		ModTime:  time.Unix(epochZero, 0).UTC(),
		Format:   tar.FormatUSTAR,
	}
	if err := tr.WriteHeader(hdr); err != nil {
		if errors.Is(err, tar.ErrFieldTooLong) || strings.Contains(err.Error(), "too long") {
			hdr.Format = tar.FormatGNU // long paths need the GNU longname record
			if err2 := tr.WriteHeader(hdr); err2 == nil {
				return nil
			} else {
				return fmt.Errorf("snapshots: archive entry %s: %w", redactID(name), err2)
			}
		}
		return fmt.Errorf("snapshots: archive entry %s: %w", redactID(name), err)
	}
	return nil
}

func mustRel(dir, path string) string {
	rel, err := filepath.Rel(dir, path)
	if err != nil {
		return filepath.Base(path)
	}
	return rel
}

// FileDiff is one changed file between two generations (G-01).
type FileDiff struct {
	Path   string `json:"path"`
	Status string `json:"status"` // added | removed | modified
	// Unified is the unified diff text for text files up to MaxDiffFileBytes, "" for binaries,
	// oversized files and identical content.
	Unified string `json:"unified,omitempty"`
	// BytesOld and BytesNew are the sizes on either side.
	BytesOld int64 `json:"bytesOld"`
	BytesNew int64 `json:"bytesNew"`
}

// Diff statuses.
const (
	StatusAdded    = "added"
	StatusRemoved  = "removed"
	StatusModified = "modified"
)

// DiffGenerations compares two source archives (the tar bytes of generations a and b) file by file.
func DiffGenerations(ctx context.Context, a, b []byte) ([]FileDiff, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	aFiles, err := readArchive(a)
	if err != nil {
		return nil, fmt.Errorf("snapshots: generation a archive: %w", err)
	}
	bFiles, err := readArchive(b)
	if err != nil {
		return nil, fmt.Errorf("snapshots: generation b archive: %w", err)
	}
	names := make([]string, 0, len(aFiles)+len(bFiles))
	for name := range aFiles {
		names = append(names, name)
	}
	for name := range bFiles {
		if _, ok := aFiles[name]; !ok {
			names = append(names, name)
		}
	}
	slices.Sort(names)

	var out []FileDiff
	for _, name := range names {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		old, inA := aFiles[name]
		nw, inB := bFiles[name]
		if inA && inB && bytes.Equal(old, nw) {
			continue
		}
		d := FileDiff{Path: name, BytesOld: int64(len(old)), BytesNew: int64(len(nw))}
		switch {
		case !inA:
			d.Status = StatusAdded
		case !inB:
			d.Status = StatusRemoved
		default:
			d.Status = StatusModified
		}
		text, err := unifiedDiff("a/"+name, "b/"+name, old, nw)
		if err != nil {
			return nil, fmt.Errorf("snapshots: diff %s: %w", redactID(name), err)
		}
		d.Unified = text
		out = append(out, d)
	}
	return out, nil
}

// DiffGenerationArchives loads two generations' source archives and diffs them (G-01).
func (s *Service) DiffGenerationArchives(ctx context.Context, appID string, genA, genB int64) ([]FileDiff, error) {
	id, err := s.checkApp(ctx, appID)
	if err != nil {
		return nil, err
	}
	if s.gens == nil {
		return nil, errUnavailable("snapshots: generation store is not wired")
	}
	a, b, err := s.archivePair(ctx, id, genA, genB)
	if err != nil {
		return nil, err
	}
	return DiffGenerations(ctx, a, b)
}

// GenerationFile returns one file out of a generation's source archive (AC-16).
func (s *Service) GenerationFile(ctx context.Context, appID string, gen int64, path string) ([]byte, error) {
	id, err := s.checkApp(ctx, appID)
	if err != nil {
		return nil, err
	}
	if s.gens == nil {
		return nil, errUnavailable("snapshots: generation store is not wired")
	}
	clean, err := safeArchivePath(path)
	if err != nil {
		return nil, err
	}
	tarBytes, err := s.archiveFor(ctx, id, gen)
	if err != nil {
		return nil, err
	}
	files, err := readArchive(tarBytes)
	if err != nil {
		return nil, err
	}
	content, ok := files[clean]
	if !ok {
		return nil, errNotFound("snapshots: generation %d has no source file %s", gen, redactID(clean))
	}
	return content, nil
}

func (s *Service) archivePair(ctx context.Context, appID string, genA, genB int64) ([]byte, []byte, error) {
	a, err := s.archiveFor(ctx, appID, genA)
	if err != nil {
		return nil, nil, err
	}
	b, err := s.archiveFor(ctx, appID, genB)
	if err != nil {
		return nil, nil, err
	}
	return a, b, nil
}

// archiveFor fetches a generation's source archive from the object store.
func (s *Service) archiveFor(ctx context.Context, appID string, gen int64) ([]byte, error) {
	g, err := s.gens.Get(ctx, appID, gen)
	if err != nil {
		return nil, err
	}
	if g.SourceObject == "" {
		return nil, errNotFound("snapshots: generation %d has no source archive", gen)
	}
	max := s.maxObject
	if max > MaxArchiveBytes {
		max = MaxArchiveBytes
	}
	return s.objs.ReadAll(ctx, g.SourceObject, max)
}

// readArchive decodes an archive into path -> content, refusing traversal and non-regular entries.
func readArchive(b []byte) (map[string][]byte, error) {
	if int64(len(b)) > MaxArchiveBytes {
		return nil, errQuota("snapshots: source archive is %d bytes, limit %d", len(b), MaxArchiveBytes)
	}
	out := map[string][]byte{}
	tr := tar.NewReader(bytes.NewReader(b))
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return out, nil
		}
		if err != nil {
			return nil, fmt.Errorf("snapshots: read archive: %w", err)
		}
		switch hdr.Typeflag {
		case tar.TypeReg:
		default:
			continue // directories, symlinks and specials carry no content to diff
		}
		name, err := safeArchivePath(hdr.Name)
		if err != nil {
			return nil, fmt.Errorf("snapshots: archive entry %q is not a safe relative path", redactID(hdr.Name))
		}
		if hdr.Size > MaxArchiveBytes {
			return nil, errQuota("snapshots: archive entry %s is %d bytes", redactID(name), hdr.Size)
		}
		content, err := io.ReadAll(io.LimitReader(tr, MaxArchiveBytes+1))
		if err != nil {
			return nil, fmt.Errorf("snapshots: read archive entry %s: %w", redactID(name), err)
		}
		if int64(len(content)) > MaxArchiveBytes {
			return nil, errQuota("snapshots: archive entry %s is too large", redactID(name))
		}
		out[name] = content
	}
}

// safeArchivePath rejects traversal and absolute paths, in an archive entry name or a requested path.
func safeArchivePath(p string) (string, error) {
	name := strings.TrimSpace(filepath.ToSlash(p))
	if name == "" {
		return "", errInvalid("snapshots: file path is required")
	}
	if strings.HasPrefix(name, "/") {
		return "", errInvalid("snapshots: file path %s must be relative", redactID(name))
	}
	if len(name) > 4096 {
		return "", errInvalid("snapshots: file path is too long")
	}
	clean := path.Clean(name)
	if clean == "." || clean == ".." || strings.HasPrefix(clean, "../") {
		return "", errInvalid("snapshots: file path %s escapes the source archive", redactID(name))
	}
	for _, seg := range strings.Split(clean, "/") {
		if seg == ".." {
			return "", errInvalid("snapshots: file path %s escapes the source archive", redactID(name))
		}
		if strings.ContainsRune(seg, 0) {
			return "", errInvalid("snapshots: file path contains a NUL byte")
		}
	}
	return clean, nil
}

// Extract writes one file out of a generation's source archive to output (G-01: extract selected
// source into a NEW file; never overwrite without force). Both the requested path and the archive
// entry names are checked for traversal.
func Extract(tarBytes []byte, path, output string, force bool) error {
	files, err := readArchive(tarBytes)
	if err != nil {
		return err
	}
	want, err := safeArchivePath(path)
	if err != nil {
		return err
	}
	content, ok := files[want]
	if !ok {
		return errNotFound("snapshots: archive has no source file %s", redactID(want))
	}
	out := strings.TrimSpace(output)
	if out == "" {
		return errInvalid("snapshots: output path is required")
	}
	if fi, err := os.Stat(out); err == nil {
		if fi.IsDir() {
			return errInvalid("snapshots: output %s is a directory", redactID(out))
		}
		if !force {
			return errConflict("snapshots: %s exists; pass force to overwrite", redactID(out))
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("snapshots: stat output: %w", err)
	}
	if err := os.WriteFile(out, content, 0o644); err != nil {
		return fmt.Errorf("snapshots: write %s: %w", redactID(out), err)
	}
	return nil
}

// ArchiveNames lists the files in a source archive, sorted.
func ArchiveNames(tarBytes []byte) ([]string, error) {
	files, err := readArchive(tarBytes)
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	slices.Sort(names)
	return names, nil
}
