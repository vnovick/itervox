package packs

import (
	"errors"
	"fmt"
	"os"
	"strings"
)

// ErrUpToDate is PrepareUpdate's answer when the source holds no newer
// version than the newest installed one.
var ErrUpToDate = errors.New("packs: already up to date")

// ErrOutsideRange marks a newer version the enabled range does not select.
var ErrOutsideRange = errors.New("packs: the newer version is outside the enabled range")

// SourcePath is the path of a lock entry's source ("dir:<path>",
// "zip:<path>").
func SourcePath(source string) (string, error) {
	for _, prefix := range []string{"dir:", "zip:"} {
		if p, ok := strings.CutPrefix(source, prefix); ok && p != "" {
			return p, nil
		}
	}
	return "", fmt.Errorf("packs: the lock records the source %q, which `pack update` cannot read again (a directory or a zip)", source)
}

// PrepareUpdate stages the pack name from the source its newest installed
// version was installed from (the lock's record), for `itervox pack update`.
// enabledRange is the range of the packs entry that enables it ("" when
// none does): a newer version it does not select is refused
// (ErrOutsideRange), so an update never silently moves a project past what
// it asked for. It returns the staged pack (Commit installs it next to the
// old version and rewrites the lock atomically) and the newest installed
// version, or ErrUpToDate. The caller calls Cleanup on the staged pack.
func PrepareUpdate(workflowPath, name, enabledRange, daemonVersion string) (*Staged, string, error) {
	lock, err := ReadLock(workflowPath)
	if err != nil {
		return nil, "", err
	}
	var newest *LockEntry
	var newestV Version
	for i, e := range lock.Packs {
		if e.Name != name {
			continue
		}
		v, err := ParseVersion(e.Version)
		if err != nil {
			continue
		}
		if newest == nil || v.Compare(newestV) > 0 {
			newest, newestV = &lock.Packs[i], v
		}
	}
	if newest == nil {
		return nil, "", fmt.Errorf("packs: %s is not installed (nothing in %s)", name, LockFile)
	}
	src, err := SourcePath(newest.Source)
	if err != nil {
		return nil, newest.Version, err
	}
	if _, err := os.Stat(src); err != nil {
		return nil, newest.Version, fmt.Errorf("packs: %s was installed from %s, which is gone: %w", name, src, err)
	}
	s, err := Stage(workflowPath, src, daemonVersion)
	if err != nil {
		return nil, newest.Version, err
	}
	m := s.Pack.Manifest
	if m.Name != name {
		s.Cleanup()
		return nil, newest.Version, fmt.Errorf("packs: %s now holds %s, not %s", src, m.Name, name)
	}
	v, _ := ParseVersion(m.Version)
	if v.Compare(newestV) <= 0 {
		s.Cleanup()
		return nil, newest.Version, fmt.Errorf("%w: %s holds %s, %s is installed", ErrUpToDate, src, m.Version, newest.Version)
	}
	if enabledRange != "" {
		rng, err := ParseRange(enabledRange)
		if err != nil {
			s.Cleanup()
			return nil, newest.Version, err
		}
		if !rng.Match(v) {
			s.Cleanup()
			return nil, newest.Version, fmt.Errorf("%w: %s holds %s and the project enables %s %s; widen the range with `itervox pack enable %s@<range>` first",
				ErrOutsideRange, src, m.Version, name, enabledRange, name)
		}
	}
	return s, newest.Version, nil
}
