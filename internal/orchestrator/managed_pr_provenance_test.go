package orchestrator

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/agent"
	"github.com/vnovick/itervox/internal/config"
	"github.com/vnovick/itervox/internal/domain"
	"github.com/vnovick/itervox/internal/gitexec"
	"github.com/vnovick/itervox/internal/logbuffer"
	"github.com/vnovick/itervox/internal/tracker"
)

// TestManagedPRProvenance (#398): a managed PR is trusted only for the
// issue whose run opened it on its daemon-derived head; a later run of
// that issue that merely finds it keeps the trust, a run of another issue
// that finds it neither takes the record over nor gains the trust, and the
// trust survives the ledger. A record from before #398 (or with only the
// older daemon_opened mark) loads untrusted.
func TestManagedPRProvenance(t *testing.T) {
	o, state, issue := prEventsHarness(t)
	now := time.Now()
	recordManagedPR(&state, nil, &RunEntry{Issue: issue, PRURL: testPRURL}, now)
	assert.Empty(t, state.ManagedPRs[testPRURL].DaemonOpenedFor, "a found PR is not daemon-opened")
	recordManagedPR(&state, nil, &RunEntry{Issue: issue, PRURL: testPRURL, PRDaemonHead: "itervox/eng-1", BranchName: "itervox/eng-1"}, now)
	assert.Equal(t, "ENG-1", state.ManagedPRs[testPRURL].DaemonOpenedFor)
	assert.Equal(t, "itervox/eng-1", state.ManagedPRs[testPRURL].DaemonHead)
	recordManagedPR(&state, nil, &RunEntry{Issue: issue, PRURL: testPRURL}, now)
	assert.Equal(t, "ENG-1", state.ManagedPRs[testPRURL].DaemonOpenedFor, "the same issue finding it again keeps the trust")

	other := issue
	other.ID, other.Identifier = "id-9", "ENG-9"
	recordManagedPR(&state, nil, &RunEntry{Issue: other, PRURL: testPRURL, BranchName: "eng-9-branch"}, now)
	rec := state.ManagedPRs[testPRURL]
	assert.Equal(t, "ENG-1", rec.Identifier, "another issue's run that found it does not take it over")
	assert.Equal(t, "itervox/eng-1", rec.Branch)
	assert.Equal(t, "ENG-1", rec.DaemonOpenedFor, "and gains no trust: the record stays ENG-1's")

	// A trusted record (seeded for ENG-1) that ENG-9's run finds is not
	// handed over: owner and trust stay ENG-1's, so ENG-9 never inherits.
	const found = "https://github.com/o/r/pull/31"
	recordManagedPR(&state, nil, &RunEntry{Issue: issue, PRURL: found, PRDaemonHead: "itervox/eng-1", BranchName: "itervox/eng-1"}, now)
	require.Equal(t, "ENG-1", state.ManagedPRs[found].DaemonOpenedFor)
	recordManagedPR(&state, nil, &RunEntry{Issue: other, PRURL: found, BranchName: "eng-9-x"}, now)
	assert.Equal(t, "ENG-1", state.ManagedPRs[found].Identifier, "not reassigned")
	assert.Equal(t, "ENG-1", state.ManagedPRs[found].DaemonOpenedFor, "ENG-9 inherits no trust")
	// An UNTRUSTED found record can be reassigned to the issue that finds
	// it, and gains no trust by that.
	const untrusted = "https://github.com/o/r/pull/32"
	recordManagedPR(&state, nil, &RunEntry{Issue: issue, PRURL: untrusted}, now)
	require.Equal(t, "ENG-1", state.ManagedPRs[untrusted].Identifier)
	recordManagedPR(&state, nil, &RunEntry{Issue: other, PRURL: untrusted, BranchName: "eng-9-x"}, now)
	assert.Equal(t, "ENG-9", state.ManagedPRs[untrusted].Identifier, "an untrusted record moves to the issue that finds it")
	assert.Equal(t, "eng-9-x", state.ManagedPRs[untrusted].Branch)
	assert.Empty(t, state.ManagedPRs[untrusted].DaemonOpenedFor, "and gains no trust")
	// Only ENG-9's own daemon-opened run makes it ENG-9's.
	recordManagedPR(&state, nil, &RunEntry{Issue: other, PRURL: found, PRDaemonHead: "itervox/eng-9"}, now)
	assert.Equal(t, "ENG-9", state.ManagedPRs[found].DaemonOpenedFor)
	assert.Equal(t, "ENG-9", state.ManagedPRs[found].Identifier)

	path := filepath.Join(t.TempDir(), "pr_events.json")
	o.SetPREventsFile(path)
	o.savePREventsToDisk(state.Clone())
	o2, fresh, _ := prEventsHarness(t)
	o2.SetPREventsFile(path)
	fresh = o2.loadPREventsFromDisk(fresh)
	assert.Equal(t, "ENG-1", fresh.ManagedPRs[testPRURL].DaemonOpenedFor, "persisted")
	assert.Equal(t, "itervox/eng-1", fresh.ManagedPRs[testPRURL].DaemonHead, "persisted")

	old := `{"managed_prs":{"` + testPRURL + `":{"pr_url":"` + testPRURL + `","identifier":"ENG-1","daemon_opened":true,"since":"2026-01-01T00:00:00Z","recorded_at":"2026-01-01T00:00:00Z"}}}`
	require.NoError(t, os.WriteFile(path, []byte(old), 0o600))
	o3, older, _ := prEventsHarness(t)
	o3.SetPREventsFile(path)
	older = o3.loadPREventsFromDisk(older)
	require.Contains(t, older.ManagedPRs, testPRURL)
	assert.Empty(t, older.ManagedPRs[testPRURL].DaemonOpenedFor, "an older record is untrusted")
}

// TestResolvePRRepo (#398): the project's repository comes from
// clone_url, else the origin remote of workspace.root or of WORKFLOW.md's
// directory, else gh; nothing found is "" (the detector then follows no
// link).
func TestResolvePRRepo(t *testing.T) {
	noGH := func(context.Context, string) (string, error) { return "", errors.New("gh: not a git repository") }
	repoOf := func(c *config.Config, gh func(context.Context, string) (string, error)) string {
		r, _ := resolvePRRepo(t.Context(), c, gh)
		return r
	}
	c := &config.Config{}
	c.Workspace.CloneURL = "https://user:token@GitHub.com:443/Org/Repo.git/"
	assert.Equal(t, "org/repo", repoOf(c, noGH))

	repo := t.TempDir()
	require.NoError(t, gitexec.Command(t.Context(), repo, "init", "-q").Run())
	require.NoError(t, gitexec.Command(t.Context(), repo, "remote", "add", "origin", "git@github.com:acme/app.git").Run())
	c = &config.Config{}
	c.Workspace.CloneURL = "/srv/bare.git" // a local path names no GitHub repository
	c.Workspace.Root = repo
	assert.Equal(t, "acme/app", repoOf(c, noGH))
	c = &config.Config{WorkflowPath: filepath.Join(repo, "WORKFLOW.md")}
	assert.Equal(t, "acme/app", repoOf(c, noGH))

	plain := t.TempDir()
	c = &config.Config{WorkflowPath: filepath.Join(plain, "WORKFLOW.md")}
	asked := ""
	assert.Equal(t, "x/y", repoOf(c, func(_ context.Context, dir string) (string, error) {
		asked = dir
		return "https://github.com/x/y\n", nil
	}))
	assert.Equal(t, plain, asked)
	r, err := resolvePRRepo(t.Context(), c, noGH)
	assert.Empty(t, r, "unknown: fail closed")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "gh: not a git repository", "the real reason is kept")
	assert.Empty(t, repoOf(c, func(context.Context, string) (string, error) { return "not a repo", nil }))
	assert.Empty(t, repoOf(nil, noGH))

	// Item 2: gh's URL is passed as is: a GitHub Enterprise repository is
	// no github.com repository, whatever its owner/name.
	assert.Empty(t, repoOf(c, func(context.Context, string) (string, error) { return "https://ghe.example.com/o/r\n", nil }))
	r, err = resolvePRRepo(t.Context(), c, func(context.Context, string) (string, error) { return "https://ghe.example.com/o/r", nil })
	assert.Empty(t, r)
	assert.ErrorContains(t, err, "not a github.com repository")
}

// TestPRRepoRetriesAfterCancelledFirstResolve (#398): a first call whose
// context is already cancelled answers "" and keeps nothing; a later live
// call reads the repository and keeps it (gh is not asked again).
func TestPRRepoRetriesAfterCancelledFirstResolve(t *testing.T) {
	o := New(&config.Config{WorkflowPath: filepath.Join(t.TempDir(), "WORKFLOW.md")}, tracker.NewMemoryTracker(nil, nil, nil), doneAgent{}, nil)
	calls := 0
	o.prRepoGH = func(context.Context, string) (string, error) { calls++; return "https://github.com/o/r", nil }
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	assert.Empty(t, o.prRepo(cancelled))
	assert.Equal(t, "o/r", o.prRepo(context.Background()))
	assert.Equal(t, "o/r", o.prRepo(context.Background()))
	assert.Equal(t, 1, calls, "a found repository is kept")
}

// TestPRRepoReadOutlivesTheCallersContext (#398): the read has its own
// timeout: the caller's context ending while gh is still answering does
// not end the read, and the repository it finds is kept.
func TestPRRepoReadOutlivesTheCallersContext(t *testing.T) {
	o := New(&config.Config{WorkflowPath: filepath.Join(t.TempDir(), "WORKFLOW.md")}, tracker.NewMemoryTracker(nil, nil, nil), doneAgent{}, nil)
	entered, release := make(chan struct{}), make(chan struct{})
	o.prRepoGH = func(ctx context.Context, _ string) (string, error) {
		close(entered)
		select {
		case <-release:
			return "https://github.com/o/r", nil
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
	caller, cancel := context.WithCancel(context.Background())
	got := make(chan string, 1)
	go func() { got <- o.prRepo(caller) }()
	<-entered
	cancel()
	time.Sleep(20 * time.Millisecond) // a read on the caller's context would end now
	close(release)
	assert.Equal(t, "o/r", <-got)
	assert.Equal(t, "o/r", o.prRepo(context.Background()), "kept")
}

// TestPRRepoConcurrentCallersReadOnce (#398, run with -race): while one
// caller reads, another gets "" at once (fail closed, no second gh call);
// the first caller's result is kept for both afterwards.
func TestPRRepoConcurrentCallersReadOnce(t *testing.T) {
	o := New(&config.Config{WorkflowPath: filepath.Join(t.TempDir(), "WORKFLOW.md")}, tracker.NewMemoryTracker(nil, nil, nil), doneAgent{}, nil)
	var calls atomic.Int32
	entered, release := make(chan struct{}), make(chan struct{})
	o.prRepoGH = func(context.Context, string) (string, error) {
		if calls.Add(1) == 1 {
			close(entered)
		}
		<-release
		return "https://github.com/o/r", nil
	}
	first := make(chan string, 1)
	go func() { first <- o.prRepo(context.Background()) }()
	<-entered
	second := make(chan string, 1)
	go func() { second <- o.prRepo(context.Background()) }()
	select {
	case got := <-second:
		assert.Empty(t, got, "a second caller does not read while the first reads")
	case <-time.After(2 * time.Second):
		close(release)
		t.Fatal("a second caller waited on (or started) another read")
	}
	close(release)
	assert.Equal(t, "o/r", <-first)
	assert.Equal(t, "o/r", o.prRepo(context.Background()))
	assert.Equal(t, int32(1), calls.Load(), "exactly one gh call")
}

// TestPRRepoErrorsCarryStderr (#398): a failing git or gh's stderr reaches
// the reason (redacted, bounded), not only "exit status 1".
func TestPRRepoErrorsCarryStderr(t *testing.T) {
	ghDir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(ghDir, "gh"),
		[]byte("#!/bin/sh\necho 'HTTP 502: Bad Gateway (https://api.github.com/graphql)' >&2\nexit 1\n"), 0o755))
	t.Setenv("PATH", ghDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	_, err := ghRepoURL(t.Context(), t.TempDir())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "HTTP 502")

	long := strings.Repeat("x", 2*maxStderrInReason)
	require.NoError(t, os.WriteFile(filepath.Join(ghDir, "gh"), []byte("#!/bin/sh\necho '"+long+"' >&2\nexit 1\n"), 0o755))
	_, err = ghRepoURL(t.Context(), t.TempDir())
	require.Error(t, err)
	assert.LessOrEqual(t, len(err.Error()), maxStderrInReason+len("…"), "bounded")

	// A cut that lands inside a multi-byte character backs up to its start.
	wide := strings.Repeat("x", maxStderrInReason-len("exit status 1: ")-1) + "é"
	require.NoError(t, os.WriteFile(filepath.Join(ghDir, "gh"), []byte("#!/bin/sh\necho '"+wide+"' >&2\nexit 1\n"), 0o755))
	_, err = ghRepoURL(t.Context(), t.TempDir())
	require.Error(t, err)
	assert.True(t, utf8.ValidString(err.Error()), "no split character: %q", err.Error())
	assert.True(t, strings.HasSuffix(err.Error(), "…"), "the cut happened")
	assert.NotContains(t, err.Error(), "é", "the cut landed inside é and backed up")

	// git's own stderr, from a real git in a directory that is no repository.
	_, err = resolvePRRepo(t.Context(), &config.Config{WorkflowPath: filepath.Join(t.TempDir(), "WORKFLOW.md")}, ghRepoURL)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "not a git repository", "git's stderr")
	assert.Contains(t, err.Error(), strings.Repeat("x", 50), "and gh's own stderr, not just \"exit status\"")
}

// TestPRRepoFailureIsLoggedOnceAndRetried (#398): a failed read is not
// kept: it is logged once (with the real error), not retried within
// prRepoRetryGap, and read again after it.
func TestPRRepoFailureIsLoggedOnceAndRetried(t *testing.T) {
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })

	o := New(&config.Config{WorkflowPath: filepath.Join(t.TempDir(), "WORKFLOW.md")}, tracker.NewMemoryTracker(nil, nil, nil), doneAgent{}, nil)
	calls, fail := 0, true
	o.prRepoGH = func(context.Context, string) (string, error) {
		calls++
		if fail {
			return "", errors.New("gh: HTTP 502 transient")
		}
		return "https://github.com/o/r", nil
	}
	assert.Empty(t, o.prRepo(context.Background()))
	assert.Empty(t, o.prRepo(context.Background()))
	assert.Equal(t, 1, calls, "no read again within the retry gap")
	assert.Equal(t, 1, strings.Count(buf.String(), "could not be read"), "logged once")
	assert.Contains(t, buf.String(), "HTTP 502 transient", "with the real error")

	o.prRepoMu.Lock()
	o.prRepoNextTry = time.Time{} // the gap has passed
	o.prRepoMu.Unlock()
	assert.Empty(t, o.prRepo(context.Background()))
	assert.Equal(t, 2, calls, "retried after the gap")
	assert.Equal(t, 1, strings.Count(buf.String(), "could not be read"), "still once for this run of failures")

	fail = false
	o.prRepoMu.Lock()
	o.prRepoNextTry = time.Time{}
	o.prRepoMu.Unlock()
	assert.Equal(t, "o/r", o.prRepo(context.Background()), "a later read that works is kept")
}

// doneAgent finishes its turn at once.
type doneAgent struct{}

func (doneAgent) RunTurn(context.Context, agent.Logger, func(agent.TurnResult), *string, string, string, string, string, string, int, int, agent.PermissionMode) (agent.TurnResult, error) {
	return agent.TurnResult{InputTokens: 1, OutputTokens: 1, ResultText: "done"}, nil
}

// TestWorkerMarksADaemonOpenedPR (#398): the run's exit says the daemon
// opened the PR it carries only when the daemon itself opened it (here
// `itervox run`'s OpenPR).
func TestWorkerMarksADaemonOpenedPR(t *testing.T) {
	cfg := automationBaseCfg()
	cfg.Agent.MaxTurns = 1
	cfg.Tracker.CompletionState = "Done"
	cfg.Agent.Profiles["implementer"] = config.AgentProfile{Command: "claude"}
	cfg.Workspace.CloneURL = "https://github.com/o/r.git" // the project's repository
	// The issue links another repository's PR: the detector never asks gh
	// about it (a fake gh records every call).
	desc := "see https://github.com/evil/repo/pull/9"
	issue := domain.Issue{ID: "id1", Identifier: "ENG-1", Title: "T", State: "In Progress", Description: &desc}
	ghDir := t.TempDir()
	ghLog := filepath.Join(ghDir, "calls")
	require.NoError(t, os.WriteFile(filepath.Join(ghDir, "gh"), []byte("#!/bin/sh\necho \"$*\" >> '"+ghLog+"'\nexit 1\n"), 0o755))
	t.Setenv("PATH", ghDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	mt := tracker.NewMemoryTracker([]domain.Issue{issue}, cfg.Tracker.ActiveStates, cfg.Tracker.TerminalStates)
	o := New(cfg, mt, doneAgent{}, oneWorkspace{path: t.TempDir()})
	o.logBuf = logbuffer.New()
	o.SetOneShot(OneShot{OpenPR: func(context.Context, string, string, domain.Issue) (string, error) {
		return "https://github.com/o/r/pull/77", nil
	}})
	o.events = make(chan OrchestratorEvent, 64)
	o.workersWg.Add(issue.Identifier)
	o.runWorker(t.Context(), issue, 0, "", "claude", "claude", "implementer", false, nil, nil, nil) // the PR check runs
	for {
		select {
		case ev := <-o.events:
			if ev.Type != EventWorkerExited {
				continue
			}
			require.NotNil(t, ev.RunEntry)
			assert.Equal(t, "https://github.com/o/r/pull/77", ev.RunEntry.PRURL)
			assert.Equal(t, "itervox/eng-1", ev.RunEntry.PRDaemonHead, "opened by the daemon on its derived branch")
			calls, _ := os.ReadFile(ghLog)
			assert.NotContains(t, string(calls), "evil/repo", "another repository's PR is never looked up")
			return
		default:
			t.Fatal("no exit")
		}
	}
}

// githubWorkflowPathIn is githubWorkflowPath for this package's tests.
func githubWorkflowPathIn(t *testing.T, slug string) string {
	t.Helper()
	dir := t.TempDir()
	require.NoError(t, gitexec.Command(context.Background(), dir, "init", "-q").Run())
	require.NoError(t, gitexec.Command(context.Background(), dir, "remote", "add", "origin", "https://github.com/"+slug+".git").Run())
	return filepath.Join(dir, "WORKFLOW.md")
}

// TestWorkerDoesNotMarkAFoundPR (#398): a PR the run finds open for its
// branch (an agent opened it) is carried by the exit, but never as one the
// daemon opened, even on the daemon-derived branch; the daemon's own
// opener is not called.
func TestWorkerDoesNotMarkAFoundPR(t *testing.T) {
	cfg := automationBaseCfg()
	cfg.Agent.MaxTurns = 1
	cfg.Tracker.CompletionState = "Done"
	cfg.Agent.Profiles["implementer"] = config.AgentProfile{Command: "claude"}
	issue := domain.Issue{ID: "id1", Identifier: "ENG-1", Title: "T", State: "In Progress"}
	ws := t.TempDir()
	require.NoError(t, gitexec.Command(t.Context(), ws, "init", "-q", "-b", "itervox/eng-1").Run())
	ghDir := t.TempDir()
	const found = "https://github.com/o/r/pull/55"
	require.NoError(t, os.WriteFile(filepath.Join(ghDir, "gh"), []byte(
		"#!/bin/sh\ncase \"$*\" in *url,state*) echo "+found+" ;; *) exit 1 ;; esac\n"), 0o755))
	t.Setenv("PATH", ghDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	mt := tracker.NewMemoryTracker([]domain.Issue{issue}, cfg.Tracker.ActiveStates, cfg.Tracker.TerminalStates)
	o := New(cfg, mt, doneAgent{}, oneWorkspace{path: ws})
	o.logBuf = logbuffer.New()
	o.SetOneShot(OneShot{OpenPR: func(context.Context, string, string, domain.Issue) (string, error) {
		t.Fatal("the daemon's opener must not run when a PR was found")
		return "", nil
	}})
	o.events = make(chan OrchestratorEvent, 64)
	o.workersWg.Add(issue.Identifier)
	o.runWorker(t.Context(), issue, 0, "", "claude", "claude", "implementer", true, nil, nil, nil)
	for {
		select {
		case ev := <-o.events:
			if ev.Type != EventWorkerExited {
				continue
			}
			require.NotNil(t, ev.RunEntry)
			assert.Equal(t, found, ev.RunEntry.PRURL)
			assert.Empty(t, ev.RunEntry.PRDaemonHead, "a found PR is never daemon-opened")
			return
		default:
			t.Fatal("no exit")
		}
	}
}
