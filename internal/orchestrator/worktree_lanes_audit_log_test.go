package orchestrator

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/guardrails"
)

// A Lanes view whose audit fails still classifies the files and marks the
// findings truncated, and the audit's error is logged: "truncated" alone
// cannot tell "too big" from "audit broken".
func TestWorktreeLanesLogsAnAuditFailure(t *testing.T) {
	o := lanesFixture(t)
	logs := captureSlog(t)
	prev := auditWorktreeRange
	t.Cleanup(func() { auditWorktreeRange = prev })
	auditWorktreeRange = func(context.Context, string, string, string) (guardrails.AuditResult, error) {
		return guardrails.AuditResult{}, errors.New("guardrails: audit: unexpected hunk header")
	}

	v, err := o.WorktreeLanes(context.Background(), "ENG-1")
	require.NoError(t, err)
	assert.True(t, v.FindingsTruncated)
	assert.Equal(t, guardrails.LaneHuman, v.Lane, "the files still classify")
	assert.Contains(t, logs.String(), "cannot audit the worktree")
	assert.Contains(t, logs.String(), "ENG-1")
	assert.Contains(t, logs.String(), "unexpected hunk header")
}

// A held push whose issue has no worktree is "reasons unavailable", and
// that is logged with the cause, as a failed recompute is.
func TestAgentPushReasonsLogsAMissingWorktree(t *testing.T) {
	o := lanesFixture(t)
	logs := captureSlog(t)
	reasons, total, unavailable := o.agentPushReasons("ENG-404",
		[]guardrails.PushedRef{{RemoteRef: "refs/heads/x", LocalSHA: strings.Repeat("ab", 20)}})
	assert.True(t, unavailable)
	assert.Empty(t, reasons)
	assert.Zero(t, total)
	assert.Contains(t, logs.String(), "cannot recompute a held push's reasons")
	assert.Contains(t, logs.String(), "ENG-404")
}
