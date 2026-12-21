package knowledge

import (
	"cmp"
	"errors"
	"fmt"
	"os"
	"slices"
	"time"

	"github.com/vnovick/itervox/internal/domain"
	"github.com/vnovick/itervox/internal/logging"
)

// Refresh outcomes.
const (
	// OutcomeCurrent: the approved brief cites the current revisions.
	OutcomeCurrent = "current"
	// OutcomePending: a proposal for the current revisions already waits.
	OutcomePending = "pending"
	// OutcomeRejected: a proposal for these revisions was rejected.
	OutcomeRejected = "rejected"
	// OutcomeEmpty: the project has no source to cite.
	OutcomeEmpty = "empty"
	// OutcomeProposed: a new proposal waits for approval.
	OutcomeProposed = "proposed"
	// OutcomeApproved: the deterministic template was written as the brief
	// (knowledge.auto_approve_template).
	OutcomeApproved = "approved"
)

// DraftedByTemplate names the deterministic template as a brief's drafter.
const DraftedByTemplate = "template"

// RefreshInput is one project's refresh.
type RefreshInput struct {
	Context domain.ProjectContext
	Now     time.Time
	// AutoApproveTemplate writes a template-drafted brief directly
	// (knowledge.auto_approve_template). A brief drafted by an agent always
	// waits for approval.
	AutoApproveTemplate bool
	// Draft runs the drafting turn on a prompt and returns its output; nil
	// drafts from the template. DraftedBy names it ("profile:<name>").
	Draft     func(prompt string) (string, error)
	DraftedBy string
}

// RefreshResult says what a refresh did.
type RefreshResult struct {
	Outcome   string
	DraftedBy string
	Staleness Staleness
	// DraftErr is the drafting turn's failure when the template was used
	// instead (non-fatal).
	DraftErr error
}

// Refresh compares the project's approved brief with the tracker's current
// sources and, when they differ, writes a proposal (or, for a template draft
// with AutoApproveTemplate, the brief). The status file records the check.
// It never writes the brief from an agent draft. Files only: the caller has
// already read the tracker.
func (s Store) Refresh(in RefreshInput) (RefreshResult, error) {
	slug := in.Context.Slug
	if !ValidSlug(slug) {
		return RefreshResult{}, ErrBadSlug
	}
	now := cmp.Or(in.Now, time.Now()).UTC()
	sources := SourcesOf(in.Context)
	cites := Citations(sources)
	fp := Fingerprint(cites)
	brief, err := s.Brief(slug)
	if err != nil {
		return RefreshResult{}, err
	}
	var res RefreshResult
	if brief != "" {
		res.Staleness = Compare(ParseCitations(brief), cites)
	}
	// An unreadable status file fails the refresh: going on would forget a
	// recorded rejection and propose (or auto-approve) those revisions again.
	prev, err := s.Status(slug)
	if err != nil {
		return RefreshResult{}, err
	}
	// The status is saved without a rejection of its own: saveRefreshStatus
	// keeps the one on disk at write time, so a Reject (or Approve) sent
	// while this refresh drafted is not overwritten.
	st := Status{Slug: slug, CheckedAt: now, Fingerprint: fp, Staleness: res.Staleness}
	seen := brief
	save := func(r RefreshResult) (RefreshResult, error) { return r, s.saveRefreshStatus(st, seen, cites) }

	prop, err := s.Proposal(slug)
	if err != nil {
		return RefreshResult{}, err
	}
	switch {
	case brief != "" && !res.Staleness.Any():
		res.Outcome = OutcomeCurrent
		return save(res)
	case prop != nil && prop.Fingerprint == fp:
		res.Outcome, res.DraftedBy = OutcomePending, prop.DraftedBy
		return save(res)
	case prev.Rejected != "" && prev.Rejected == fp:
		res.Outcome = OutcomeRejected
		return save(res)
	case len(sources) == 0:
		res.Outcome = OutcomeEmpty
		return save(res)
	}

	var summaries map[string]string
	res.DraftedBy = DraftedByTemplate
	if in.Draft != nil {
		out, derr := in.Draft(DraftPrompt(cmp.Or(in.Context.Name, slug), sources))
		if derr == nil {
			if sum, ok := ParseDraft(out, sources); ok {
				summaries, res.DraftedBy = sum, cmp.Or(in.DraftedBy, "agent")
			} else {
				derr = errors.New("knowledge: the drafting turn returned no usable summary")
			}
		}
		res.DraftErr = derr
	}
	text := Compose(slug, in.Context.Name, sources, summaries, res.DraftedBy)
	reason := "new"
	if brief != "" {
		reason = "stale"
	}
	written, err := s.writeRefreshed(Proposal{
		Slug: slug, ProjectName: logging.RedactString(in.Context.Name), CreatedAt: now, DraftedBy: res.DraftedBy,
		Fingerprint: fp, Reason: reason, Brief: text, Sources: cites,
	}, res.DraftedBy == DraftedByTemplate && in.AutoApproveTemplate)
	if err != nil {
		return RefreshResult{}, err
	}
	if written != "" {
		st.Staleness, seen = Staleness{}, written
		res.Outcome = OutcomeApproved
		return save(res)
	}
	res.Outcome = OutcomeProposed
	return save(res)
}

// writeRefreshed writes a refresh's brief as the pending proposal or, with
// autoApprove, as the brief, carrying the section of answers over: the
// pending proposal's when there is one (it may add answers a person has
// not seen yet), else the approved brief's. A brief that would add answers
// not yet approved is never written by itself: it becomes a proposal, so a
// person reviews the answers with it. Under storeMu, so an answer
// ProposeFact added while the refresh drafted is kept. It returns the
// brief it wrote, "" when it wrote a proposal.
func (s Store) writeRefreshed(p Proposal, autoApprove bool) (string, error) {
	storeMu.Lock()
	defer storeMu.Unlock()
	brief, err := s.Brief(p.Slug)
	if err != nil {
		return "", err
	}
	approved := parseFacts(brief)
	carried := approved
	pending, err := s.Proposal(p.Slug)
	if err != nil {
		return "", err
	}
	if pending != nil {
		carried = parseFacts(pending.Brief)
	}
	carried = boundFacts(carried)
	p.Brief = withFacts(p.Brief, carried)
	p.Sources = slices.Concat(p.Sources, factCitations(carried))
	if autoApprove && len(addedFacts(carried, approved)) == 0 {
		if err := s.WriteBrief(p.Slug, p.Brief); err != nil {
			return "", err
		}
		if err := os.Remove(s.proposalPath(p.Slug)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return "", fmt.Errorf("knowledge: remove proposal: %w", err)
		}
		return p.Brief, nil
	}
	return "", writeJSON(s.proposalPath(p.Slug), p)
}

// RecordError writes a failed refresh into the status file, keeping the last
// successful check's staleness.
func (s Store) RecordError(slug string, now time.Time, err error) error {
	if err == nil || !ValidSlug(slug) {
		return nil
	}
	st, _ := s.Status(slug)
	st.Slug, st.CheckedAt = slug, now.UTC()
	st.Error = Truncate(logging.RedactString(err.Error()), 300)
	return s.SaveStatus(st)
}
