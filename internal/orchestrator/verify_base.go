package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/vnovick/itervox/internal/agent"
	"github.com/vnovick/itervox/internal/attest"
	"github.com/vnovick/itervox/internal/config"
	"github.com/vnovick/itervox/internal/gitexec"
	"github.com/vnovick/itervox/internal/logging"
)

// #390 — the verify gate does not blame a run for a check that fails the
// same way on the merge base.
//
// When the run's signed checks fail on one check (and only on it: a record
// that could not be signed or stored, or a tree that changed, is the run's
// gate failing, not the check), the worker reruns that check ONCE on the
// head of its base branch as the operator's remote (workspace.clone_url)
// reports it (remoteBase: present locally and an ancestor of the worktree's
// head; kept per worktree in verify_base_store.go; never a local ref or the
// worktree's origin, which an agent can change, and no rerun at all without
// clone_url, when the remote cannot be read, or when the worktree is
// stacked on another issue's branch), checked out ignoring replacement objects and
// only when its tree is the recorded one, when that base is
// still an ancestor of the head and is not the head itself (a head that is
// its merge base cannot tell the base's commits from the run's), and not
// under isolation with workspace hooks (they would run outside the
// sandbox), in a temporary
// worktree (inTempWorktree: the after_create hook first, like the stack
// split's checks), bounded by the check's own timeout. When it fails there
// with the same exit code (or times out there too), the base was already
// red: the run is held as blocked on its base, with that reason, instead of
// being handed back as the agent's failure; its record is classed
// exogenous/base_red and input_required automations do not start a fix run
// for it. Any other outcome (it passes on the base, fails differently, the
// base cannot be found or checked out) is today's hold. Worker goroutine.

// baseRedCheck is a verify check that fails the same way on the merge base.
type baseRedCheck struct {
	Name     string
	Base     string // the merge base commit
	ExitCode int
	TimedOut bool
}

// failedCheckRecord is the one check record of v that failed, when the
// verdict failed on it alone.
func failedCheckRecord(v verifyVerdict) (attest.Record, bool) {
	if len(v.Failed) != 1 {
		return attest.Record{}, false
	}
	for _, r := range v.Records {
		if r.Kind == attest.KindCheck && !r.Passed() {
			return r, true
		}
	}
	return attest.Record{}, false
}

// sameFailure reports whether base failed the way run did: the same exit
// code, or both timed out. A check that could not start (a negative exit
// code without a timeout) proves nothing about the code.
func sameFailure(run, base attest.Record) bool {
	if base.Passed() || run.Passed() {
		return false
	}
	if run.TimedOut || base.TimedOut {
		return run.TimedOut && base.TimedOut
	}
	return run.ExitCode > 0 && run.ExitCode == base.ExitCode
}

// noReplaceGit is a daemon git command that ignores replacement objects
// (refs/replace): an agent's `git replace` cannot make the recorded base,
// the ancestry test or the checkout see other commits.
func noReplaceGit(ctx context.Context, dir string, args ...string) *exec.Cmd {
	cmd := gitexec.Command(ctx, dir, args...)
	cmd.Env = append(cmd.Env, "GIT_NO_REPLACE_OBJECTS=1")
	return cmd
}

// gitLine is noReplaceGit's trimmed output; an error carries git's stderr
// (redacted, bounded).
func gitLine(ctx context.Context, dir string, args ...string) (string, error) {
	out, err := noReplaceGit(ctx, dir, args...).Output()
	if err != nil {
		return "", gitError(args, err)
	}
	return strings.TrimSpace(string(out)), nil
}

// gitError is a failed git command with its stderr, redacted and bounded.
func gitError(args []string, err error) error {
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		if stderr := strings.TrimSpace(string(exit.Stderr)); stderr != "" {
			return fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, boundUTF8(logging.RedactString(stderr), 300))
		}
	}
	return fmt.Errorf("git %s: %w", strings.Join(args, " "), err)
}

// remoteBaseTimeout bounds the remote read of the base branch.
const remoteBaseTimeout = 30 * time.Second

// errNoCloneURL: the rerun needs the operator's workspace.clone_url; the
// worktree's own origin is agent-writable config and is never read.
var errNoCloneURL = errors.New("workspace.clone_url is not set (the worktree's own origin is never trusted)")

// lsRemoteRef runs `git ls-remote url ref` in a fresh empty directory with
// repository discovery stopped at it (no repository or its config, planted
// in a shared temp dir, can apply), never prompting for credentials, and
// returns the object id of the line whose ref name is EXACTLY ref ("" when
// none is: a pattern also tail-matches refs/heads/x/<branch>, tags, ...).
func lsRemoteRef(ctx context.Context, url, ref string) (string, error) {
	dir, err := os.MkdirTemp("", "itervox-ls-remote-")
	if err != nil {
		return "", fmt.Errorf("orchestrator: temp dir: %w", err)
	}
	defer func() { _ = os.RemoveAll(dir) }()
	args := []string{"ls-remote", url, ref}
	cmd := noReplaceGit(ctx, dir, args...)
	cmd.Env = append(cmd.Env, "GIT_TERMINAL_PROMPT=0", "GIT_CEILING_DIRECTORIES="+filepath.Dir(dir))
	raw, err := cmd.Output()
	if err != nil {
		return "", gitError([]string{"ls-remote", ref}, err) // never the URL
	}
	for _, line := range strings.Split(string(raw), "\n") {
		f := strings.Fields(line)
		if len(f) == 2 && f[1] == ref && isCommitHash(f[0]) {
			return f[0], nil
		}
	}
	return "", nil
}

// remoteBase resolves the commit the verify gate may rerun a failed check
// on from the REMOTE the operator configured (workspace.clone_url), never
// from local refs or the worktree's origin, which an agent can change: the
// head of the first of branches (then the remote's default, HEAD) that
// `git ls-remote` reports exactly. That commit must be in the local
// repository and an ancestor of the worktree's HEAD; it is returned with
// its tree. Any failure is an error and the caller skips the rerun: no
// fallback. Worker goroutine.
func (o *Orchestrator) remoteBase(ctx context.Context, wsPath string, branches []string) (verifyBaseRecord, error) {
	url := strings.TrimSpace(o.cfg.Workspace.CloneURL) // read-only after startup
	if url == "" {
		return verifyBaseRecord{}, errNoCloneURL
	}
	ctx, cancel := context.WithTimeout(ctx, remoteBaseTimeout)
	defer cancel()
	refs := make([]string, 0, len(branches)+1)
	for _, b := range branches {
		if b = strings.TrimSpace(b); b != "" && !slices.Contains(refs, "refs/heads/"+b) {
			refs = append(refs, "refs/heads/"+b)
		}
	}
	refs = append(refs, "HEAD")
	sha := ""
	var last error
	for _, ref := range refs {
		id, err := lsRemoteRef(ctx, url, ref)
		if err != nil {
			last = err
			continue
		}
		if id != "" {
			sha = id
			break
		}
	}
	if sha == "" {
		return verifyBaseRecord{}, fmt.Errorf("the base branch cannot be read from the remote (tried %s): %w", strings.Join(refs, ", "), errOrNone(last))
	}
	if _, err := gitLine(ctx, wsPath, "cat-file", "-e", sha+"^{commit}"); err != nil {
		return verifyBaseRecord{}, fmt.Errorf("the remote base %s is not in the local repository or cannot be read: %w", shortHash(sha), err)
	}
	head, err := gitLine(ctx, wsPath, "rev-parse", "--verify", "HEAD^{commit}")
	if err != nil {
		return verifyBaseRecord{}, fmt.Errorf("the worktree's HEAD cannot be read: %w", err)
	}
	switch anc, err := isAncestor(ctx, wsPath, sha, head); {
	case err != nil:
		return verifyBaseRecord{}, fmt.Errorf("whether the remote base %s is an ancestor of the head cannot be told: %w", shortHash(sha), err)
	case !anc:
		return verifyBaseRecord{}, fmt.Errorf("the remote base %s is not an ancestor of the worktree's head", shortHash(sha))
	}
	tree, err := gitLine(ctx, wsPath, "rev-parse", "--verify", sha+"^{tree}")
	if err != nil {
		return verifyBaseRecord{}, fmt.Errorf("the tree of the remote base %s cannot be read: %w", shortHash(sha), err)
	}
	return verifyBaseRecord{Base: sha, Tree: tree, Path: wsPath, RecordedAt: time.Now()}, nil
}

// isCommitHash reports whether s is a full SHA-1 or SHA-256 hex object id.
func isCommitHash(s string) bool {
	if len(s) != 40 && len(s) != 64 {
		return false
	}
	return strings.Trim(s, "0123456789abcdef") == ""
}

func errOrNone(err error) error {
	if err == nil {
		return errors.New("no base ref")
	}
	return err
}

// isAncestor reports whether commit a is an ancestor of (or is) commit b in
// wsPath's repository. git answers exit 1 for "not an ancestor"; any other
// failure is an error, not an answer.
func isAncestor(ctx context.Context, wsPath, a, b string) (bool, error) {
	err := noReplaceGit(ctx, wsPath, "merge-base", "--is-ancestor", a, b).Run()
	if err == nil {
		return true, nil
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 {
		return false, nil
	}
	return false, err
}

// verifyFailsOnBase reruns v's failed check on base, the base branch's head
// read from the remote (remoteBase, kept per worktree in
// verify_base_store.go), and reports whether it fails the same way there.
// Never a base read from local refs: an agent can write those.
func (o *Orchestrator) verifyFailsOnBase(ctx context.Context, wsPath string, run verifyRun, checks []config.VerifyCheck, v verifyVerdict, base verifyBaseRecord) (baseRedCheck, bool) {
	rec, ok := failedCheckRecord(v)
	if !ok || ctx.Err() != nil {
		return baseRedCheck{}, false
	}
	var check config.VerifyCheck
	for _, c := range checks {
		if c.Name == rec.Name {
			check = c
		}
	}
	if check.Name == "" {
		return baseRedCheck{}, false
	}
	logf := func(level, msg string) { o.logVerify(run, level, msg) }
	notRerun := func(why string) (baseRedCheck, bool) {
		logf("INFO", "worker: verify `"+check.Name+"`: not rerun on the base: "+logging.RedactString(why))
		return baseRedCheck{}, false
	}
	if base.Base == "" || base.Tree == "" {
		return notRerun("no base was read from the remote for this worktree")
	}
	head, err := gitLine(ctx, wsPath, "rev-parse", "--verify", "HEAD^{commit}")
	if err != nil || head == "" {
		return notRerun("the worktree's HEAD cannot be read: " + errString(err, "empty"))
	}
	switch anc, err := isAncestor(ctx, wsPath, base.Base, head); {
	case err != nil:
		return notRerun("whether the recorded base is an ancestor of the head cannot be told: " + err.Error())
	case !anc:
		return notRerun("the remote base recorded for this worktree is no longer an ancestor of its head")
	}
	// Under isolation the check runs confined, but the workspace hooks the
	// temporary worktree needs (after_create, before_remove) would run
	// outside the sandbox on code the run could have shaped: no rerun then.
	if agent.IsolationFrom(ctx) != nil && (strings.TrimSpace(o.cfg.Hooks.AfterCreate) != "" || strings.TrimSpace(o.cfg.Hooks.BeforeRemove) != "") {
		return notRerun("the workspace hooks cannot run inside the run's isolation")
	}
	if base.Base == head {
		// The head is the base: the run made no commit of its own beyond
		// it. Which commits are the run's cannot be told, so the base
		// proves nothing.
		return notRerun("the run's head is its merge base")
	}
	var baseRec attest.Record
	ran := false
	treeErr := error(nil)
	logf("INFO", fmt.Sprintf("worker: verify `%s`: failed; running it once on the merge base %s", check.Name, shortHash(base.Base)))
	werr := o.inTempWorktree(ctx, wsPath, base.Base, "itervox-verify-base-", "worker: verify: ", "the merge base", run.issue.Identifier, run.runLogID, logf,
		func(wt string) {
			// The checkout must be the tree recorded before any agent ran.
			tree, err := gitLine(ctx, wt, "rev-parse", "--verify", "HEAD^{tree}")
			switch {
			case err != nil:
				treeErr = fmt.Errorf("the checked-out tree cannot be read: %w", err)
				return
			case tree != base.Tree:
				treeErr = fmt.Errorf("the checked-out tree %s is not the recorded tree %s", shortHash(tree), shortHash(base.Tree))
				return
			}
			spec := attest.Spec{Name: check.Name, Shell: check.Run, Timeout: time.Duration(check.TimeoutMs) * time.Millisecond, TreeExcludes: verifyTreeExcludes}
			if iso := agent.IsolationFrom(ctx); iso != nil {
				spec.Wrap = iso.WrapArgv // confined like the run's own checks
			}
			baseRec, ran = attest.Run(ctx, wt, spec), true
		})
	if treeErr != nil {
		return notRerun(treeErr.Error())
	}
	if werr != nil || !ran || ctx.Err() != nil {
		logf("INFO", "worker: verify `"+check.Name+"`: could not run on the merge base: "+logging.RedactString(errString(werr, "interrupted")))
		return baseRedCheck{}, false
	}
	if !sameFailure(rec, baseRec) {
		logf("INFO", fmt.Sprintf("worker: verify `%s`: does not fail the same way on the merge base %s; the failure is the run's", check.Name, shortHash(base.Base)))
		return baseRedCheck{}, false
	}
	logf("WARN", fmt.Sprintf("worker: verify `%s`: fails the same way on the merge base %s; holding the run as blocked on its base", check.Name, shortHash(base.Base)))
	return baseRedCheck{Name: check.Name, Base: base.Base, ExitCode: baseRec.ExitCode, TimedOut: baseRec.TimedOut}, true
}

// baseRedHoldContext is the hold's question: blocked on its base.
func baseRedHoldContext(v verifyVerdict, b baseRedCheck) string {
	return fmt.Sprintf("Blocked on its base: the signed check `%s` failed, and it fails the same way on the merge base %s, "+
		"before this run's changes. The run is not blamed for it.\n- %s\n\n"+
		"Fix the base branch (or the check), then reply to resume; the checks run again when the run ends.",
		b.Name, shortHash(b.Base), strings.Join(v.Failed, "\n- "))
}

func errString(err error, fallback string) string {
	if err == nil {
		return fallback
	}
	return err.Error()
}
