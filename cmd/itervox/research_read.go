package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/vnovick/itervox/internal/domain"
	"github.com/vnovick/itervox/internal/issueplan"
	"github.com/vnovick/itervox/internal/memory"
	"github.com/vnovick/itervox/internal/orchestrator"
	"github.com/vnovick/itervox/internal/server"
	"github.com/vnovick/itervox/internal/tracker"
)

// itervoxMarkerRe matches the hidden markers Itervox adds to its comments
// (managed, idempotency key): noise to a reader.
var itervoxMarkerRe = regexp.MustCompile(`<!--\s*itervox:[^>]*-->`)

// ReadWork implements server.WorkResearcher: the item an id names, in full
// and bounded. An issue must be in the tracked scope (the list read decides
// before any by-ID read); a handoff must belong to an issue the project
// knows (tracked, run, planned or with a pull request); a memory entry must
// be one the run's profile may use.
func (a *researchAdapter) ReadWork(ctx context.Context, req server.WorkReadRequest) (server.WorkReadView, error) {
	ctx, cancel := context.WithTimeout(ctx, researchTimeout)
	defer cancel()
	kind, key, ok := server.ParseWorkID(req.ID)
	if !ok {
		return server.WorkReadView{}, server.ErrWorkNotFound
	}
	var (
		out server.WorkReadView
		err error
	)
	switch kind {
	case server.WorkKindIssue:
		out, err = a.readIssue(ctx, key)
	case server.WorkKindPlan:
		out, err = a.readPlan(key)
	case server.WorkKindHandoff:
		out, err = a.readHandoff(ctx, key)
	case server.WorkKindPR:
		out, err = a.readPR(key)
	case server.WorkKindMemory:
		out, err = a.readMemory(key, req.Profile)
	case server.WorkKindAnswer:
		out, err = a.readAnswer(ctx, key)
	default:
		err = server.ErrWorkNotFound
	}
	if err == nil {
		slog.Debug("research: read", "issue_identifier", req.Identifier, "kind", kind)
	}
	return out, err
}

// readIssue reads a tracked issue by ID (its description and comments, from
// the tracker). The list read keeps it in the tracked scope; when the by-ID
// read fails, the listed copy comes back without its comments.
func (a *researchAdapter) readIssue(ctx context.Context, identifier string) (server.WorkReadView, error) {
	issues, err := a.trackedIssues(ctx)
	if err != nil {
		return server.WorkReadView{}, fmt.Errorf("%w: tracker list read: %w", server.ErrWorkUnavailable, err)
	}
	i := slices.IndexFunc(issues, func(iss domain.Issue) bool { return iss.Identifier == identifier })
	if i < 0 {
		return server.WorkReadView{}, server.ErrWorkNotFound
	}
	var out server.WorkReadView
	iss := issues[i]
	detail, err := a.tr.FetchIssueDetail(ctx, iss.ID)
	if err != nil || detail == nil {
		slog.Warn("research: by-ID read failed; returning the listed issue without its comments",
			"issue_identifier", identifier, "error", err)
		out.Partial, out.Unavailable = true, []string{"comments"}
		iss.Comments = nil
	} else {
		iss = *detail
	}
	out.Item = server.WorkItem{
		ID: server.WorkID(server.WorkKindIssue, identifier), Kind: server.WorkKindIssue,
		Identifier: identifier, Title: iss.Title, State: iss.State, Link: stringValue(iss.URL),
		Text: server.ResearchBound(stringValue(iss.Description), researchIndexBytes),
	}
	out.Item.Truncated = len(out.Item.Text) < len(stringValue(iss.Description))
	comments := iss.Comments
	if extra := len(comments) - server.ResearchMaxComments; extra > 0 {
		out.Item.CommentsOmitted = extra
		comments = comments[extra:]
	}
	for _, c := range comments {
		body := strings.TrimSpace(itervoxMarkerRe.ReplaceAllString(c.Body, ""))
		out.Item.Comments = append(out.Item.Comments, server.WorkComment{
			Author: c.AuthorName, At: c.CreatedAt, Itervox: tracker.IsManagedComment(c),
			Body: server.ResearchBound(body, researchIndexBytes),
		})
	}
	return out, nil
}

// readPlan reads an issue's plan file.
func (a *researchAdapter) readPlan(identifier string) (server.WorkReadView, error) {
	if a.plans == nil || !issueplan.ValidIdentifier(identifier) {
		return server.WorkReadView{}, server.ErrWorkNotFound
	}
	p, ok, err := a.plans.Load(identifier)
	if err != nil {
		return server.WorkReadView{}, fmt.Errorf("%w: plan: %w", server.ErrWorkUnavailable, err)
	}
	if !ok {
		return server.WorkReadView{}, server.ErrWorkNotFound
	}
	return server.WorkReadView{Item: server.WorkItem{
		ID: server.WorkID(server.WorkKindPlan, identifier), Kind: server.WorkKindPlan,
		Identifier: identifier, Title: "Plan for " + identifier, State: p.Status,
		Text: researchPlanText(p),
	}}, nil
}

// readHandoff reads one handoff of a known issue: only a file its listing
// shows, read as the listing reads it (orchestrator.OpenHandoff: a regular
// .md file in the worktree's own handoff directory, never through a
// symlink, never blocking). Its header is the one search-work gives it.
func (a *researchAdapter) readHandoff(ctx context.Context, key string) (server.WorkReadView, error) {
	identifier, name, ok := strings.Cut(key, "/")
	if !ok || identifier == "" || name == "" || strings.ContainsAny(name, `/\`) || a.handoffs == nil || a.worktree == nil {
		return server.WorkReadView{}, server.ErrWorkNotFound
	}
	known, err := a.knownIdentifier(ctx, identifier)
	if err != nil {
		return server.WorkReadView{}, err
	}
	if !known {
		return server.WorkReadView{}, server.ErrWorkNotFound
	}
	refs := a.handoffs(identifier)
	i := slices.IndexFunc(refs, func(r orchestrator.HandoffRef) bool { return path.Base(r.Path) == name })
	if i < 0 {
		return server.WorkReadView{}, server.ErrWorkNotFound
	}
	text, cut, err := readHandoffFile(a.worktree(identifier), name)
	if err != nil {
		return server.WorkReadView{}, err
	}
	it := handoffResearchItem(identifier, refs[i])
	return server.WorkReadView{Item: server.WorkItem{
		ID: it.ID, Kind: it.Kind, Identifier: it.Identifier, Title: it.Title, State: it.State, Text: text, Truncated: cut,
	}}, nil
}

// readHandoffFile reads name from worktree's handoff directory, at most
// researchIndexBytes of it (cut reports a cut). A handoff that is not there
// (or not a regular file) is not found; one that could not be read (its
// directory not searchable, too many open files) is unavailable, a retry.
func readHandoffFile(worktree, name string) (text string, cut bool, err error) {
	if worktree == "" {
		return "", false, server.ErrWorkNotFound
	}
	f, err := orchestrator.OpenHandoff(worktree, name)
	if errors.Is(err, fs.ErrNotExist) {
		return "", false, server.ErrWorkNotFound
	}
	if err != nil {
		return "", false, fmt.Errorf("%w: handoff: %w", server.ErrWorkUnavailable, err)
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(io.LimitReader(f, researchIndexBytes+1))
	if err != nil {
		return "", false, fmt.Errorf("%w: handoff: %w", server.ErrWorkUnavailable, err)
	}
	text = server.ResearchBound(string(data), researchIndexBytes)
	return text, len(text) < len(data), nil
}

// knownIdentifier reports whether the project knows the issue: Itervox ran
// it, planned it or opened a pull request for it here, or it is in the
// tracked scope (corpus's known set, read for one issue). When a source it
// needed could not be read (the tracker list, the issue's plan file), it
// cannot tell: an error wrapping server.ErrWorkUnavailable, a retry, never
// "not found".
func (a *researchAdapter) knownIdentifier(ctx context.Context, identifier string) (bool, error) {
	if slices.ContainsFunc(a.runHistory(), func(r orchestrator.CompletedRun) bool { return r.Identifier == identifier }) {
		return true, nil
	}
	var planErr error
	if a.plans != nil && issueplan.ValidIdentifier(identifier) {
		_, ok, err := a.plans.Load(identifier)
		if ok && err == nil {
			return true, nil
		}
		planErr = err
	}
	if a.prs != nil && slices.ContainsFunc(a.prs(), func(pr orchestrator.PROutcome) bool { return pr.Identifier == identifier }) {
		return true, nil
	}
	issues, err := a.trackedIssues(ctx)
	if err != nil {
		return false, fmt.Errorf("%w: tracker list read: %w", server.ErrWorkUnavailable, err)
	}
	if slices.ContainsFunc(issues, func(iss domain.Issue) bool { return iss.Identifier == identifier }) {
		return true, nil
	}
	if planErr != nil {
		return false, fmt.Errorf("%w: plan: %w", server.ErrWorkUnavailable, planErr)
	}
	return false, nil
}

// readPR reads a pull request's record in the outcome ledger.
func (a *researchAdapter) readPR(prURL string) (server.WorkReadView, error) {
	if a.prs == nil {
		return server.WorkReadView{}, server.ErrWorkNotFound
	}
	prs := a.prs()
	i := slices.IndexFunc(prs, func(pr orchestrator.PROutcome) bool { return pr.PRURL == prURL })
	if i < 0 {
		return server.WorkReadView{}, server.ErrWorkNotFound
	}
	pr := prs[i]
	it := prResearchItem(pr, "")
	lines := []string{"Pull request: " + pr.PRURL}
	if pr.Identifier != "" {
		lines = append(lines, "Issue: "+pr.Identifier)
	}
	lines = append(lines, "Outcome: "+pr.State)
	for _, t := range []struct {
		label string
		at    time.Time
	}{{"Opened", pr.OpenedAt}, {"Merged or closed", pr.ClosedAt}, {"Reverted", pr.RevertedAt}} {
		if !t.at.IsZero() {
			lines = append(lines, t.label+": "+t.at.UTC().Format(time.RFC3339))
		}
	}
	if pr.Source != "" {
		lines = append(lines, "Last change reported by: "+pr.Source)
	}
	return server.WorkReadView{Item: server.WorkItem{
		ID: it.ID, Kind: it.Kind, Identifier: it.Identifier, Title: it.Title, State: it.State, Link: it.Link,
		Text: strings.Join(lines, "\n"),
	}}, nil
}

// readMemory reads a memory entry the run's profile may use.
func (a *researchAdapter) readMemory(id, profile string) (server.WorkReadView, error) {
	entries, errs := memory.ReadEntries(a.workflowPath)
	usable := memory.ApplicableEntries(entries, profile)
	i := slices.IndexFunc(usable, func(e memory.Entry) bool { return strings.EqualFold(e.ID, id) })
	if i < 0 {
		if len(errs) > 0 {
			return server.WorkReadView{}, fmt.Errorf("%w: memory: %s", server.ErrWorkUnavailable, errs[0].Message)
		}
		return server.WorkReadView{}, server.ErrWorkNotFound
	}
	e := usable[i]
	text := e.Text
	if len(e.Tags) > 0 {
		text += "\n\nTags: " + strings.Join(e.Tags, ", ")
	}
	return server.WorkReadView{Item: server.WorkItem{
		ID: server.WorkID(server.WorkKindMemory, e.ID), Kind: server.WorkKindMemory,
		Title: strings.TrimSpace(firstLine(e.Text)), State: string(e.Type), Text: text,
	}}, nil
}

// readAnswer reads an answered question from the answers log.
func (a *researchAdapter) readAnswer(ctx context.Context, id string) (server.WorkReadView, error) {
	if a.answers == nil {
		return server.WorkReadView{}, server.ErrWorkNotFound
	}
	answers, err := a.answers.Answers(ctx)
	if err != nil {
		return server.WorkReadView{}, fmt.Errorf("%w: answers: %w", server.ErrWorkUnavailable, err)
	}
	i := slices.IndexFunc(answers, func(ans researchAnswer) bool { return ans.ID == id })
	if i < 0 {
		return server.WorkReadView{}, server.ErrWorkNotFound
	}
	ans := answers[i]
	it := answerResearchItem(ans)
	text := "Question:\n" + strings.TrimSpace(ans.Question) + "\n\nAnswer:\n" + strings.TrimSpace(ans.Answer)
	if ans.AnsweredBy != "" || !ans.AnsweredAt.IsZero() {
		text += "\n\nAnswered"
		if ans.AnsweredBy != "" {
			text += " by " + ans.AnsweredBy
		}
		if !ans.AnsweredAt.IsZero() {
			text += " on " + ans.AnsweredAt.UTC().Format(time.RFC3339)
		}
	}
	return server.WorkReadView{Item: server.WorkItem{
		ID: it.ID, Kind: it.Kind, Identifier: it.Identifier, Title: it.Title, State: it.State, Text: text,
	}}, nil
}

// researchPlanText is a plan as plain text: what it proposes, not an
// instruction to follow it (an approved plan's handoff tells its own
// issue's worker to; another issue's reader must not take that as its own).
// Steps' tags, the flow and the decisions read as the handoff reads them
// (issueplan.StepTags, FlowLines, Decision).
func researchPlanText(p issueplan.Plan) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Plan for %s: %s", p.Identifier, p.Status)
	if p.Revision > 0 {
		fmt.Fprintf(&b, ", revision %d", p.Revision)
	}
	if !p.UpdatedAt.IsZero() {
		b.WriteString(", updated " + p.UpdatedAt.UTC().Format(time.RFC3339))
	}
	b.WriteString(".\n")
	if !p.Grounded {
		b.WriteString("Planned from the issue text alone, without a checkout of the repository.\n")
	}
	if s := strings.TrimSpace(p.Summary); s != "" {
		b.WriteString("\nSummary:\n" + s + "\n")
	}
	if len(p.Steps) > 0 {
		b.WriteString("\nSteps:\n")
		for i, s := range p.Steps {
			fmt.Fprintf(&b, "%d. %s", i+1, s.Title)
			if tags := issueplan.StepTags(s); tags != "" {
				b.WriteString(" (" + tags + ")")
			}
			b.WriteString("\n")
			if d := strings.TrimSpace(s.Detail); d != "" {
				b.WriteString("   " + strings.ReplaceAll(d, "\n", "\n   ") + "\n")
			}
			if len(s.Files) > 0 {
				b.WriteString("   Files: " + strings.Join(s.Files, ", ") + "\n")
			}
		}
	}
	if lines := issueplan.FlowLines(p); len(lines) > 0 {
		b.WriteString("\nFlow:\n- " + strings.Join(lines, "\n- ") + "\n")
	}
	if len(p.Questions) > 0 {
		b.WriteString("\nDecisions:\n")
		for _, q := range p.Questions {
			fmt.Fprintf(&b, "- %s\n  Decision: %s\n", q.Text, cmp.Or(issueplan.Decision(p, q), "not decided"))
		}
	}
	for _, l := range []struct {
		title string
		items []string
	}{{"Assumptions", p.Assumptions}, {"Risks", p.Risks}, {"Checks", p.Checks}} {
		if len(l.items) > 0 {
			b.WriteString("\n" + l.title + ":\n- " + strings.Join(l.items, "\n- ") + "\n")
		}
	}
	if len(p.Children) > 0 {
		ids := make([]string, 0, len(p.Children))
		for _, c := range p.Children {
			ids = append(ids, c.Identifier)
		}
		b.WriteString("\nSplit into: " + strings.Join(ids, ", ") + "\n")
	}
	if e := strings.TrimSpace(p.Error); e != "" {
		b.WriteString("\nDrafting failed: " + e + "\n")
	}
	if n := strings.TrimSpace(p.Note); n != "" {
		b.WriteString("\nOperator's note to the planner:\n" + n + "\n")
	}
	return server.ResearchBound(b.String(), researchIndexBytes)
}
