package guardrails

import (
	"bytes"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// An agent's push and a daemon push of the same commits are explained the
// same way: a human-lane push that also changes second_opinion files lists
// those lane rules too, whichever path pushed it.
func TestAgentPushReasonsMatchDaemonPushReasons(t *testing.T) {
	r := newLaneRig(t, nil, false)
	r.writeCommit(".github/workflows/ci.yml", "jobs:\n  test:\n    continue-on-error: true\n", "ci")
	r.writeCommit("auth/token.go", "package auth\n", "auth")
	head := strings.TrimSpace(git(t, r.work, "rev-parse", "HEAD"))
	bases := []string{"origin/main", "main"}
	const branch = "itervox/eng-1"

	agent, agentTotal, err := AgentPushReasons(r.work, []PushedRef{{RemoteRef: "refs/heads/" + branch, LocalSHA: head}}, testLanes, bases)
	require.NoError(t, err)
	daemon, daemonTotal := PushReasons(r.work, branch, head, "", testLanes, bases,
		ClassifyPush(r.work, branch, head, "", testLanes, bases))

	assert.Equal(t, []string{
		".github/workflows/ci.yml:3: failure ignored in a CI workflow (continue-on-error / allow_failure: true) [ci_continue_on_error]",
		".github/workflows/ci.yml matched .github/** → human",
		"auth/token.go matched auth/** → second_opinion",
	}, LaneReasonLines(agent, agentTotal, MaxLaneReasonsShown))
	assert.Equal(t, daemon, agent)
	assert.Equal(t, daemonTotal, agentTotal)
}

// ErrPushReasonsUnavailable carries its cause, so the daemon's log line
// says which ref and why, and errors.Is still matches.
func TestAgentPushReasonsUnavailableSaysWhy(t *testing.T) {
	r := newLaneRig(t, nil, false)
	head := strings.TrimSpace(git(t, r.work, "rev-parse", "HEAD"))
	bases := []string{"origin/main", "main"}
	for name, c := range map[string]struct {
		refs []PushedRef
		want []string
	}{
		"none":           {nil, []string{"0 refs named"}},
		"malformed":      {[]PushedRef{{RemoteRef: "refs/heads/a..b", LocalSHA: head}}, []string{"malformed ref", `"refs/heads/a..b"`}},
		"unknown commit": {[]PushedRef{{RemoteRef: "refs/heads/x", LocalSHA: strings.Repeat("ab", 20)}}, []string{"refs/heads/x", "commit abababababab not in the worktree", "exit status"}},
	} {
		_, _, err := AgentPushReasons(r.work, c.refs, testLanes, bases)
		require.ErrorIs(t, err, ErrPushReasonsUnavailable, name)
		for _, w := range c.want {
			assert.Contains(t, err.Error(), w, name)
		}
	}
}

// failingAuditRepo is a laneRepo whose audit fails.
type failingAuditRepo struct{}

func (failingAuditRepo) MergeBase(_, _ string) (string, bool) { return strings.Repeat("1", 40), true }
func (failingAuditRepo) ChangedPaths(_, _ string) ([]string, error) {
	return []string{".github/workflows/ci.yml"}, nil
}
func (failingAuditRepo) AuditRange(_, _ string) ([]AuditFinding, error) {
	return nil, errors.New("unexpected hunk header")
}

// A pushed range whose audit fails adds no finding, and the failure is
// logged (with the ref and the cause), never dropped silently.
func TestPushFindingsLogsAnAuditFailure(t *testing.T) {
	var logs bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	defer slog.SetDefault(prev)

	p := Policy{Lanes: testLanes, BaseRefs: []string{"origin/main"}}
	kept, total := p.pushFindings([]RefUpdate{{LocalRef: "refs/heads/x", LocalSHA: strings.Repeat("2", 40),
		RemoteRef: "refs/heads/x", RemoteSHA: strings.Repeat("0", 40)}}, failingAuditRepo{})
	assert.Empty(t, kept)
	assert.Zero(t, total)
	assert.Contains(t, logs.String(), "cannot audit a pushed range")
	assert.Contains(t, logs.String(), "refs/heads/x")
	assert.Contains(t, logs.String(), "unexpected hunk header")
}

// An untracked file that cannot be read is not passed off as audited: it
// is reported not read (the audit is then Truncated), while a file removed
// since it was listed has nothing left to audit.
func TestReadUntrackedUnreadableIsNotRead(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "f"), []byte("continue-on-error: true\n"), 0o644))
	root, err := os.OpenRoot(dir)
	require.NoError(t, err)
	defer func() { _ = root.Close() }()

	_, lerr := root.Lstat("f/x")
	require.Error(t, lerr)
	require.NotErrorIs(t, lerr, os.ErrNotExist, "the fixture is an unreadable path, not a missing one")
	data, ok := readUntracked(root, "f/x", 1<<20)
	assert.Nil(t, data)
	assert.False(t, ok, "an unreadable file was not read")

	data, ok = readUntracked(root, "gone", 1<<20)
	assert.Nil(t, data)
	assert.True(t, ok, "a file removed since it was listed has nothing to audit")

	data, ok = readUntracked(root, "f", 1<<20)
	assert.True(t, ok)
	assert.Equal(t, "continue-on-error: true\n", string(data))
}
