package packs

import (
	"archive/zip"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// Staged is a pack source validated and ready to install. A zip is
// extracted into a staging directory first; Cleanup removes it.
type Staged struct {
	Pack   Pack
	Source string
	// staging is the extraction directory of a zip, "" for a directory.
	staging string
}

// Cleanup removes a zip's staging directory. Safe to call more than once.
func (s *Staged) Cleanup() {
	if s != nil && s.staging != "" {
		_ = os.RemoveAll(s.staging)
		s.staging = ""
	}
}

// Stage validates a pack source: a directory, or a .zip extracted (refusing
// path traversal, symlinks and oversize entries) into a staging directory
// under the project's .itervox/packs.
func Stage(workflowPath, src, daemonVersion string) (*Staged, error) {
	return StageIn(filepath.Join(ItervoxDir(workflowPath), PacksDir), src, daemonVersion)
}

// StageIn is Stage with the zip staging directory created under base
// (`itervox pack validate` stages outside any project).
func StageIn(base, src, daemonVersion string) (*Staged, error) {
	info, err := os.Stat(src)
	if err != nil {
		return nil, fmt.Errorf("packs: %w", err)
	}
	abs, err := filepath.Abs(src)
	if err != nil {
		return nil, err
	}
	if info.IsDir() {
		p, err := ValidateDir(abs, daemonVersion)
		if err != nil {
			return nil, err
		}
		return &Staged{Pack: p, Source: "dir:" + abs}, nil
	}
	if !strings.EqualFold(filepath.Ext(src), ".zip") {
		return nil, fmt.Errorf("packs: %s is neither a directory nor a .zip", src)
	}
	if err := os.MkdirAll(base, 0o755); err != nil {
		return nil, err
	}
	staging, err := os.MkdirTemp(base, ".staging-")
	if err != nil {
		return nil, err
	}
	s := &Staged{Source: "zip:" + abs, staging: staging}
	root, err := extractZip(abs, staging)
	if err != nil {
		s.Cleanup()
		return nil, err
	}
	p, err := ValidateDir(root, daemonVersion)
	if err != nil {
		s.Cleanup()
		return nil, err
	}
	s.Pack = p
	return s, nil
}

// extractZip extracts a pack zip into dest and returns the pack's root:
// dest, or the single top-level folder when the manifest sits in one.
func extractZip(zipPath, dest string) (string, error) {
	if err := extractZipFiles(zipPath, dest); err != nil {
		return "", err
	}
	if _, err := os.Stat(filepath.Join(dest, ManifestFile)); err == nil {
		return dest, nil
	}
	entries, err := os.ReadDir(dest)
	if err != nil {
		return "", err
	}
	if len(entries) == 1 && entries[0].IsDir() {
		inner := filepath.Join(dest, entries[0].Name())
		if _, err := os.Stat(filepath.Join(inner, ManifestFile)); err == nil {
			return inner, nil
		}
	}
	return "", fmt.Errorf("packs: %s has no %s at its root", zipPath, ManifestFile)
}

// extractZipFiles extracts a zip's regular files into dest, refusing path
// traversal, symlinks, other special entries and the pack size caps.
func extractZipFiles(zipPath, dest string) error {
	r, err := zip.OpenReader(zipPath)
	if err != nil {
		return fmt.Errorf("packs: %s: %w", zipPath, err)
	}
	defer func() { _ = r.Close() }()
	var total int64
	files := 0
	for _, f := range r.File {
		name := f.Name
		mode := f.Mode()
		if mode&fs.ModeSymlink != 0 {
			return fmt.Errorf("packs: zip entry %q is a symlink; packs hold regular files only", name)
		}
		if strings.HasSuffix(name, "/") || mode.IsDir() {
			if _, err := CleanRel(name); err != nil {
				return fmt.Errorf("packs: zip entry: %w", err)
			}
			continue
		}
		if !mode.IsRegular() {
			return fmt.Errorf("packs: zip entry %q is not a regular file", name)
		}
		rel, err := CleanRel(name)
		if err != nil {
			return fmt.Errorf("packs: zip entry: %w", err)
		}
		files++
		if files > MaxFiles {
			return fmt.Errorf("packs: the zip holds more than %d files", MaxFiles)
		}
		if f.UncompressedSize64 > MaxFileBytes {
			return fmt.Errorf("packs: zip entry %q is larger than %d bytes", name, MaxFileBytes)
		}
		n, err := extractEntry(f.Open, filepath.Join(dest, filepath.FromSlash(rel)))
		if err != nil {
			return fmt.Errorf("packs: zip entry %q: %w", name, err)
		}
		total += n
		if total > MaxPackBytes {
			return fmt.Errorf("packs: the zip expands past %d bytes", MaxPackBytes)
		}
	}
	return nil
}

// extractEntry writes one zip entry, reading at most MaxFileBytes+1 bytes
// whatever its header claims.
func extractEntry(open func() (io.ReadCloser, error), target string) (int64, error) {
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return 0, err
	}
	rc, err := open()
	if err != nil {
		return 0, err
	}
	defer func() { _ = rc.Close() }()
	out, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return 0, err
	}
	n, err := io.Copy(out, io.LimitReader(rc, MaxFileBytes+1))
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return n, err
	}
	if n > MaxFileBytes {
		return n, fmt.Errorf("larger than %d bytes", MaxFileBytes)
	}
	return n, nil
}

// ErrAlreadyInstalled is returned by Commit when the same version is
// installed with the same files: nothing to do.
var ErrAlreadyInstalled = errors.New("packs: already installed")

// Commit installs a staged pack into .itervox/packs/<publisher>/<name>/<version>
// and records it in .itervox/packs.lock.json. A version already installed
// with other files is refused (versions are immutable: remove it first).
func (s *Staged) Commit(workflowPath string) (LockEntry, error) {
	m := s.Pack.Manifest
	target := InstallDir(workflowPath, m.Name, m.Version)
	lock, err := ReadLock(workflowPath)
	if err != nil {
		return LockEntry{}, err
	}
	if _, err := os.Stat(target); err == nil {
		if e, ok := lock.Find(m.Name, m.Version); ok && e.Hash == s.Pack.Hash {
			if _, verr := VerifyInstalled(target, e); verr == nil {
				return e, ErrAlreadyInstalled
			}
		}
		return LockEntry{}, fmt.Errorf("packs: %s is already installed in %s with other files; `itervox pack remove %s@%s` first", m.Ref(), target, m.Name, m.Version)
	}
	parent := filepath.Dir(target)
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return LockEntry{}, err
	}
	tmp, err := os.MkdirTemp(parent, ".installing-")
	if err != nil {
		return LockEntry{}, err
	}
	defer func() { _ = os.RemoveAll(tmp) }()
	for _, f := range s.Pack.Files {
		if err := copyFile(filepath.Join(s.Pack.Dir, filepath.FromSlash(f.Rel)), filepath.Join(tmp, filepath.FromSlash(f.Rel))); err != nil {
			return LockEntry{}, fmt.Errorf("packs: install %s: %w", f.Rel, err)
		}
	}
	files, err := ScanDir(tmp)
	if err != nil {
		return LockEntry{}, err
	}
	if FilesHash(files) != s.Pack.Hash {
		return LockEntry{}, fmt.Errorf("packs: %s changed while it was being installed; try again", m.Ref())
	}
	if err := os.Rename(tmp, target); err != nil {
		return LockEntry{}, fmt.Errorf("packs: install %s: %w", m.Ref(), err)
	}
	e := lockEntryFor(m.Name, m.Version, s.Source, files)
	lock.Put(e)
	if err := WriteLock(workflowPath, lock); err != nil {
		return LockEntry{}, err
	}
	return e, nil
}

func copyFile(src, dst string) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	data, err := readSmall(src)
	if err != nil {
		return err
	}
	return os.WriteFile(dst, data, 0o644)
}

// Remove uninstalls name@version: its directory and its lock entry.
func Remove(workflowPath, name, version string) error {
	lock, err := ReadLock(workflowPath)
	if err != nil {
		return err
	}
	dir := InstallDir(workflowPath, name, version)
	_, statErr := os.Stat(dir)
	if !lock.Remove(name, version) && statErr != nil {
		return fmt.Errorf("packs: %s@%s is not installed", name, version)
	}
	if statErr == nil {
		if err := os.RemoveAll(dir); err != nil {
			return err
		}
		// Drop the empty name and publisher directories.
		for _, d := range []string{filepath.Dir(dir), filepath.Dir(filepath.Dir(dir))} {
			_ = os.Remove(d)
		}
	}
	return WriteLock(workflowPath, lock)
}

// Installed lists the installed versions recorded in the lock.
func Installed(workflowPath string) ([]LockEntry, error) {
	lock, err := ReadLock(workflowPath)
	if err != nil {
		return nil, err
	}
	return lock.Packs, nil
}

// splitRef splits "name@version" (version optional).
func splitRef(ref string) (name, version string) {
	name, version, _ = strings.Cut(ref, "@")
	return name, version
}

// SplitRef splits a "publisher/name[@version]" argument.
func SplitRef(ref string) (name, version string, err error) {
	name, version = splitRef(strings.TrimSpace(ref))
	if !packNameRe.MatchString(name) {
		return "", "", fmt.Errorf("packs: %q is not publisher/name[@version]", ref)
	}
	return name, version, nil
}
