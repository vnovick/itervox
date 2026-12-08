package domain

import "time"

// Project knowledge (the project brief): what a tracker knows about WHY an
// issue exists — its project's overview and documents, the initiatives the
// project serves, the milestone it belongs to and its parent issues. The
// tracker adapters that can read it fill these types; internal/knowledge
// compiles them into the per-project brief and the per-issue goal chain.

// KnowledgeSource kinds.
const (
	KnowledgeSourceProject    = "project"
	KnowledgeSourceDocument   = "document"
	KnowledgeSourceInitiative = "initiative"
	KnowledgeSourceMilestone  = "milestone"
)

// KnowledgeDoc is one tracker text a brief section can cite: a project's
// overview, a project document, an initiative or a milestone.
type KnowledgeDoc struct {
	// ID is the tracker's id, unique within the project's sources.
	ID string
	// Kind is one of the KnowledgeSource* constants.
	Kind  string
	Title string
	// Body is the source's text as the tracker returns it (Markdown).
	Body string
	URL  string
	// UpdatedAt is the source's revision: a brief section citing an older
	// one is stale.
	UpdatedAt time.Time
}

// ProjectContext is what a tracker knows about one project.
type ProjectContext struct {
	Slug string
	Name string
	// Project is the project's own overview (description + content).
	Project KnowledgeDoc
	// Documents are the project's documents (PRDs, specs), bounded by the
	// adapter.
	Documents []KnowledgeDoc
	// Initiatives are the initiatives the project belongs to.
	Initiatives []KnowledgeDoc
	// Milestones are the project's milestones.
	Milestones []KnowledgeDoc
}

// GoalLink is one step of an issue's goal chain: its initiative, project,
// milestone or a parent issue.
type GoalLink struct {
	// Kind is "initiative", "project", "milestone" or "parent".
	Kind string
	// Identifier is a parent issue's identifier ("" for other kinds).
	Identifier  string
	Title       string
	Description string
	URL         string
}

// GoalChain is an issue's goal chain, outermost first.
type GoalChain struct {
	// ProjectSlug is the issue's project ("" without one).
	ProjectSlug string
	// Milestone is the issue's milestone; nil without one.
	Milestone *GoalLink
	// Parents are the issue's parent issues, nearest first, bounded by the
	// adapter's depth.
	Parents []GoalLink
}
