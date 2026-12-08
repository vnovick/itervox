package orchestrator

import (
	"sync"
	"time"

	"github.com/vnovick/itervox/internal/domain"
)

// knowledgeCache is the TTL cache of tracker project knowledge. Safe for
// concurrent use; not State.
type knowledgeCache struct {
	mu       sync.Mutex
	projects map[string]cachedProject
	chains   map[string]cachedChain
}

type cachedProject struct {
	pc domain.ProjectContext
	at time.Time
}

type cachedChain struct {
	gc domain.GoalChain
	at time.Time
}

func (c *knowledgeCache) putProject(pc domain.ProjectContext, now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.projects == nil || len(c.projects) >= maxKnowledgeCacheEntries {
		c.projects = map[string]cachedProject{}
	}
	c.projects[pc.Slug] = cachedProject{pc: pc, at: now}
}

func (c *knowledgeCache) project(slug string, now time.Time, ttl time.Duration) (domain.ProjectContext, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.projects[slug]
	if !ok || now.Sub(e.at) >= ttl {
		return domain.ProjectContext{}, false
	}
	return e.pc, true
}

func (c *knowledgeCache) putChain(issueID string, gc domain.GoalChain, now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.chains == nil || len(c.chains) >= maxKnowledgeCacheEntries {
		c.chains = map[string]cachedChain{}
	}
	c.chains[issueID] = cachedChain{gc: gc, at: now}
}

func (c *knowledgeCache) chain(issueID string, now time.Time) (domain.GoalChain, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.chains[issueID]
	if !ok || now.Sub(e.at) >= knowledgeGoalChainTTL {
		return domain.GoalChain{}, false
	}
	return e.gc, true
}
