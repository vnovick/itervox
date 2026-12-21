package orchestrator

import (
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/vnovick/itervox/internal/agent"
	"github.com/vnovick/itervox/internal/answers"
	"github.com/vnovick/itervox/internal/config"
	"github.com/vnovick/itervox/internal/logging"
	"github.com/vnovick/itervox/internal/memory"
	"github.com/vnovick/itervox/internal/metrics"
)

// Drafted answers (docs/design/manager.md §4.4). A profile whose
// allowed_actions lists suggest_input attaches a drafted answer, and the
// items it relied on, to an issue's waiting question. A draft never
// answers: only a person's reply does, through the paths that exist. It is
// event-loop state on the InputRequiredEntry, persisted with the entry in
// input_required.json and gone when the question is answered or dismissed.
// A guardrail approval never gets one, and a question gets at most one.

// Bounds of a drafted answer. MaxSuggestionRunes matches Slack's reply box,
// so a draft fits every surface.
const (
	MaxSuggestionRunes       = 3000
	MaxSuggestionSources     = 8
	MaxSuggestionSourceRunes = 300
)

// InputSuggestion is a drafted answer to a waiting question.
type InputSuggestion struct {
	// Text is the drafted answer, redacted.
	Text string
	// Sources are what the draft relied on: issue identifiers, PR or plan
	// links, earlier answers. Redacted, at most MaxSuggestionSources.
	Sources []string
	// DraftedBy is the drafting run's profile; RunID that run.
	DraftedBy string
	RunID     string
	DraftedAt time.Time
}

// EventInputSuggested carries a drafted answer to the event loop.
const EventInputSuggested EventType = "InputSuggested"

// FeedInputSuggested: a drafted answer was attached to a waiting question.
// The payload names the drafting profile only, never the draft.
const FeedInputSuggested = "input_suggested"

// ErrSuggestionInvalid is returned for an empty or oversized draft.
var ErrSuggestionInvalid = errors.New("orchestrator: invalid drafted answer")

// ErrSuggestionExists is returned for a draft on a question that already
// has one: a question takes one draft.
var ErrSuggestionExists = errors.New("orchestrator: the question already has a drafted answer")

// SuggestInput hands a drafted answer for identifier's waiting question to
// the event loop, which decides whether the issue waits on a question that
// can take a draft. It returns ErrSuggestionInvalid for an empty or
// oversized draft, ErrSuggestionExists when the published snapshot already
// shows the question with a draft, ErrBusy when the event channel is full,
// and nil once the draft is queued. Safe from any goroutine.
func (o *Orchestrator) SuggestInput(identifier string, s InputSuggestion) error {
	s, err := normalizeSuggestion(s)
	if err != nil {
		return err
	}
	// The loop refuses a second draft in any case; refusing it here tells
	// the agent. A draft sent before the snapshot shows the first one is
	// still refused by the loop, only silently.
	o.snapMu.RLock()
	entry := o.lastSnap.InputRequiredIssues[identifier]
	drafted := entry != nil && entry.Suggestion != nil
	o.snapMu.RUnlock()
	if drafted {
		return ErrSuggestionExists
	}
	if s.DraftedAt.IsZero() {
		s.DraftedAt = time.Now()
	}
	select {
	case o.events <- OrchestratorEvent{Type: EventInputSuggested, Identifier: identifier, suggestion: &s}:
		return nil
	default:
		metrics.EventDropped()
		slog.Warn("orchestrator: drafted-answer event channel full", "identifier", identifier)
		return ErrBusy
	}
}

// ValidateSuggestion is the daemon's own check of a draft: an error wrapping
// ErrSuggestionInvalid for what SuggestInput would refuse as invalid, nil
// otherwise. `itervox action suggest-input` checks with it before sending.
func ValidateSuggestion(text string, sources []string) error {
	_, err := normalizeSuggestion(InputSuggestion{Text: text, Sources: sources})
	return err
}

// normalizeSuggestion trims and redacts a draft and checks its bounds. The
// bounds are measured on the redacted text, as it is stored and shown:
// masking a secret can make text longer, and a draft accepted here must
// load back from disk (suggestionFromDisk applies them again).
func normalizeSuggestion(s InputSuggestion) (InputSuggestion, error) {
	text := strings.TrimSpace(s.Text)
	if text == "" {
		return s, fmt.Errorf("%w: the text is empty", ErrSuggestionInvalid)
	}
	if text = logging.RedactString(text); utf8.RuneCountInString(text) > MaxSuggestionRunes {
		return s, fmt.Errorf("%w: the text is longer than %d characters", ErrSuggestionInvalid, MaxSuggestionRunes)
	}
	out := InputSuggestion{Text: text, DraftedBy: s.DraftedBy, RunID: s.RunID, DraftedAt: s.DraftedAt}
	for _, src := range s.Sources {
		src = strings.TrimSpace(src)
		if src == "" {
			continue
		}
		if src = logging.RedactString(src); utf8.RuneCountInString(src) > MaxSuggestionSourceRunes {
			return s, fmt.Errorf("%w: a source is longer than %d characters", ErrSuggestionInvalid, MaxSuggestionSourceRunes)
		}
		if !slices.Contains(out.Sources, src) {
			out.Sources = append(out.Sources, src)
		}
	}
	if len(out.Sources) > MaxSuggestionSources {
		return s, fmt.Errorf("%w: more than %d sources", ErrSuggestionInvalid, MaxSuggestionSources)
	}
	return out, nil
}

// handleInputSuggested attaches a draft to the issue's waiting question.
// It is ignored for an issue that waits on nothing, for a guardrail
// approval, and when the question already has a draft. Event loop only.
func (o *Orchestrator) handleInputSuggested(state *State, ev OrchestratorEvent) {
	s := ev.suggestion
	entry := state.InputRequiredIssues[ev.Identifier]
	switch {
	case s == nil:
		o.eventLeftStateUnchanged = true
		return
	case entry == nil:
		slog.Info("orchestrator: drafted answer for an issue with no waiting question; ignored", "identifier", ev.Identifier)
		o.eventLeftStateUnchanged = true
		return
	case entry.GuardrailApprovalID != "":
		slog.Warn("orchestrator: a drafted answer for a guardrail approval; ignored", "identifier", ev.Identifier)
		o.eventLeftStateUnchanged = true
		return
	case entry.Suggestion != nil:
		slog.Info("orchestrator: the question already has a drafted answer; ignored", "identifier", ev.Identifier)
		o.eventLeftStateUnchanged = true
		return
	}
	entry.Suggestion = cloneSuggestion(s)
	o.emitFeed(state, FeedInputSuggested, ev.Identifier, FeedPayload{Profile: s.DraftedBy})
	slog.Info("orchestrator: drafted answer attached to the waiting question",
		"identifier", ev.Identifier, "drafted_by", s.DraftedBy, "sources", len(s.Sources))
	if o.OnStateChange != nil {
		o.OnStateChange()
	}
}

// redraftSkipped reports, and logs, that dispatch would draft a second
// answer: an input_required run whose profile holds suggest_input, for a
// question that already has a draft. A question takes one draft (the loop
// refuses a second), and a restart or a reload replays the input_required
// rules for every waiting question, so that run would be spent for
// nothing. Event loop.
func (o *Orchestrator) redraftSkipped(state *State, identifier string, dispatch AutomationDispatch) bool {
	if dispatch.Trigger.Type != config.AutomationTriggerInputRequired {
		return false
	}
	if entry := state.InputRequiredIssues[identifier]; entry == nil || entry.Suggestion == nil {
		return false
	}
	o.cfgMu.RLock()
	drafts := slices.Contains(config.NormalizeAllowedActions(o.cfg.Agent.Profiles[dispatch.ProfileName].AllowedActions), config.AgentActionSuggestInput)
	o.cfgMu.RUnlock()
	if drafts {
		slog.Info("orchestrator: the question already has a drafted answer; its drafting automation does not run again",
			"identifier", identifier, "automation", dispatch.AutomationID, "profile", dispatch.ProfileName)
	}
	return drafts
}

func cloneSuggestion(s *InputSuggestion) *InputSuggestion {
	if s == nil {
		return nil
	}
	c := *s
	c.Sources = slices.Clone(s.Sources)
	return &c
}

// SetAnswersLog sets where answered questions are logged (answers.jsonl in
// the project's log directory). Nil logs nothing. Safe before or during Run.
func (o *Orchestrator) SetAnswersLog(l *answers.Log) {
	o.answersLog.Store(l)
}

// AnswersLog is the answers log SetAnswersLog set (nil when none); the
// research action reads it. Safe from any goroutine.
func (o *Orchestrator) AnswersLog() *answers.Log {
	return o.answersLog.Load()
}

// recordAnswer hands an answered question to the answers log, off the
// loop: the question's first lines, the answer, how it arrived, the issue's
// project, and what the person did with a drafted answer and what the
// draft cited. Event loop only.
func (o *Orchestrator) recordAnswer(entry *InputRequiredEntry, answer, via string) {
	l := o.answersLog.Load()
	if l == nil || entry == nil {
		return
	}
	e := answers.Entry{
		At:         time.Now(),
		Identifier: entry.Identifier,
		Question:   strings.ReplaceAll(entry.Context, agent.InputRequiredSentinel, ""),
		Answer:     answer,
		Via:        via,
		Project:    entry.ProjectSlug,
	}
	if s := entry.Suggestion; s != nil {
		e.Draft, e.DraftedBy = answers.DraftOutcome(s.Text, answer), s.DraftedBy
		e.Sources = slices.Clone(s.Sources)
	}
	goSafe(&o.answersWg, "answers-log", entry.Identifier, func() {
		stored, err := l.Append(e)
		if err != nil {
			o.answersFailed(e.Identifier, "answers", "answered question not logged", err)
			return
		}
		// The cited answer first: what it counted, or a brief that holds it,
		// the repeated-answer check leaves alone (one place per answer).
		counted := o.proposeNeededFacts(l, stored)
		o.proposeRepeatedAnswer(l, stored, counted)
	}, nil)
}

// answersFailed reports a failure on the answers goroutine: logged, and
// recorded in the failure ring like the other off-loop writes.
func (o *Orchestrator) answersFailed(identifier, source, what string, err error) {
	slog.Warn("orchestrator: "+what, "identifier", identifier, "error", err)
	o.RecordFailure(FailureRecord{
		Kind: FailureKindPersist, Source: source, Identifier: identifier,
		Message: fmt.Sprintf("%s: %v", what, err),
	})
}

// proposeRepeatedAnswer proposes a memory entry when a person's answer
// repeats the answer people gave the same question on other issues
// (answers.FindRepeat, docs/design/manager.md §5). It goes through the
// lesson proposal path: a rejected one stays rejected, a duplicate bumps
// the existing lesson, and nothing reaches a prompt before it is approved
// (unless memory.lessons.auto_approve says so). An answer the manager's
// drafts kept citing is left to that check (answers_facts.go): the same
// lesson as one it just counted (counted), or as one the issue's project
// brief holds or proposes, is not proposed here. On the answers goroutine,
// never the event loop: the loop hears of it only as a feed event.
func (o *Orchestrator) proposeRepeatedAnswer(l *answers.Log, latest answers.Entry, counted []string) {
	if !o.lessonsOn() {
		return
	}
	entries, err := l.Read()
	if err != nil {
		o.answersFailed(latest.Identifier, "answers", "repeated answers not checked", err)
		return
	}
	rep, ok := answers.FindRepeat(entries, latest)
	if !ok {
		return
	}
	entry := memory.RepeatedAnswerEntry(rep.Question, rep.Answer, rep.Issues)
	if sameAnswerLesson(counted, entry.Text) || o.briefHoldsAnswer(latest.Project, entry.Text) {
		slog.Info("orchestrator: a repeated answer the manager's drafts kept citing; left to that proposal",
			"identifier", latest.Identifier, "project", latest.Project)
		return
	}
	store := memory.Store{WorkflowPath: o.cfg.WorkflowPath}
	res, err := store.ProposeLesson(entry, o.lessonProposeOptions())
	if err != nil {
		o.answersFailed(latest.Identifier, "lessons", "repeated answer not proposed as memory", err)
		return
	}
	slog.Info("orchestrator: a question answered the same way on several issues",
		"identifier", latest.Identifier, "issues", len(rep.Issues), "outcome", res.Outcome, "memory_id", res.Entry.ID)
	if res.Outcome == memory.LessonProposed || res.Outcome == memory.LessonApproved {
		o.RecordFeedEvent(FeedEvent{Kind: FeedLessonProposed, Identifier: latest.Identifier,
			Payload: FeedPayload{Outcome: string(res.Outcome), MemoryID: res.Entry.ID}})
	}
}
