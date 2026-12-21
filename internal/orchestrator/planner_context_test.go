package orchestrator

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/config"
	"github.com/vnovick/itervox/internal/domain"
	"github.com/vnovick/itervox/internal/knowledge"
	"github.com/vnovick/itervox/internal/memory"
)

// TestPlannerContextCarriesBriefMemoryAndPlaybook: the planner gets what a
// worker run of the issue would — the approved brief with the goal chain,
// the memory selection and the issue's playbook (the operator's override
// first) — and nothing while those features are off.
func TestPlannerContextCarriesBriefMemoryAndPlaybook(t *testing.T) {
	f := newKnowledgeFixture(t, nil)
	issue := f.issue
	issue.Title = "Checkout crash on submit"

	off := *f.cfg
	off.Knowledge.Enabled = false
	empty := New(&off, f.mt, nil, &stubWorkspaceProvider{path: t.TempDir()}).PlannerContextFor(t.Context(), issue, "planner", "")
	assert.Equal(t, PlannerContext{}, empty, "every feature off: no context")

	_, err := f.store.Refresh(knowledge.RefreshInput{Context: knowledgeProjectContext(), Now: time.Now()})
	require.NoError(t, err)
	_, err = f.store.Approve("checkout")
	require.NoError(t, err)
	f.mt.SetGoalChain(issue.ID, domain.GoalChain{ProjectSlug: "checkout",
		Milestone: &domain.GoalLink{Kind: domain.KnowledgeSourceMilestone, Title: "MILESTONE-MARK Beta"}})

	t.Setenv(memory.UserMemoryEnv, filepath.Join(t.TempDir(), "none.json"))
	writeMemory(t, memory.ProjectPath(f.cfg.WorkflowPath), memPnpm, memProposed)
	f.cfg.Memory = memoryOn
	enablePlaybooks(t, f.cfg, map[string]string{"bug-fix": bugFixPlaybook,
		"refactor": "---\ndescription: Small steps.\n---\nREFACTOR-MARK keep behaviour."})

	pc := f.o.PlannerContextFor(t.Context(), issue, "planner", "")
	assert.Contains(t, pc.Project, "<project-context>")
	assert.Contains(t, pc.Project, "PROJECT-WHY", "the approved brief")
	assert.Contains(t, pc.Project, "MILESTONE-MARK", "the goal chain")
	assert.Contains(t, pc.Memory, "## Memory")
	assert.Contains(t, pc.Memory, "MEM-PNPM")
	assert.NotContains(t, pc.Memory, "MEM-PROPOSED", "proposed lessons are not used")
	assert.Equal(t, []string{"pnpm"}, pc.MemoryIDs)
	assert.Contains(t, pc.Playbook, "## Playbook: bug-fix", "chosen by the crash keyword")
	assert.Contains(t, pc.Playbook, "PLAYBOOK-MARK")

	// The operator's override wins, as for a dispatch.
	f.o.snapMu.Lock()
	f.o.lastSnap.PlaybookOverrides = map[string]string{issue.Identifier: "refactor"}
	f.o.snapMu.Unlock()
	pc = f.o.PlannerContextFor(t.Context(), issue, "planner", "")
	assert.Contains(t, pc.Playbook, "REFACTOR-MARK")

	// The memory budget is what the rules leave of the shared share.
	f.cfg.Memory = config.MemoryConfig{Enabled: true, TokenBudget: memoryOn.TokenBudget, PromptShareTokens: 1}
	pc = f.o.PlannerContextFor(t.Context(), issue, "planner", "## Rules\n\n- a long rule block")
	assert.NotContains(t, pc.Memory, "MEM-PNPM", "no budget left after the rules")
}
