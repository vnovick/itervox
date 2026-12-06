package packs

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/vnovick/itervox/internal/atomicfs"
	"github.com/vnovick/itervox/internal/filelock"
)

// LockFile is the lock file's name under .itervox/ (committable).
const LockFile = "packs.lock.json"

// PacksDir is the install directory under .itervox/ (committable).
const PacksDir = "packs"

// LockVersion is the lock file's format version.
const LockVersion = 1

// Lock is .itervox/packs.lock.json: per installed pack version, its source
// and the SHA-256 of every file (design §7). The daemon refuses a pack whose
// files no longer match.
type Lock struct {
	Version int         `json:"version"`
	Packs   []LockEntry `json:"packs"`
}

// LockEntry is one installed pack version.
type LockEntry struct {
	Name    string `json:"name"`
	Version string `json:"version"`
	// Source is where it was installed from: "dir:<path>" or "zip:<path>".
	Source string `json:"source"`
	// Hash is FilesHash of Files.
	Hash  string            `json:"hash"`
	Files map[string]string `json:"files"`
}

// ItervoxDir is a project's .itervox directory (next to WORKFLOW.md).
func ItervoxDir(workflowPath string) string {
	return filepath.Join(filepath.Dir(workflowPath), ".itervox")
}

// LockPath is the lock file of a project.
func LockPath(workflowPath string) string {
	return filepath.Join(ItervoxDir(workflowPath), LockFile)
}

// InstallDir is where name@version is installed in a project. name must be
// a pack name (publisher/name) and version a semantic version written
// exactly (no surrounding space): both come from the command line or a
// file, and the result is a directory install and remove write and delete.
// The directory is always one level under .itervox/packs/<publisher>/<name>/.
func InstallDir(workflowPath, name, version string) (string, error) {
	if !packNameRe.MatchString(name) {
		return "", fmt.Errorf("packs: %q is not a pack name (publisher/name)", name)
	}
	if err := checkVersion(version); err != nil {
		return "", err
	}
	pub, short, _ := strings.Cut(name, "/")
	base := filepath.Join(ItervoxDir(workflowPath), PacksDir, pub, short)
	dir := filepath.Join(base, version)
	if rel, err := filepath.Rel(base, dir); err != nil || rel != version || filepath.Dir(dir) != base {
		return "", fmt.Errorf("packs: version %q does not name one directory under %s", version, base)
	}
	return dir, nil
}

// checkVersion accepts a semantic version written exactly as ParseVersion
// reads it, with nothing around it.
func checkVersion(version string) error {
	if version != strings.TrimSpace(version) || version == "" {
		return fmt.Errorf("packs: %q is not a semantic version (MAJOR.MINOR.PATCH)", version)
	}
	_, err := ParseVersion(version)
	return err
}

// lockWait bounds how long a lock change waits for another process's.
const lockWait = 30 * time.Second

// withLockFile runs fn holding the lock file's cross-process lock (a flock
// sidecar, LockPath + ".lock"), so two `itervox pack` commands changing the
// lock at once (install, update, remove) never lose each other's entry: fn
// reads the lock, changes it and writes it back under the one lock.
func withLockFile(workflowPath string, fn func() error) error {
	if err := os.MkdirAll(ItervoxDir(workflowPath), 0o755); err != nil {
		return err
	}
	release, err := filelock.Acquire(LockPath(workflowPath)+".lock", time.Now().Add(lockWait))
	if errors.Is(err, filelock.ErrLocked) {
		return fmt.Errorf("packs: %s is being changed by another itervox command: %w", LockFile, err)
	}
	if err != nil {
		// Not contention (a read-only .itervox, a symlinked lock file, a
		// filesystem without locks): say what failed.
		return fmt.Errorf("packs: cannot lock %s for the change: %w", LockFile, err)
	}
	defer release()
	return fn()
}

// ReadLock reads a project's lock file; a missing file is an empty lock.
func ReadLock(workflowPath string) (Lock, error) {
	raw, err := os.ReadFile(LockPath(workflowPath))
	if errors.Is(err, os.ErrNotExist) {
		return Lock{Version: LockVersion}, nil
	}
	if err != nil {
		return Lock{}, fmt.Errorf("packs: read %s: %w", LockFile, err)
	}
	var l Lock
	if err := json.Unmarshal(raw, &l); err != nil {
		return Lock{}, fmt.Errorf("packs: %s: %w", LockFile, err)
	}
	if l.Version != LockVersion {
		return Lock{}, fmt.Errorf("packs: %s: version %d is not one this daemon reads (%d)", LockFile, l.Version, LockVersion)
	}
	return l, nil
}

// WriteLock writes a project's lock file atomically, entries sorted.
func WriteLock(workflowPath string, l Lock) error {
	l.Version = LockVersion
	slices.SortFunc(l.Packs, func(a, b LockEntry) int {
		if c := strings.Compare(a.Name, b.Name); c != 0 {
			return c
		}
		va, ea := ParseVersion(a.Version)
		vb, eb := ParseVersion(b.Version)
		if ea == nil && eb == nil {
			return va.Compare(vb)
		}
		return strings.Compare(a.Version, b.Version)
	})
	if l.Packs == nil {
		l.Packs = []LockEntry{}
	}
	data, err := json.MarshalIndent(l, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(ItervoxDir(workflowPath), 0o755); err != nil {
		return err
	}
	return atomicfs.WriteFile(LockPath(workflowPath), append(data, '\n'), 0o644)
}

// Find returns the entry of name@version.
func (l Lock) Find(name, version string) (LockEntry, bool) {
	i := slices.IndexFunc(l.Packs, func(e LockEntry) bool { return e.Name == name && e.Version == version })
	if i < 0 {
		return LockEntry{}, false
	}
	return l.Packs[i], true
}

// Put adds or replaces an entry.
func (l *Lock) Put(e LockEntry) {
	l.Packs = slices.DeleteFunc(l.Packs, func(x LockEntry) bool { return x.Name == e.Name && x.Version == e.Version })
	l.Packs = append(l.Packs, e)
}

// Remove drops name@version and reports whether it was there.
func (l *Lock) Remove(name, version string) bool {
	n := len(l.Packs)
	l.Packs = slices.DeleteFunc(l.Packs, func(x LockEntry) bool { return x.Name == name && x.Version == version })
	return len(l.Packs) != n
}

// Versions are the locked versions of name.
func (l Lock) Versions(name string) []string {
	var out []string
	for _, e := range l.Packs {
		if e.Name == name {
			out = append(out, e.Version)
		}
	}
	return out
}

// lockEntryFor records a scanned pack.
func lockEntryFor(name, version, source string, files []FileEntry) LockEntry {
	m := make(map[string]string, len(files))
	for _, f := range files {
		m[f.Rel] = f.SHA256
	}
	return LockEntry{Name: name, Version: version, Source: source, Hash: FilesHash(files), Files: m}
}

// LockMismatchError lists how an installed pack differs from its lock.
type LockMismatchError struct {
	Ref                     string
	Changed, Missing, Extra []string
}

func (e *LockMismatchError) Error() string {
	var parts []string
	for _, p := range []struct {
		label string
		files []string
	}{{"changed", e.Changed}, {"missing", e.Missing}, {"not in the lock", e.Extra}} {
		if len(p.files) > 0 {
			parts = append(parts, p.label+": "+strings.Join(firstN(p.files, 5), ", "))
		}
	}
	return fmt.Sprintf("packs: %s: the installed files no longer match %s (%s); reinstall the pack or restore the files", e.Ref, LockFile, strings.Join(parts, "; "))
}

func firstN(s []string, n int) []string {
	if len(s) <= n {
		return s
	}
	return append(slices.Clone(s[:n]), fmt.Sprintf("and %d more", len(s)-n))
}

// VerifyInstalled scans an installed pack directory and compares it with
// its lock entry. It returns the scan or a *LockMismatchError.
func VerifyInstalled(dir string, e LockEntry) ([]FileEntry, error) {
	files, err := ScanDir(dir)
	if err != nil {
		return nil, err
	}
	if err := compareLock(files, e); err != nil {
		return nil, err
	}
	return files, nil
}

// compareLock compares scanned files with a lock entry: a
// *LockMismatchError lists the files changed, missing and not in the lock.
func compareLock(files []FileEntry, e LockEntry) error {
	mm := &LockMismatchError{Ref: e.Name + "@" + e.Version}
	seen := map[string]bool{}
	for _, f := range files {
		seen[f.Rel] = true
		want, ok := e.Files[f.Rel]
		switch {
		case !ok:
			mm.Extra = append(mm.Extra, f.Rel)
		case want != f.SHA256:
			mm.Changed = append(mm.Changed, f.Rel)
		}
	}
	for _, rel := range sortedKeys(e.Files) {
		if !seen[rel] {
			mm.Missing = append(mm.Missing, rel)
		}
	}
	if len(mm.Changed)+len(mm.Missing)+len(mm.Extra) > 0 {
		return mm
	}
	if FilesHash(files) != e.Hash {
		return &LockMismatchError{Ref: mm.Ref, Changed: []string{"(the lock's hash)"}}
	}
	return nil
}
