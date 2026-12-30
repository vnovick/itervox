package local_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/domain"
	"github.com/vnovick/itervox/internal/tracker"
	"github.com/vnovick/itervox/internal/tracker/github"
	"github.com/vnovick/itervox/internal/tracker/linear"
	"github.com/vnovick/itervox/internal/tracker/local"
	"github.com/vnovick/itervox/internal/tracker/store"
)

// ifaceSet lists which optional interfaces v implements, for comparing a
// join with the tracker it wraps.
func ifaceSet(v any) map[string]bool {
	_, rl := v.(tracker.RateLimiter)
	_, db := v.(tracker.DetailBatcher)
	_, ic := v.(tracker.IdempotentCommenter)
	_, pm := v.(tracker.ProjectManager)
	_, sls := v.(tracker.StateListSetter)
	_, sm := v.(tracker.ScopeManager)
	_, sma := v.(tracker.ScopeMatcher)
	_, fm := v.(tracker.FilterManager)
	_, pcr := v.(tracker.ProjectContextReader)
	_, up := v.(interface{ Upstream() tracker.Tracker })
	_, sps := v.(interface {
		SetPendingStates(func() map[string]string)
	})
	_, fg := v.(interface{ Forget(string) })
	_, tc := v.(interface {
		TrackerCopy(string) (domain.Issue, bool)
	})
	return map[string]bool{"RateLimiter": rl, "DetailBatcher": db, "IdempotentCommenter": ic, "ProjectManager": pm,
		"StateListSetter": sls, "ScopeManager": sm, "ScopeMatcher": sma, "FilterManager": fm,
		"Upstream": up, "SetPendingStates": sps, "Forget": fg, "TrackerCopy": tc, "ProjectContextReader": pcr}
}

// TestWithTasksKeepsTheTrackersInterfaces (#251): joined with local tasks,
// each real tracker shape (Linear, GitHub, the store over either) answers
// every type assertion its callers make exactly as it did before.
func TestWithTasksKeepsTheTrackersInterfaces(t *testing.T) {
	lc := linear.NewClient(linear.ClientConfig{APIKey: "x", ProjectSlug: "p"})
	gc := github.NewClient(github.ClientConfig{APIKey: "x", ProjectSlug: "o/r"})
	ls, _, err := store.Wrap(lc, store.Config{Path: filepath.Join(t.TempDir(), "l.json"), SyncInterval: time.Minute})
	require.NoError(t, err)
	gs, _, err := store.Wrap(gc, store.Config{Path: filepath.Join(t.TempDir(), "g.json"), SyncInterval: time.Minute})
	require.NoError(t, err)
	tasks := local.New(local.Config{Dir: t.TempDir(), Prefix: local.TaskPrefix})
	for name, tr := range map[string]tracker.Tracker{"linear": lc, "github": gc, "linear+store": ls, "github+store": gs} {
		joined := local.WithTasks(tr, tasks)
		assert.Equal(t, ifaceSet(tr), ifaceSet(joined), name)
		_, ok := joined.(local.TaskCreator)
		assert.True(t, ok, name)
	}
	// The memory tracker has none of them; the join adds only its own.
	mt := tracker.NewMemoryTracker(nil, []string{"Todo"}, []string{"Done"})
	got := ifaceSet(local.WithTasks(mt, tasks))
	for k, v := range got {
		assert.Equal(t, k == "StateListSetter", v, k)
	}
}

// TestWithTasksRoutesByID (#251): list reads return the tracker's issues and
// the tasks; reads and writes by ID go to the side that owns the ID; a
// follow-up of a task is a task; the tracker's filter does not apply to
// tasks.
func TestWithTasksRoutesByID(t *testing.T) {
	ctx := context.Background()
	active, terminal := []string{"Todo", "In Progress"}, []string{"Done"}
	mt := tracker.NewMemoryTracker([]domain.Issue{{ID: "id1", Identifier: "ENG-1", Title: "Tracker", State: "Todo"}}, active, terminal)
	tasks := local.New(local.Config{Dir: t.TempDir(), Prefix: local.TaskPrefix, ActiveStates: active, TerminalStates: terminal})
	joined := local.WithTasks(mt, tasks)
	tc := joined.(local.TaskCreator)

	created, err := tc.CreateLocalTask(ctx, "A task", "", "Todo")
	require.NoError(t, err)
	assert.Equal(t, "TASK-1", created.Identifier)
	assert.True(t, tc.OwnsLocalTask("TASK-1"))
	assert.False(t, tc.OwnsLocalTask("ENG-1"), "another prefix is the tracker's")
	assert.False(t, tc.OwnsLocalTask("6f1c2a52-0b5e-4b8e-9a59-0d2e3f4a5b6c"), "a Linear ID")
	assert.False(t, tc.OwnsLocalTask("42"), "a GitHub ID")

	cands, err := joined.FetchCandidateIssues(ctx)
	require.NoError(t, err)
	require.Len(t, cands, 2)
	assert.Equal(t, "ENG-1", cands[0].Identifier)
	assert.Equal(t, "TASK-1", cands[1].Identifier)

	byID, err := joined.FetchIssueStatesByIDs(ctx, []string{"TASK-1", "id1"})
	require.NoError(t, err)
	assert.Len(t, byID, 2)

	require.NoError(t, joined.UpdateIssueState(ctx, "TASK-1", "In Progress"))
	require.NoError(t, joined.SetIssueBranch(ctx, "TASK-1", "itervox/task-1"))
	_, err = joined.CreateComment(ctx, "TASK-1", "hello")
	require.NoError(t, err)
	task, err := joined.FetchIssueByIdentifier(ctx, "TASK-1")
	require.NoError(t, err)
	assert.Equal(t, "In Progress", task.State)
	require.Len(t, task.Comments, 1)
	eng, err := joined.FetchIssueDetail(ctx, "id1")
	require.NoError(t, err)
	assert.Equal(t, "Todo", eng.State, "the tracker's issue is untouched")

	follow, err := joined.CreateIssue(ctx, "TASK-1", tracker.NewIssue{Title: "Follow-up", State: "Todo"})
	require.NoError(t, err)
	assert.Equal(t, "TASK-2", follow.Identifier, "a task's follow-up is a task")
	other, err := joined.CreateIssue(ctx, "id1", tracker.NewIssue{Title: "Tracker follow-up", State: "Todo"})
	require.NoError(t, err)
	assert.False(t, tc.OwnsLocalTask(other.ID))

	byStates, err := joined.FetchIssuesByStates(ctx, []string{"In Progress"})
	require.NoError(t, err)
	require.Len(t, byStates, 1)
	assert.Equal(t, "TASK-1", byStates[0].Identifier)

	// A task is always in the tracker's scope.
	gc := github.NewClient(github.ClientConfig{APIKey: "x", ProjectSlug: "o/r"})
	sm := local.WithTasks(gc, tasks).(tracker.ScopeMatcher)
	match, known := sm.MatchesFilter(domain.Issue{ID: "TASK-1", Identifier: "TASK-1"})
	assert.True(t, match)
	assert.True(t, known)
}

// knowledgeLinear is a Linear client whose project brief reads are
// answered from fixtures (no network), counting the calls.
type knowledgeLinear struct {
	*linear.Client
	pcCalls, gcCalls int
	gcIDs            []string
}

func (k *knowledgeLinear) FetchProjectContext(_ context.Context, slug string) (domain.ProjectContext, error) {
	k.pcCalls++
	return domain.ProjectContext{Slug: slug, Name: "Checkout"}, nil
}

func (k *knowledgeLinear) FetchGoalChain(_ context.Context, issueID string) (domain.GoalChain, error) {
	k.gcCalls++
	k.gcIDs = append(k.gcIDs, issueID)
	return domain.GoalChain{ProjectSlug: "checkout"}, nil
}

// TestWithTasksForwardsProjectContext (project brief): over Linear (and the
// store over Linear) the join forwards the project context and a tracker
// issue's goal chain to the tracker, and answers a local task's goal chain
// itself (the zero chain) without a tracker read.
func TestWithTasksForwardsProjectContext(t *testing.T) {
	ctx := context.Background()
	for _, stored := range []bool{false, true} {
		kl := &knowledgeLinear{Client: linear.NewClient(linear.ClientConfig{APIKey: "x", ProjectSlug: "p"})}
		var tr tracker.Tracker = kl
		if stored {
			ls, _, err := store.Wrap(kl, store.Config{Path: filepath.Join(t.TempDir(), "l.json"), SyncInterval: time.Minute})
			require.NoError(t, err)
			tr = ls
		}
		tasks := local.New(local.Config{Dir: t.TempDir(), Prefix: local.TaskPrefix, ActiveStates: []string{"Todo"}, TerminalStates: []string{"Done"}})
		joined := local.WithTasks(tr, tasks)
		r, ok := joined.(tracker.ProjectContextReader)
		require.True(t, ok, "stored=%v", stored)

		pc, err := r.FetchProjectContext(ctx, "checkout")
		require.NoError(t, err)
		assert.Equal(t, "Checkout", pc.Name, "stored=%v", stored)
		assert.Equal(t, 1, kl.pcCalls, "stored=%v", stored)

		gc, err := r.FetchGoalChain(ctx, "6f1c2a52-0b5e-4b8e-9a59-0d2e3f4a5b6c")
		require.NoError(t, err)
		assert.Equal(t, "checkout", gc.ProjectSlug, "stored=%v: a tracker issue's chain comes from the tracker", stored)
		assert.Equal(t, []string{"6f1c2a52-0b5e-4b8e-9a59-0d2e3f4a5b6c"}, kl.gcIDs, "stored=%v", stored)

		task, err := joined.(local.TaskCreator).CreateLocalTask(ctx, "A task", "", "Todo")
		require.NoError(t, err)
		gc, err = r.FetchGoalChain(ctx, task.ID)
		require.NoError(t, err)
		assert.Equal(t, domain.GoalChain{}, gc, "stored=%v: a local task has no goal chain", stored)
		assert.Equal(t, 1, kl.gcCalls, "stored=%v: and costs no tracker read", stored)
	}
}

// familyLinear is a Linear client whose parent reads are answered from a
// fixture (no network), recording the identifiers asked for.
type familyLinear struct {
	*linear.Client
	asked []string
}

func (f *familyLinear) FetchIssueFamily(_ context.Context, identifier string) (domain.IssueFamily, error) {
	f.asked = append(f.asked, identifier)
	return domain.IssueFamily{Parent: &domain.FamilyMember{Identifier: "ENG-1"}}, nil
}

// TestWithTasksForwardsIssueFamily (#398): the join (and the store under
// it) forwards a tracker issue's family read to the tracker and answers a
// local task's itself (no parent); over a tracker that cannot read
// parents, the answer is tracker.ErrFamilyUnsupported, never "no parent".
func TestWithTasksForwardsIssueFamily(t *testing.T) {
	ctx := context.Background()
	for _, stored := range []bool{false, true} {
		fl := &familyLinear{Client: linear.NewClient(linear.ClientConfig{APIKey: "x", ProjectSlug: "p"})}
		var tr tracker.Tracker = fl
		if stored {
			ls, _, err := store.Wrap(fl, store.Config{Path: filepath.Join(t.TempDir(), "l.json"), SyncInterval: time.Minute})
			require.NoError(t, err)
			tr = ls
		}
		tasksDir := t.TempDir()
		tasks := local.New(local.Config{Dir: tasksDir, Prefix: local.TaskPrefix, ActiveStates: []string{"Todo"}, TerminalStates: []string{"Done"}})
		joined := local.WithTasks(tr, tasks)
		fr, ok := joined.(tracker.FamilyReader)
		require.True(t, ok, "stored=%v", stored)
		fam, err := fr.FetchIssueFamily(ctx, "ENG-3")
		require.NoError(t, err)
		require.NotNil(t, fam.Parent, "stored=%v", stored)
		assert.Equal(t, []string{"ENG-3"}, fl.asked, "stored=%v", stored)

		task, err := joined.(local.TaskCreator).CreateLocalTask(ctx, "A task", "", "Todo")
		require.NoError(t, err)
		fam, err = fr.FetchIssueFamily(ctx, task.Identifier)
		require.NoError(t, err)
		assert.Nil(t, fam.Parent, "stored=%v: a local task without a parent: line has none", stored)
		assert.Len(t, fl.asked, 1, "stored=%v: and costs no tracker read", stored)

		// A task whose parent is another task: its family comes from the task
		// files, again without a tracker read.
		sub := filepath.Join(tasksDir, "TASK-9.md")
		require.NoError(t, os.WriteFile(sub, []byte("---\ntitle: Sub-task\nstate: Todo\nparent: "+task.Identifier+"\n---\n"), 0o644))
		fam, err = fr.FetchIssueFamily(ctx, "TASK-9")
		require.NoError(t, err)
		require.NotNil(t, fam.Parent, "stored=%v", stored)
		assert.Equal(t, task.Identifier, fam.Parent.Identifier, "stored=%v", stored)
		require.Len(t, fam.Children, 1, "stored=%v", stored)
		assert.Equal(t, "TASK-9", fam.Children[0].Identifier, "stored=%v", stored)
		assert.Len(t, fl.asked, 1, "stored=%v: a task family costs no tracker read", stored)
	}

	// Over an adapter without the reads (bare, and under the store), the
	// answer is unsupported, never "no parent" or "no blockers".
	gh := github.NewClient(github.ClientConfig{APIKey: "x", ProjectSlug: "o/r"})
	for _, stored := range []bool{false, true} {
		var tr tracker.Tracker = noReads{gh}
		if stored {
			st, _, err := store.Wrap(noReads{gh}, store.Config{Path: filepath.Join(t.TempDir(), "g.json"), SyncInterval: time.Minute})
			require.NoError(t, err)
			_, err = st.(tracker.FamilyReader).FetchIssueFamily(ctx, "#3")
			require.ErrorIs(t, err, tracker.ErrFamilyUnsupported, "the store itself")
			_, err = st.(tracker.BlockerReader).FetchIssueBlockers(ctx, "#3")
			require.ErrorIs(t, err, tracker.ErrBlockersUnsupported, "the store itself")
			tr = st
		}
		tasks := local.New(local.Config{Dir: t.TempDir(), Prefix: local.TaskPrefix, ActiveStates: []string{"Todo"}, TerminalStates: []string{"Done"}})
		joined := local.WithTasks(tr, tasks)
		_, err := joined.(tracker.FamilyReader).FetchIssueFamily(ctx, "#3")
		assert.ErrorIs(t, err, tracker.ErrFamilyUnsupported, "stored=%v", stored)
		_, err = joined.(tracker.BlockerReader).FetchIssueBlockers(ctx, "#3")
		assert.ErrorIs(t, err, tracker.ErrBlockersUnsupported, "stored=%v", stored)
	}
}

// noReads hides the GitHub client's FamilyReader and BlockerReader but
// keeps the rest of the remote base.
type noReads struct{ *github.Client }

func (noReads) FetchIssueFamily()   {}
func (noReads) FetchIssueBlockers() {}

// familyBlockersLinear answers the complete blocker read from a fixture.
type familyBlockersLinear struct {
	*linear.Client
	asked []string
}

func (f *familyBlockersLinear) FetchIssueBlockers(_ context.Context, identifier string) ([]domain.BlockerRef, error) {
	f.asked = append(f.asked, identifier)
	b, st := "ENG-2", "Todo"
	return []domain.BlockerRef{{Identifier: &b, State: &st}}, nil
}

// TestWithTasksForwardsIssueBlockers (#398): the complete blocker read
// goes to the tracker (through the store, never its stored copy) for the
// tracker's issues, and to the task file for a local task.
func TestWithTasksForwardsIssueBlockers(t *testing.T) {
	ctx := context.Background()
	for _, stored := range []bool{false, true} {
		fl := &familyBlockersLinear{Client: linear.NewClient(linear.ClientConfig{APIKey: "x", ProjectSlug: "p"})}
		var tr tracker.Tracker = fl
		if stored {
			ls, _, err := store.Wrap(fl, store.Config{Path: filepath.Join(t.TempDir(), "l.json"), SyncInterval: time.Minute})
			require.NoError(t, err)
			tr = ls
		}
		tasks := local.New(local.Config{Dir: t.TempDir(), Prefix: local.TaskPrefix, ActiveStates: []string{"Todo"}, TerminalStates: []string{"Done"}})
		joined := local.WithTasks(tr, tasks)
		br := joined.(tracker.BlockerReader)
		refs, err := br.FetchIssueBlockers(ctx, "ENG-3")
		require.NoError(t, err)
		require.Len(t, refs, 1, "stored=%v", stored)
		assert.Equal(t, []string{"ENG-3"}, fl.asked, "stored=%v", stored)

		task, err := joined.(local.TaskCreator).CreateLocalTask(ctx, "A task", "", "Todo")
		require.NoError(t, err)
		refs, err = br.FetchIssueBlockers(ctx, task.Identifier)
		require.NoError(t, err)
		assert.Empty(t, refs, "stored=%v: a task with no blocked_by", stored)
		assert.Len(t, fl.asked, 1, "stored=%v: and costs no tracker read", stored)
	}
}
