package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/domain"
	"github.com/vnovick/itervox/internal/knowledge"
)

func runKnowledgeCmd(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	var out, errOut strings.Builder
	code := knowledgeCommand(context.Background(), args, &out, &errOut)
	return code, out.String(), errOut.String()
}

func knowledgeCmdContext(updated time.Time) domain.ProjectContext {
	return domain.ProjectContext{Slug: "checkout", Name: "Checkout",
		Project: domain.KnowledgeDoc{ID: "p1", Kind: domain.KnowledgeSourceProject, Body: "CHECKOUT-WHY", UpdatedAt: updated}}
}

// TestKnowledgeCommandStatusShowApproveReject (project brief): status lists
// the pending proposal; show --proposal prints it; approve writes the brief
// (show prints it, a second approve fails with exit 1); a changed source
// makes status and doctor report the brief stale; reject discards; usage
// errors exit 2. None of these needs a daemon.
func TestKnowledgeCommandStatusShowApproveReject(t *testing.T) {
	wf := filepath.Join(t.TempDir(), "WORKFLOW.md")
	store := knowledge.Store{WorkflowPath: wf}
	code, out, _ := runKnowledgeCmd(t, "status", "--workflow", wf)
	require.Equal(t, 0, code)
	assert.Contains(t, out, "No project briefs yet")

	t0 := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	_, err := store.Refresh(knowledge.RefreshInput{Context: knowledgeCmdContext(t0), Now: t0})
	require.NoError(t, err)
	code, out, _ = runKnowledgeCmd(t, "status", "--workflow", wf)
	require.Equal(t, 0, code)
	assert.Contains(t, out, "checkout: no brief")
	assert.Contains(t, out, "proposal waiting (new, drafted by template")

	code, out, _ = runKnowledgeCmd(t, "show", "checkout", "--proposal", "--workflow", wf)
	require.Equal(t, 0, code)
	assert.Contains(t, out, "CHECKOUT-WHY")
	code, _, errOut := runKnowledgeCmd(t, "show", "checkout", "--workflow", wf)
	assert.Equal(t, 1, code)
	assert.Contains(t, errOut, "no approved brief")

	code, out, _ = runKnowledgeCmd(t, "approve", "checkout", "--workflow", wf)
	require.Equal(t, 0, code)
	assert.Contains(t, out, "Approved the checkout brief (drafted by template)")
	code, out, _ = runKnowledgeCmd(t, "show", "checkout", "--workflow", wf)
	require.Equal(t, 0, code)
	assert.Contains(t, out, "CHECKOUT-WHY")
	code, _, errOut = runKnowledgeCmd(t, "approve", "checkout", "--workflow", wf)
	assert.Equal(t, 1, code)
	assert.Contains(t, errOut, "no proposal")
	assert.Empty(t, staleKnowledgeBriefs(wf))

	_, err = store.Refresh(knowledge.RefreshInput{Context: knowledgeCmdContext(t0.Add(time.Hour)), Now: t0})
	require.NoError(t, err)
	code, out, _ = runKnowledgeCmd(t, "status", "--workflow", wf)
	require.Equal(t, 0, code)
	assert.Contains(t, out, "stale: changed project:p1")
	assert.Equal(t, []string{"checkout (changed project:p1)"}, staleKnowledgeBriefs(wf), "doctor reports the stale brief")
	doctorText := renderDoctorReport(DoctorReport{Workflow: wf, StaleKnowledgeBriefs: staleKnowledgeBriefs(wf)})
	assert.Contains(t, doctorText, "WARNING: project brief is stale: checkout (changed project:p1)")
	code, out, _ = runKnowledgeCmd(t, "reject", "checkout", "--workflow", wf)
	require.Equal(t, 0, code)
	assert.Contains(t, out, "will not be proposed again")

	for _, args := range [][]string{{}, {"bogus"}, {"approve"}, {"show", "a", "b"}, {"status", "x"}} {
		code, _, _ = runKnowledgeCmd(t, args...)
		assert.Equal(t, 2, code, "%v", args)
	}
	code, _, _ = runKnowledgeCmd(t, "approve", "../x", "--workflow", wf)
	assert.Equal(t, 1, code)
}

// TestKnowledgeCommandShowsAnswerProposals (docs/design/manager.md §5): a
// proposal that adds an answer the manager keeps using shows like any
// other, says what it adds, prints its section with the answer citation,
// and approve and reject work on it; a rejected answer is not proposed
// again.
func TestKnowledgeCommandShowsAnswerProposals(t *testing.T) {
	wf := filepath.Join(t.TempDir(), "WORKFLOW.md")
	store := knowledge.Store{WorkflowPath: wf}
	t0 := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	_, err := store.Refresh(knowledge.RefreshInput{Context: knowledgeCmdContext(t0), Now: t0})
	require.NoError(t, err)
	_, err = store.Approve("checkout")
	require.NoError(t, err)
	rounding := knowledge.Fact{ID: "3f2a9c1b7d4e", Question: "Should totals round half-up to the cent?",
		Answer: "Round totals half-up to the cent.", At: t0, Issues: []string{"DEMO-12", "DEMO-15", "DEMO-20"}}
	out, err := store.ProposeFact("checkout", rounding, t0)
	require.NoError(t, err)
	require.Equal(t, knowledge.FactProposed, out)

	code, text, _ := runKnowledgeCmd(t, "status", "--workflow", wf)
	require.Equal(t, 0, code)
	assert.Contains(t, text, "checkout: brief, 1 cited sources")
	assert.Contains(t, text, "proposal waiting (facts, drafted by answers log")
	assert.Contains(t, text, "it adds 1 answer the manager keeps using: answer:3f2a9c1b7d4e")
	code, text, _ = runKnowledgeCmd(t, "show", "checkout", "--proposal", "--workflow", wf)
	require.Equal(t, 0, code)
	assert.Contains(t, text, knowledge.FactsHeading)
	assert.Contains(t, text, "<!-- itervox-source: kind=answer id=3f2a9c1b7d4e")
	assert.Contains(t, text, "- When an agent asks “Should totals round half-up to the cent?”: Round totals half-up to the cent.")
	assert.Contains(t, text, "CHECKOUT-WHY", "with the approved brief")

	code, text, _ = runKnowledgeCmd(t, "reject", "checkout", "--workflow", wf)
	require.Equal(t, 0, code)
	assert.Contains(t, text, "the answers it added will not be proposed again")
	out, err = store.ProposeFact("checkout", rounding, t0)
	require.NoError(t, err)
	assert.Equal(t, knowledge.FactRejected, out)

	port := knowledge.Fact{ID: "9b8c7d6e5f4a", Question: "Which port does the API use?", Answer: "Port 8080.", At: t0}
	_, err = store.ProposeFact("checkout", port, t0)
	require.NoError(t, err)
	code, text, _ = runKnowledgeCmd(t, "approve", "checkout", "--workflow", wf)
	require.Equal(t, 0, code)
	assert.Contains(t, text, "Approved the checkout brief (drafted by answers log)")
	code, text, _ = runKnowledgeCmd(t, "show", "checkout", "--workflow", wf)
	require.Equal(t, 0, code)
	assert.Contains(t, text, "- When an agent asks “Which port does the API use?”: Port 8080.")
	code, text, _ = runKnowledgeCmd(t, "status", "--workflow", wf)
	require.Equal(t, 0, code)
	assert.Contains(t, text, "checkout: brief, 2 cited sources")
	assert.NotContains(t, text, "stale:", "an answer is never stale")
	assert.NotContains(t, text, "proposal waiting")

	// Rejecting a refresh proposal that carries a new answer rejects both.
	_, err = store.Refresh(knowledge.RefreshInput{Context: knowledgeCmdContext(t0.Add(time.Hour)), Now: t0})
	require.NoError(t, err)
	_, err = store.ProposeFact("checkout", knowledge.Fact{ID: "aaaabbbbcccc", Question: "Skip empty rows?", Answer: "Yes.", At: t0}, t0)
	require.NoError(t, err)
	code, text, _ = runKnowledgeCmd(t, "reject", "checkout", "--workflow", wf)
	require.Equal(t, 0, code)
	assert.Contains(t, text, "neither the same sources nor the answers it added will be proposed again")
}

// TestKnowledgeShowReportsReadError: a proposal that does not parse, or a
// brief path that cannot be read, is reported as that error, not as "no
// proposal" / "no approved brief".
func TestKnowledgeShowReportsReadError(t *testing.T) {
	wf := filepath.Join(t.TempDir(), "WORKFLOW.md")
	dir := filepath.Dir(wf)
	require.NoError(t, os.MkdirAll(filepath.Join(dir, knowledge.RuntimeDirRel), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, knowledge.RuntimeDirRel, "acme.proposal.json"), []byte("{bad"), 0o644))
	code, _, errOut := runKnowledgeCmd(t, "show", "acme", "--proposal", "--workflow", wf)
	assert.Equal(t, 1, code)
	assert.Contains(t, errOut, "read proposal")
	assert.NotContains(t, errOut, "no proposal for this project")

	// The brief's path is a directory: reading it fails (EISDIR).
	require.NoError(t, os.MkdirAll(filepath.Join(dir, knowledge.BriefDirRel, "acme.md"), 0o755))
	code, _, errOut = runKnowledgeCmd(t, "show", "acme", "--workflow", wf)
	assert.Equal(t, 1, code)
	assert.Contains(t, errOut, "read acme's brief")
	assert.NotContains(t, errOut, "has no approved brief")

	// A brief that exists but cannot be read (mode 000). root reads it
	// anyway, so this case only runs unprivileged.
	if os.Geteuid() != 0 {
		require.NoError(t, os.WriteFile(filepath.Join(dir, knowledge.BriefDirRel, "locked.md"), []byte("x"), 0o000))
		code, _, errOut = runKnowledgeCmd(t, "show", "locked", "--workflow", wf)
		assert.Equal(t, 1, code)
		assert.Contains(t, errOut, "permission denied")
		assert.NotContains(t, errOut, "has no approved brief")
	}
	// Only a missing file means "none".
	code, _, errOut = runKnowledgeCmd(t, "show", "missing", "--workflow", wf)
	assert.Equal(t, 1, code)
	assert.Contains(t, errOut, "missing has no approved brief")
	code, _, errOut = runKnowledgeCmd(t, "show", "missing", "--proposal", "--workflow", wf)
	assert.Equal(t, 1, code)
	assert.Contains(t, errOut, "no proposal for this project")
}
