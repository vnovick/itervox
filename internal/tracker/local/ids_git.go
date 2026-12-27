package local

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/vnovick/itervox/internal/gitexec"
)

// A new issue takes the next number after every identifier the issues
// directory's git repository knows for the prefix: the files on every local
// and remote-tracking branch (and stash), and the ones deleted since. Two
// branches that each create an issue no longer both take ITX-6 once either
// has been fetched, and a deleted issue's number is not given out again.
// Two clones creating issues at the same moment, before either pushed, can
// still pick the same number: a per-person prefix (tracker.project_slug in
// the gitignored .itervox/settings.local.jsonc) rules that out. Outside a
// git repository, or when git cannot answer in time, the folder alone
// decides, as before.

// defaultGitFloorTTL is how long one git answer is reused: the local issue
// sync creating a batch of pulled issues runs git once, not once per issue.
const defaultGitFloorTTL = 30 * time.Second

// gitFloorTimeout bounds the git read; past it the folder alone decides.
const gitFloorTimeout = 5 * time.Second

// gitFloor returns the highest number for the tracker's prefix git knows in
// the issues directory, or 0 when there is none or git cannot answer. Callers
// run it before taking mu: git must never hold up the tracker's reads.
func (t *Tracker) gitFloor(ctx context.Context) int {
	t.gitMu.Lock()
	defer t.gitMu.Unlock()
	if t.gitTTL > 0 && !t.gitAt.IsZero() && time.Since(t.gitAt) < t.gitTTL {
		return t.gitMax
	}
	n, err := listGitMax(ctx, t.dir, t.prefix)
	switch {
	case err == nil:
		t.gitMax, t.gitAt = n, time.Now()
	case ctx.Err() != nil:
		// The caller gave up, not git: the next create asks again.
	default:
		// Not a repository, no git, or git too slow: keep the last good
		// answer (a failure must not lower the floor) and do not ask again
		// for gitTTL.
		level := slog.LevelDebug
		if errors.Is(err, context.DeadlineExceeded) {
			level = slog.LevelWarn
		}
		slog.Log(ctx, level, "local tracker: git did not list the identifiers other branches use; numbering from the folder and the last answer",
			"dir", t.dir, "error", err)
		t.gitAt = time.Now()
	}
	return t.gitMax
}

// listGitMax is gitKnownMax; a variable so a test can make git fail.
var listGitMax = gitKnownMax

// gitKnownMax lists every path any commit reachable from any ref added,
// changed or removed in dir (`git log --all`), and returns the highest
// number for prefix among the issue files and comment folders named there.
func gitKnownMax(ctx context.Context, dir, prefix string) (int, error) {
	base, rel, err := nearestDir(dir)
	if err != nil {
		return 0, err
	}
	ctx, cancel := context.WithTimeout(ctx, gitFloorTimeout)
	defer cancel()
	cmd := gitexec.ReadCommand(ctx, base, "log", "--all", "--no-renames", "--format=", "--name-only", "-z", "--", rel)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.StdoutPipe()
	if err != nil {
		return 0, err
	}
	if err := cmd.Start(); err != nil {
		return 0, err
	}
	highest := 0
	sc := bufio.NewScanner(out)
	sc.Buffer(make([]byte, 0, 64<<10), 1<<20)
	sc.Split(splitPaths)
	for sc.Scan() {
		if n := identifierNumberInPath(sc.Text(), prefix); n > highest {
			highest = n
		}
	}
	scanErr := sc.Err()
	if err := cmd.Wait(); err != nil {
		if msg := strings.TrimSpace(stderr.String()); msg != "" {
			return 0, errors.New(firstLine(msg))
		}
		return 0, err
	}
	if scanErr != nil {
		return 0, scanErr
	}
	return highest, nil
}

// nearestDir returns dir, or its nearest ancestor that exists, and dir
// relative to it in the form a git pathspec takes. An issues directory that
// does not exist yet still has history on other branches.
func nearestDir(dir string) (base, rel string, err error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", "", err
	}
	base = abs
	for {
		if info, statErr := os.Stat(base); statErr == nil && info.IsDir() {
			break
		}
		parent := filepath.Dir(base)
		if parent == base {
			return "", "", errors.New("no existing directory above " + abs)
		}
		base = parent
	}
	rel, err = filepath.Rel(base, abs)
	if err != nil {
		return "", "", err
	}
	return base, filepath.ToSlash(rel), nil
}

// splitPaths splits `git log -z --name-only` output: paths end at a NUL,
// and an empty commit format leaves line breaks between commits.
func splitPaths(data []byte, atEOF bool) (int, []byte, error) {
	start := 0
	for start < len(data) && (data[start] == 0 || data[start] == '\n') {
		start++
	}
	for i := start; i < len(data); i++ {
		if data[i] == 0 || data[i] == '\n' {
			return i + 1, data[start:i], nil
		}
	}
	if atEOF {
		if start < len(data) {
			return len(data), data[start:], nil
		}
		return len(data), nil, nil
	}
	return start, nil, nil
}

// identifierNumberInPath returns the number of the issue a path in the
// issues directory belongs to (`ITX-4.md`, `ITX-4.comments/…`) when its
// prefix is prefix, else 0. git always separates path parts with `/`.
func identifierNumberInPath(path, prefix string) int {
	parts := strings.Split(path, "/")
	for i := len(parts) - 1; i >= 0; i-- {
		name := parts[i]
		ident := strings.TrimSuffix(name, ".md")
		if ident == name {
			ident = strings.TrimSuffix(name, commentsDirSuffix)
			if ident == name {
				continue
			}
		}
		if !identifierRe.MatchString(ident) {
			continue
		}
		if p, n := splitIdent(ident); strings.EqualFold(p, prefix) {
			return n
		}
		return 0
	}
	return 0
}

func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}
