package main

import (
	"errors"

	"github.com/vnovick/itervox/internal/config"
	"github.com/vnovick/itervox/internal/knowledge"
	"github.com/vnovick/itervox/internal/orchestrator"
	"github.com/vnovick/itervox/internal/server"
	"github.com/vnovick/itervox/internal/tracker"
)

// knowledgeAdapter backs the project brief endpoints: the knowledge files
// on the HTTP goroutine, and a refresh request as an event to the loop.
type knowledgeAdapter struct {
	orch  *orchestrator.Orchestrator
	cfg   *config.Config
	tr    tracker.Tracker
	store knowledge.Store
}

func newKnowledgeAdapter(orch *orchestrator.Orchestrator, cfg *config.Config, tr tracker.Tracker) knowledgeAdapter {
	return knowledgeAdapter{orch: orch, cfg: cfg, tr: tr, store: knowledge.Store{WorkflowPath: cfg.WorkflowPath}}
}

func (a knowledgeAdapter) Knowledge() server.KnowledgeResponse {
	_, supported := a.tr.(tracker.ProjectContextReader)
	return server.KnowledgeResponse{Enabled: a.cfg.Knowledge.Enabled, Supported: supported, Projects: a.store.List()}
}

func (a knowledgeAdapter) ApproveKnowledge(slug string) (knowledge.Proposal, error) {
	return a.store.Approve(slug)
}

func (a knowledgeAdapter) RejectKnowledge(slug string) (knowledge.Proposal, error) {
	return a.store.Reject(slug)
}

func (a knowledgeAdapter) RefreshKnowledge(slug string) error {
	err := a.orch.RequestKnowledgeRefresh(slug)
	if errors.Is(err, orchestrator.ErrBusy) {
		return server.ErrBusy
	}
	return err
}
