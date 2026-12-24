package orchestrator_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/config"
	"github.com/vnovick/itervox/internal/orchestrator"
)

// managedPR waits for the managed PR url to be recorded and returns it.
func (r *patchOutRig) managedPR(url string) orchestrator.ManagedPR {
	r.t.Helper()
	var got orchestrator.ManagedPR
	require.Eventually(r.t, func() bool {
		for _, pr := range r.orch.ManagedPRs() {
			if pr.PRURL == url {
				got = pr
				return true
			}
		}
		return false
	}, 30*time.Second, 20*time.Millisecond, "the PR was never recorded")
	return got
}

// #398 item 2: the PR the daemon opens for its own push (push: daemon) is
// trusted as the issue's only when its head is the branch the daemon
// derives for the issue (itervox/<identifier>); on a branch the agent
// chose it is recorded untrusted.
func TestDaemonOpenedPRTrustedOnlyOnTheDaemonBranch(t *testing.T) {
	check := []config.VerifyCheck{{Name: "test", Run: "test -f pkg/fix.go", TimeoutMs: 60_000}}

	// In Review keeps the managed PR (a terminal issue's are pruned).
	r := newPatchOutRig(t, patchOutOpts{file: "pkg/fix.go", verify: check, completion: "In Review"})
	pr := r.managedPR("https://example.invalid/o/r/pull/1")
	assert.Empty(t, pr.DaemonOpenedFor, "an agent-chosen branch: untrusted")
	assert.Empty(t, pr.DaemonHead)

	r = newPatchOutRig(t, patchOutOpts{file: "pkg/fix.go", verify: check, branch: "itervox/eng-1", completion: "In Review"})
	pr = r.managedPR("https://example.invalid/o/r/pull/1")
	assert.Equal(t, "ENG-1", pr.DaemonOpenedFor)
	assert.Equal(t, "itervox/eng-1", pr.DaemonHead)
}

// #398 item 2: a stack split's top PR, opened by the daemon on the
// daemon-derived branch, is trusted the same way.
func TestStackSplitTopPRTrustedOnTheDaemonBranch(t *testing.T) {
	r := newPatchOutRig(t, patchOutOpts{
		file: "pkg/fix.go", extra: []string{ciFile}, split: true, human: []string{".github/**"}, completion: "In Review",
		verify: []config.VerifyCheck{{Name: "test", Run: "test -f pkg/fix.go", TimeoutMs: 60_000}}, branch: "itervox/eng-1",
	})
	r.waitApproval()
	r.approveAndSettle()
	require.Equal(t, []string{"itervox/eng-1-code->", "itervox/eng-1->itervox/eng-1-code"}, r.openedPRs())
	pr := r.managedPR("https://example.invalid/o/r/pull/2")
	assert.Equal(t, "ENG-1", pr.DaemonOpenedFor)
	assert.Equal(t, "itervox/eng-1", pr.DaemonHead)
}
