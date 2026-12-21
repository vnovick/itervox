package orchestrator

import (
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/vnovick/itervox/internal/config"
)

// HandoffDirRelPath is the path (relative to the workspace root) where
// per-issue agent handoff files are stored. The directory is created lazily
// by the first agent that writes into it; it is committable via a .gitignore
// carve-out patched by `itervox init` and `itervox init --update`.
const HandoffDirRelPath = ".itervox/handoff"

// DefaultHandoffBudgetBytes caps the prerendered prior-handoff block injected
// into every worker's prompt when agent.handoff_budget_bytes is not set
// (#369). Approximately 30 KB ≈ 7-8K tokens, leaving room for the rest of
// the prompt context. The first handoff and the newest are kept; the ones
// between are dropped from the oldest, with a marker indicating truncation.
const DefaultHandoffBudgetBytes = config.DefaultHandoffBudgetBytes

// handoffRunTimestamp returns an ISO8601 timestamp safe for filenames
// (colons replaced with hyphens) at the given instant. The lexicographic
// sort order of these timestamps is identical to chronological order, so
// `filepath.Glob` results are already in dispatch order.
//
// Includes millisecond precision so rapid retries within the same wall-clock
// second produce distinct filenames. Without this, attempt N+1 dispatched
// in the same second as attempt N would write to the same path, and the
// terminal-state `.partial.md` rename would overwrite the prior attempt's
// partial deliverable.
func handoffRunTimestamp(t time.Time) string {
	return t.UTC().Format(handoffTimeLayout)
}

// handoffTimeLayout is the time at the start of a handoff file name:
// ISO8601 with the colons replaced, so names sort as they were written.
const handoffTimeLayout = "2006-01-02T15-04-05.000Z"

// ParseHandoffName reads a handoff file name as handoffPathFor writes it,
// <ISO8601>_<role>.md (<…>.partial.md once a run that did not finish left
// it): when it was written and by which role. Zero and "" for what the
// name does not say.
func ParseHandoffName(name string) (time.Time, string) {
	base := strings.TrimSuffix(strings.TrimSuffix(name, ".md"), ".partial")
	stamp, role, ok := strings.Cut(base, "_")
	if !ok {
		return time.Time{}, ""
	}
	at, err := time.Parse(handoffTimeLayout, stamp)
	if err != nil {
		return time.Time{}, role
	}
	return at, role
}

// handoffPathFor builds the canonical handoff file path (relative to the
// workspace root) for a given run timestamp and profile name. Profile name
// is slugified minimally — spaces become hyphens — so filenames are
// glob-friendly.
func handoffPathFor(runTimestamp, profileName string) string {
	role := strings.ReplaceAll(strings.TrimSpace(profileName), " ", "-")
	if role == "" {
		role = "agent"
	}
	return filepath.Join(HandoffDirRelPath, fmt.Sprintf("%s_%s.md", runTimestamp, role))
}

// buildRunContextBlock renders the per-run metadata block appended to every
// worker's prompt. The agent uses these values to decide where to write its
// own handoff deliverable.
func buildRunContextBlock(runTimestamp, handoffPath string) string {
	return strings.Join([]string{
		"## Run Context",
		"",
		fmt.Sprintf("- run.timestamp: `%s`", runTimestamp),
		fmt.Sprintf("- run.handoff_path: `%s`", handoffPath),
		fmt.Sprintf("- run.decisions_path: `%s`", decisionsPathFor(handoffPath)),
		"",
		"Write your deliverable Markdown to `run.handoff_path` before exiting.",
		"It will be visible to every subsequent agent on this branch as a prior handoff.",
		"",
		"Log each significant decision as you make it: append one line to `run.decisions_path`",
		"with four tab-separated fields — time (RFC 3339), the decision, why, and the alternative",
		"you considered. Operators read these as the run's decision timeline.",
	}, "\n")
}

// buildReviewVerdictBlock renders the instruction telling a reviewer where
// to record its machine-readable verdict (#58; every reviewer since #79).
//
// This block is REQUIRED for multi-reviewer setups to work: a reviewer that
// exits without writing this file is recorded as a BLOCK (fail-closed, see
// AdvanceReviewChain). Injecting the instruction automatically — rather than
// relying on every operator to document the path in their own
// INSTRUCTIONS.md — is what keeps enabling `reviewer_profiles` from silently
// blocking every issue.
func buildReviewVerdictBlock(verdictRelPath string) string {
	return strings.Join([]string{
		"## Review Verdict (required)",
		"",
		fmt.Sprintf("- run.review_verdict_path: `%s`", verdictRelPath),
		"",
		"Judge the change on its own merits; if other reviewers ran before you,",
		"do not assume they were right.",
		"",
		"You are read-only: do not edit files, commit, push or move the issue.",
		"Itervox flags a reviewer that changes the branch and counts its verdict",
		"as a block. Ask for fixes in your verdict instead; Itervox posts it on",
		"the issue for the implementer.",
		"",
		"Before exiting you MUST write JSON to `run.review_verdict_path`:",
		"",
		"```json",
		`{"verdict": "block", "reasons": ["what must change and why"],`,
		` "comments": [{"path": "internal/foo/bar.go", "line": 42, "priority": "P0", "body": "nil map write when cfg is empty"}]}`,
		"```",
		"",
		"`verdict` is `approve` or `block`. Anything else — including not writing",
		"the file at all — is recorded as `block`. `comments` is optional.",
		"",
		"Tag each comment with a `priority`:",
		"- `P0`: must fix; blocks merge. An `approve` with a P0 comment is recorded as `block`.",
		"- `P1`: should fix before merge.",
		"- `P2`: fix soon; can follow in another change.",
		"- `P3`: nit.",
	}, "\n")
}

// reviewVerdictRelPath returns the workspace-relative path a reviewer writes
// its verdict to. Every reviewer records a verdict (#79), a single one
// included: it is what Itervox posts on the issue.
func reviewVerdictRelPath(identifier, profileName string) string {
	return filepath.FromSlash(path.Join(ReviewRelDir(identifier, profileName), ReviewVerdictFileName))
}

// buildHandoffContextBlock reads the `.md` files in
// `<workspacePath>/.itervox/handoff/`, sorts them by filename (lexicographic
// equals chronological because the prefix is ISO8601), applies a byte budget
// (agent.handoff_budget_bytes, #369) and returns a `## Prior Agent Handoffs`
// Markdown block suitable for appending to the agent's prompt. Returns ""
// when no handoff files exist.
//
// What the budget keeps, in this order: the first handoff, which is
// usually the implementer's design (#369), cut to half the budget; the
// newest, cut to what is left; then the others from the newest back while
// they fit. So what is dropped is the oldest after the first, and a marker
// says how many.
//
// The agent wrote these files, so they are read as handoff_open.go reads:
// regular files inside the worktree only (a symlink, or a handoff directory
// that leads elsewhere, is no handoff), never blocking on a FIFO. Each is
// redacted and cut to the budget, and a file past the budget is not read.
//
// Files with the `.partial.md` suffix (recorded when a prior worker exited
// non-success mid-deliverable) are included and explicitly marked so the
// agent does not mistake them for completed work.
func buildHandoffContextBlock(workspacePath string, budget int) string {
	if budget <= 0 {
		budget = DefaultHandoffBudgetBytes
	}
	root, names := listHandoffs(workspacePath, func(n string) bool { return strings.HasSuffix(n, ".md") })
	if root == nil {
		// No handoff dir yet — first agent in the pipeline. Not an error.
		return ""
	}
	defer func() { _ = root.Close() }()

	read := func(name string, limit int) (string, bool) {
		body, cut, err := handoffPromptBody(root, name, limit)
		if err != nil {
			if !errors.Is(err, fs.ErrNotExist) {
				slog.Warn("handoff: skipping unreadable file", "path", HandoffDirRelPath+"/"+name, "error", err)
			}
			return "", false
		}
		marker := ""
		if strings.HasSuffix(name, ".partial.md") {
			marker = " (partial — prior agent exited before completing this deliverable)"
		}
		if cut {
			body += handoffCutNote(name)
		}
		return fmt.Sprintf("### %s%s\n\n%s", name, marker, body), true
	}

	// The first readable handoff: pinned, within half the budget, while a
	// newer one exists (alone it is the newest and gets the whole budget).
	first, firstIdx := "", -1
	if len(names) > 1 {
		for i := 0; i < len(names)-1 && firstIdx < 0; i++ {
			if p, ok := read(names[i], budget/2); ok {
				first, firstIdx = p, i
			}
		}
	}
	// The newest readable one, always kept, cut to what the first left.
	newest, newestIdx := "", -1
	for i := len(names) - 1; i > firstIdx && newestIdx < 0; i-- {
		if p, ok := read(names[i], max(budget-len(first), budget/2)); ok {
			newest, newestIdx = p, i
		}
	}
	if newestIdx < 0 && firstIdx >= 0 { // only the first could be read: alone, it gets the whole budget
		if p, ok := read(names[firstIdx], budget); ok {
			newest, newestIdx = p, firstIdx
		}
		first, firstIdx = "", -1
	}
	if newestIdx < 0 {
		return ""
	}
	// Then the ones between, from the newest back, while they fit.
	pieces := []string{newest} // newest first
	totalBytes := len(first) + len(newest)
	dropped := 0
	for i := newestIdx - 1; i > firstIdx; i-- {
		p, ok := read(names[i], budget)
		if !ok {
			continue
		}
		if totalBytes+len(p) > budget {
			dropped = i - firstIdx // i, i-1, … down to just after the first
			break
		}
		pieces = append(pieces, p)
		totalBytes += len(p)
	}
	slices.Reverse(pieces)

	var b strings.Builder
	b.WriteString("## Prior Agent Handoffs\n\n")
	b.WriteString("Listed in chronological order (oldest first). Each file is one prior agent's deliverable on this issue's branch.\n")
	if first != "" {
		b.WriteString("\n")
		b.WriteString(first)
		b.WriteString("\n")
	}
	if dropped > 0 {
		what := "earlier handoffs"
		if first != "" {
			what = "handoffs after the first"
		}
		fmt.Fprintf(&b, "\n_[%d %s truncated to fit budget — see `.itervox/handoff/` for full history]_\n", dropped, what)
	}
	for _, p := range pieces {
		b.WriteString("\n")
		b.WriteString(p)
		b.WriteString("\n")
	}
	return strings.TrimRight(b.String(), "\n")
}

// handoffCutNote ends a handoff cut to fit a prompt block.
func handoffCutNote(name string) string {
	return "\n\n_(cut to fit; the whole file is `" + HandoffDirRelPath + "/" + name + "`)_"
}

// synthesizedHandoffHeader marks a handoff the orchestrator wrote on the
// agent's behalf. Subsequent agents (and humans) can distinguish it from a
// deliverable the agent authored itself.
const synthesizedHandoffHeader = "> **Synthesized handoff** — the agent exited successfully without writing " +
	"its handoff deliverable. The orchestrator captured the session summary instead " +
	"(spec F2: updating shared state is part of the definition of done)."

// ensureHandoffOnSuccess enforces F2 ("update the shared state MUST be part
// of the definition of done") on the worker success path: if the run's
// handoff file is missing or empty, the orchestrator synthesizes one from
// the session summary, marked as synthesized. Returns synthesized=true when
// a file was written. A non-empty agent-authored handoff is never touched.
func ensureHandoffOnSuccess(workspacePath, handoffRelPath, sessionSummary string) (synthesized bool, err error) {
	if workspacePath == "" || handoffRelPath == "" {
		return false, nil
	}
	root, err := os.OpenRoot(workspacePath)
	if err != nil {
		return false, fmt.Errorf("handoff: open the workspace: %w", err)
	}
	defer func() { _ = root.Close() }()
	rel := filepath.ToSlash(handoffRelPath)
	switch info, statErr := root.Lstat(rel); {
	case statErr == nil && info.Mode().IsRegular() && info.Size() > 0:
		return false, nil // agent wrote its own handoff — done is done
	case statErr == nil && info.IsDir():
		return false, fmt.Errorf("handoff: %s is a directory, not a handoff", rel)
	}
	// Absent, empty, or not a regular file (a symlink, a FIFO): the
	// synthesized handoff replaces what is there and is never written
	// through it, so a symlink the agent left at its own handoff path
	// cannot make the daemon write outside the worktree.
	body := strings.TrimSpace(sessionSummary)
	if body == "" {
		body = "_The agent produced no session summary for this run._"
	}
	content := synthesizedHandoffHeader + "\n\n" + body + "\n"
	if err := writeInRoot(root, rel, []byte(content), 0o644); err != nil {
		return false, fmt.Errorf("handoff: write synthesized handoff: %w", err)
	}
	return true, nil
}

// markHandoffPartial renames the worker's in-flight handoff file to
// `<basename>.partial.md` so subsequent agents see it as an incomplete
// deliverable. Called by the worker when it exits with a non-success
// reason that is not `TerminalInputRequired` (input-required is a
// pause/resume, not a failure — its handoff stays as-is).
//
// No-op when the file does not exist (agent never wrote it) or is
// already marked partial.
func markHandoffPartial(workspacePath, handoffRelPath string) error {
	if workspacePath == "" || handoffRelPath == "" {
		return nil
	}
	src := filepath.ToSlash(handoffRelPath)
	if strings.HasSuffix(src, ".partial.md") {
		return nil
	}
	root, err := os.OpenRoot(workspacePath)
	if err != nil {
		return fmt.Errorf("handoff: open the workspace: %w", err)
	}
	defer func() { _ = root.Close() }()
	info, err := root.Lstat(src)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("handoff: stat %s: %w", src, err)
	}
	if info.IsDir() {
		return nil
	}
	dst := strings.TrimSuffix(src, ".md") + ".partial.md"
	if err := root.Rename(src, dst); err != nil {
		return fmt.Errorf("handoff: rename to partial %s: %w", src, err)
	}
	return nil
}

// markLatestHandoffPartial finds the most recent (by mtime) handoff file
// authored by the named profile in `<workspacePath>/.itervox/handoff/`
// and renames it to `<basename>.partial.md`. Used by the orchestrator
// when a worker exits with a non-success terminal reason (TerminalFailed,
// TerminalStalled) — including the stall case where the orchestrator
// synthesizes the exit event itself rather than the worker.
//
// `notBefore` gates which files are eligible: only files with `mtime >=
// notBefore` are considered. The orchestrator passes the worker's
// `StartedAt` here so a failed worker that did NOT write its own handoff
// cannot accidentally rename a predecessor's complete handoff to
// `.partial.md`. Passing the zero time disables the gate (legacy behavior;
// used in tests that don't model worker lifetime).
//
// No-op when: no matching files exist (agent never wrote one), no matching
// files are newer than notBefore, or the workspace path is empty.
// The function is filesystem-driven so it does not require the
// orchestrator to remember each worker's exact run timestamp.
// handoffMtimeSlack widens the notBefore gate below. File mtimes come from
// the kernel's coarse clock, which trails time.Now by up to a few
// milliseconds (one scheduler tick) on Linux, and some filesystems store
// coarser times still. Without it, a handoff written in the first moments
// of a run read as older than the run itself and was never marked partial.
// The gate only has to exclude a predecessor's handoff of the same profile,
// written well before this run started.
const handoffMtimeSlack = time.Second

func markLatestHandoffPartial(workspacePath, profileName string, notBefore time.Time) error {
	if workspacePath == "" {
		return nil
	}
	role := strings.ReplaceAll(strings.TrimSpace(profileName), " ", "-")
	if role == "" {
		role = "agent"
	}
	suffix := "_" + role + ".md"
	root, names := listHandoffs(workspacePath, func(n string) bool { return strings.HasSuffix(n, suffix) })
	if root == nil {
		return nil
	}
	defer func() { _ = root.Close() }()

	var (
		latestName string
		latestMod  time.Time
	)
	for _, name := range names {
		info, err := root.Lstat(HandoffDirRelPath + "/" + name)
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		mod := info.ModTime()
		// Gate: ignore files older than the current worker started. They
		// belong to predecessor runs whose handoffs should remain intact.
		if !notBefore.IsZero() && mod.Before(notBefore.Add(-handoffMtimeSlack)) {
			continue
		}
		if mod.After(latestMod) {
			latestName = name
			latestMod = mod
		}
	}
	if latestName == "" {
		return nil
	}
	return markHandoffPartial(workspacePath, HandoffDirRelPath+"/"+latestName)
}
