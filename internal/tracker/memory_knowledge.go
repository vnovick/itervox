package tracker

import (
	"context"
	"slices"

	"github.com/vnovick/itervox/internal/domain"
)

var _ ProjectContextReader = (*MemoryTracker)(nil)

// SetProjectContext stores the project context FetchProjectContext returns
// for pc.Slug (tests).
func (m *MemoryTracker) SetProjectContext(pc domain.ProjectContext) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.projectContexts == nil {
		m.projectContexts = map[string]domain.ProjectContext{}
	}
	m.projectContexts[pc.Slug] = pc
}

// SetGoalChain stores the goal chain FetchGoalChain returns for issueID
// (tests).
func (m *MemoryTracker) SetGoalChain(issueID string, gc domain.GoalChain) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.goalChains == nil {
		m.goalChains = map[string]domain.GoalChain{}
	}
	m.goalChains[issueID] = gc
}

// KnowledgeCalls reports how many FetchProjectContext and FetchGoalChain
// calls were made (tests assert caching).
func (m *MemoryTracker) KnowledgeCalls() (projectContext, goalChain int) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.projectCtxCalls, m.goalChainCalls
}

// FetchProjectContext implements ProjectContextReader from the fixtures.
func (m *MemoryTracker) FetchProjectContext(_ context.Context, slug string) (domain.ProjectContext, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.projectCtxCalls++
	if m.injectedError != nil {
		return domain.ProjectContext{}, m.injectedError
	}
	pc, ok := m.projectContexts[slug]
	if !ok {
		return domain.ProjectContext{}, &NotFoundError{Adapter: "memory", Identifier: slug}
	}
	pc.Documents = slices.Clone(pc.Documents)
	pc.Initiatives = slices.Clone(pc.Initiatives)
	pc.Milestones = slices.Clone(pc.Milestones)
	return pc, nil
}

// FetchGoalChain implements ProjectContextReader from the fixtures; an issue
// without one has the zero chain, with the project slug of the stored issue.
func (m *MemoryTracker) FetchGoalChain(_ context.Context, issueID string) (domain.GoalChain, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.goalChainCalls++
	if m.injectedError != nil {
		return domain.GoalChain{}, m.injectedError
	}
	if gc, ok := m.goalChains[issueID]; ok {
		gc.Parents = slices.Clone(gc.Parents)
		if len(gc.Parents) > GoalChainMaxDepth {
			gc.Parents = gc.Parents[:GoalChainMaxDepth]
		}
		return gc, nil
	}
	for _, iss := range m.issues {
		if iss.ID == issueID {
			return domain.GoalChain{ProjectSlug: iss.ProjectSlug}, nil
		}
	}
	return domain.GoalChain{}, &NotFoundError{Adapter: "memory", Identifier: issueID}
}
