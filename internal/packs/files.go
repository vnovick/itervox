package packs

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
)

// Size caps (design §10).
const (
	// MaxPackBytes bounds a pack's total size.
	MaxPackBytes = 10 << 20
	// MaxFileBytes bounds one file in a pack.
	MaxFileBytes = 1 << 20
	// MaxFiles bounds how many files a pack holds.
	MaxFiles = 2000
)

// CleanRel checks a path a manifest names: relative, slash-separated,
// inside the pack (no "..", no absolute or drive path, no backslash), and
// returns it cleaned. A directory may be written with a trailing slash.
func CleanRel(p string) (string, error) {
	if p == "" {
		return "", errors.New("an empty path")
	}
	if strings.Contains(p, `\`) || strings.Contains(p, "\x00") {
		return "", fmt.Errorf("%q: use forward slashes", p)
	}
	if path.IsAbs(p) || filepath.IsAbs(p) || filepath.VolumeName(p) != "" || (len(p) > 1 && p[1] == ':') {
		return "", fmt.Errorf("%q: paths are relative to the pack", p)
	}
	for _, seg := range strings.Split(strings.TrimSuffix(p, "/"), "/") {
		if seg == ".." {
			return "", fmt.Errorf("%q: paths stay inside the pack (no ..)", p)
		}
	}
	clean := path.Clean(p)
	if clean == "." {
		return "", fmt.Errorf("%q: names the pack itself", p)
	}
	return clean, nil
}

// resolveIn resolves a manifest path inside dir and checks that it exists
// with the wanted kind and that following symlinks keeps it inside dir.
func resolveIn(dir, rel string, wantDir bool) (string, error) {
	clean, err := CleanRel(rel)
	if err != nil {
		return "", err
	}
	full := filepath.Join(dir, filepath.FromSlash(clean))
	if err := insideAfterSymlinks(dir, full); err != nil {
		return "", err
	}
	info, err := os.Stat(full)
	if err != nil {
		return "", fmt.Errorf("%q: %w", rel, err)
	}
	if wantDir && !info.IsDir() {
		return "", fmt.Errorf("%q is not a directory", rel)
	}
	if !wantDir && !info.Mode().IsRegular() {
		return "", fmt.Errorf("%q is not a file", rel)
	}
	if !wantDir && info.Size() > MaxFileBytes {
		return "", fmt.Errorf("%q is larger than %d bytes", rel, MaxFileBytes)
	}
	return full, nil
}

// insideAfterSymlinks reports an error when full, with every symlink
// resolved, is not inside dir (also resolved).
func insideAfterSymlinks(dir, full string) error {
	root, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return err
	}
	real, err := filepath.EvalSymlinks(full)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("%s: %w", filepath.Base(full), fs.ErrNotExist)
		}
		return err
	}
	rel, err := filepath.Rel(root, real)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return fmt.Errorf("%s: a symlink points outside the pack", filepath.Base(full))
	}
	return nil
}

// FileEntry is one regular file of a pack.
type FileEntry struct {
	// Rel is the slash-separated path inside the pack.
	Rel string
	// Size is the file's size in bytes.
	Size int64
	// SHA256 is the hex digest of its contents.
	SHA256 string
}

// ScanDir walks a pack directory and returns its files, sorted by path,
// with their digests. It enforces the size caps, refuses a symlink that
// leads outside the pack (one inside it is read as the file it names) and
// anything that is neither a file, a directory nor such a symlink.
func ScanDir(dir string) ([]FileEntry, error) {
	var out []FileEntry
	var total int64
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if p == dir {
			return nil
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		mode := d.Type()
		switch {
		case mode.IsDir():
			return nil
		case mode&fs.ModeSymlink != 0:
			if err := insideAfterSymlinks(dir, p); err != nil {
				return fmt.Errorf("packs: %s: %w", rel, err)
			}
			info, err := os.Stat(p)
			if err != nil {
				return fmt.Errorf("packs: %s: %w", rel, err)
			}
			if !info.Mode().IsRegular() {
				return fmt.Errorf("packs: %s: a symlink must name a file", rel)
			}
		case !mode.IsRegular():
			return fmt.Errorf("packs: %s: not a regular file", rel)
		}
		if len(out) == MaxFiles {
			return fmt.Errorf("packs: more than %d files", MaxFiles)
		}
		sum, size, err := hashFile(p)
		if err != nil {
			return fmt.Errorf("packs: %s: %w", rel, err)
		}
		total += size
		if total > MaxPackBytes {
			return fmt.Errorf("packs: the pack is larger than %d bytes", MaxPackBytes)
		}
		out = append(out, FileEntry{Rel: rel, Size: size, SHA256: sum})
		return nil
	})
	if err != nil {
		return nil, err
	}
	slices.SortFunc(out, func(a, b FileEntry) int { return strings.Compare(a.Rel, b.Rel) })
	return out, nil
}

// hashFile digests one file, refusing it past MaxFileBytes.
func hashFile(p string) (string, int64, error) {
	f, err := os.Open(p)
	if err != nil {
		return "", 0, err
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	n, err := io.Copy(h, io.LimitReader(f, MaxFileBytes+1))
	if err != nil {
		return "", 0, err
	}
	if n > MaxFileBytes {
		return "", 0, fmt.Errorf("larger than %d bytes", MaxFileBytes)
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}

// FilesHash identifies a set of files: SHA-256 over each path and digest,
// in path order. Two installs with the same hash hold the same bytes.
func FilesHash(files []FileEntry) string {
	h := sha256.New()
	for _, f := range files {
		_, _ = io.WriteString(h, f.Rel+"\x00"+f.SHA256+"\n")
	}
	return "sha256:" + hex.EncodeToString(h.Sum(nil))
}

// readVerified reads a file of a scanned pack and checks that its bytes are
// the ones the scan (and so the lock) recorded: a file changed between the
// scan and the read is refused.
func (p Pack) readVerified(rel string) ([]byte, error) {
	clean, err := CleanRel(rel)
	if err != nil {
		return nil, err
	}
	data, err := readSmall(filepath.Join(p.Dir, filepath.FromSlash(clean)))
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(data)
	for _, f := range p.Files {
		if f.Rel == clean {
			if f.SHA256 != hex.EncodeToString(sum[:]) {
				return nil, fmt.Errorf("%s changed after it was checked", clean)
			}
			return data, nil
		}
	}
	return nil, fmt.Errorf("%s is not one of the pack's files", clean)
}

// readSmall reads a file already checked by resolveIn (≤ MaxFileBytes).
func readSmall(p string) ([]byte, error) {
	f, err := os.Open(p)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(io.LimitReader(f, MaxFileBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > MaxFileBytes {
		return nil, fmt.Errorf("larger than %d bytes", MaxFileBytes)
	}
	return data, nil
}
