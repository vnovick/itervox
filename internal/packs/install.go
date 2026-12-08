package packs

import (
	"archive/zip"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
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
	base := filepath.Join(ItervoxDir(workflowPath), PacksDir)
	cleanStaleTemp(base, time.Now().Add(-staleTempAge))
	return StageIn(base, src, daemonVersion)
}

// staleTempAge is how old a staging or in-progress install directory must
// be before an install or update removes it: an interrupted command (Ctrl-C
// at the confirmation prompt kills it before its deferred Cleanup) leaves
// one behind, and a younger one may belong to a command still running.
const staleTempAge = time.Hour

// cleanStaleTemp removes the .staging-* directories directly under base
// (.itervox/packs) and the .installing-* directories under
// base/<publisher>/<name>/ last modified before cutoff. Nothing else under
// base is touched; a directory that cannot be removed is logged.
func cleanStaleTemp(base string, cutoff time.Time) {
	var dirs []string
	if m, err := filepath.Glob(filepath.Join(base, ".staging-*")); err == nil {
		dirs = append(dirs, m...)
	}
	if m, err := filepath.Glob(filepath.Join(base, "*", "*", ".installing-*")); err == nil {
		dirs = append(dirs, m...)
	}
	for _, d := range dirs {
		info, err := os.Lstat(d)
		if err != nil || !info.IsDir() || !info.ModTime().Before(cutoff) {
			continue
		}
		if err := os.RemoveAll(d); err != nil {
			slog.Warn("packs: cannot remove a stale install directory", "path", d, "error", err)
		}
	}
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
// dest, or the single top-level folder when it is a wrapper (zipRoot).
func extractZip(zipPath, dest string) (string, error) {
	if err := extractZipFiles(zipPath, dest); err != nil {
		return "", err
	}
	hasManifest := func(dir string) bool {
		_, err := os.Stat(filepath.Join(dir, ManifestFile))
		return err == nil
	}
	root, err := zipRoot(dest, hasManifest)
	if err != nil {
		return "", err
	}
	if !hasManifest(root) {
		return "", fmt.Errorf("packs: %s has no %s at its root", zipPath, ManifestFile)
	}
	return root, nil
}

// zipContentDirs are folders a zip's single top-level entry can be that
// are content in their own right (a tool's project folder), never a
// wrapper around the content.
var zipContentDirs = []string{".agents", ".claude", ".claude-plugin", ".codex", ".cursor", ".opencode"}

// zipRoot is the one rule for where an extracted zip's content starts,
// shared by install and import: dest itself when isRoot accepts it, else
// its single top-level folder when that folder is a wrapper (the only
// entry, a directory, and not one of zipContentDirs), else dest.
func zipRoot(dest string, isRoot func(dir string) bool) (string, error) {
	if isRoot(dest) {
		return dest, nil
	}
	entries, err := os.ReadDir(dest)
	if err != nil {
		return "", err
	}
	if len(entries) == 1 && entries[0].IsDir() && !slices.Contains(zipContentDirs, entries[0].Name()) {
		return filepath.Join(dest, entries[0].Name()), nil
	}
	return dest, nil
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
	target, err := InstallDir(workflowPath, m.Name, m.Version)
	if err != nil {
		return LockEntry{}, err
	}
	var out LockEntry
	err = withLockFile(workflowPath, func() error {
		e, err := s.commitLocked(workflowPath, target)
		out = e
		return err
	})
	return out, err
}

// commitLocked is Commit holding the lock file's lock. A lock that cannot
// be written rolls the installed directory back, so a version is never
// left installed without its lock entry.
func (s *Staged) commitLocked(workflowPath, target string) (LockEntry, error) {
	m := s.Pack.Manifest
	lock, err := ReadLock(workflowPath)
	if err != nil {
		return LockEntry{}, err
	}
	if _, err := os.Stat(target); err == nil {
		e, ok := lock.Find(m.Name, m.Version)
		if !ok {
			return LockEntry{}, fmt.Errorf("packs: %s has files in %s but no entry in %s (an install that did not finish); `itervox pack remove %s@%s` first", m.Ref(), target, LockFile, m.Name, m.Version)
		}
		if e.Hash == s.Pack.Hash {
			_, verr := VerifyInstalled(target, e)
			if verr == nil {
				return e, ErrAlreadyInstalled
			}
			// The same pack, but the installed copy drifted from its lock
			// entry: say what changed, not "other files".
			return LockEntry{}, fmt.Errorf("packs: %s is installed in %s, but that copy has changed since: %w; `itervox pack remove %s@%s` and install it again", m.Ref(), target, verr, m.Name, m.Version)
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
	if err := writeLock(workflowPath, lock); err != nil {
		if rerr := os.RemoveAll(target); rerr != nil {
			return LockEntry{}, fmt.Errorf("packs: record %s in %s: %w; the installed copy in %s could not be removed either (%v): `itervox pack remove %s@%s`", m.Ref(), LockFile, err, target, rerr, m.Name, m.Version)
		}
		return LockEntry{}, fmt.Errorf("packs: record %s in %s: %w (nothing was installed)", m.Ref(), LockFile, err)
	}
	return e, nil
}

// writeLock is WriteLock; a variable so a test can make the lock write fail.
var writeLock = WriteLock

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
// version must be a semantic version (InstallDir), so a remove deletes one
// version's directory and nothing above it.
func Remove(workflowPath, name, version string) error {
	dir, err := InstallDir(workflowPath, name, version)
	if err != nil {
		return err
	}
	return withLockFile(workflowPath, func() error {
		lock, err := ReadLock(workflowPath)
		if err != nil {
			return err
		}
		_, statErr := os.Stat(dir)
		if statErr != nil && !errors.Is(statErr, os.ErrNotExist) {
			// Cannot tell whether the files are there: change nothing.
			return fmt.Errorf("packs: remove %s@%s: %w (nothing was removed)", name, version, statErr)
		}
		hadEntry := lock.Remove(name, version)
		if !hadEntry && statErr != nil {
			return fmt.Errorf("packs: %s@%s is not installed", name, version)
		}
		// The lock first: a lock that cannot be written leaves everything
		// as it was, and a directory that cannot be deleted afterwards is
		// what a second remove deletes (it no longer has a lock entry).
		if hadEntry {
			if err := writeLock(workflowPath, lock); err != nil {
				return fmt.Errorf("packs: remove %s@%s: record it in %s: %w (nothing was removed)", name, version, LockFile, err)
			}
		}
		if statErr == nil {
			if err := os.RemoveAll(dir); err != nil {
				return fmt.Errorf("packs: remove %s@%s: %s no longer lists it, but deleting %s failed: %w; run `itervox pack remove %s@%s` again, or delete the directory", name, version, LockFile, dir, err, name, version)
			}
			// Drop the name and publisher directories when empty.
			for _, d := range []string{filepath.Dir(dir), filepath.Dir(filepath.Dir(dir))} {
				_ = os.Remove(d) // fails, by design, on a directory that is not empty
			}
		}
		return nil
	})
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
