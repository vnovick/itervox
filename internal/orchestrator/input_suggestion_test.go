package orchestrator

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/answers"
	"github.com/vnovick/itervox/internal/config"
	"github.com/vnovick/itervox/internal/domain"
	"github.com/vnovick/itervox/internal/logging"
	"github.com/vnovick/itervox/internal/tracker"
)

// suggestionRig is an orchestrator with ENG-1 waiting on a question.
func suggestionRig(t *testing.T) (*Orchestrator, State) {
	t.Helper()
	cfg := testConfig()
	cfg.Agent.MaxConcurrentAgents = 0
	issue := domain.Issue{ID: "id1", Identifier: "ENG-1", Title: "Totals", State: "In Progress"}
	o := New(cfg, tracker.NewMemoryTracker([]domain.Issue{issue}, cfg.Tracker.ActiveStates, cfg.Tracker.TerminalStates), &blockedRunner{}, nil)
	state := NewState(cfg)
	state.InputRequiredIssues["ENG-1"] = &InputRequiredEntry{
		IssueID: "id1", Identifier: "ENG-1", SessionID: "s1", Context: "Round totals to the cent?\nSecond line\nThird\nFourth",
		Backend: "claude", ProjectSlug: "checkout", QueuedAt: time.Now(),
	}
	return o, state
}

func suggest(t *testing.T, o *Orchestrator, state State, identifier string, s InputSuggestion) State {
	t.Helper()
	require.NoError(t, o.SuggestInput(identifier, s))
	ev := <-o.events
	require.Equal(t, EventInputSuggested, ev.Type)
	return o.handleEvent(t.Context(), state, ev)
}

// TestSuggestionNeverAnswersTheQuestion: a drafted answer is attached to
// the waiting question and nothing else happens: the question still
// waits, no resume is queued, and the issue is not paused.
func TestSuggestionNeverAnswersTheQuestion(t *testing.T) {
	o, state := suggestionRig(t)
	state = suggest(t, o, state, "ENG-1", InputSuggestion{
		Text: "Yes, round half-up to the cent, as DEMO-9 decided.", Sources: []string{"DEMO-9", " "}, DraftedBy: "manager", RunID: "run-m",
	})

	entry := state.InputRequiredIssues["ENG-1"]
	require.NotNil(t, entry, "the question still waits for a person")
	require.NotNil(t, entry.Suggestion)
	assert.Equal(t, "Yes, round half-up to the cent, as DEMO-9 decided.", entry.Suggestion.Text)
	assert.Equal(t, []string{"DEMO-9"}, entry.Suggestion.Sources, "empty sources are dropped")
	assert.Equal(t, "manager", entry.Suggestion.DraftedBy)
	assert.Empty(t, state.PendingInputResumes, "a draft never queues a resume")
	assert.Empty(t, state.PausedIdentifiers)
	assert.Empty(t, state.Running)
}

// TestSuggestedFeedEventCarriesNoText: the input_suggested feed event names
// the drafting profile and never carries the draft.
func TestSuggestedFeedEventCarriesNoText(t *testing.T) {
	o, state := suggestionRig(t)
	state = suggest(t, o, state, "ENG-1", InputSuggestion{Text: "Use the SECRET plan from DEMO-4", DraftedBy: "manager"})

	require.NotEmpty(t, state.Feed)
	ev := state.Feed[len(state.Feed)-1]
	assert.Equal(t, FeedInputSuggested, ev.Kind)
	assert.Equal(t, "ENG-1", ev.Identifier)
	assert.Equal(t, "manager", ev.Payload.Profile)
	raw, err := json.Marshal(ev)
	require.NoError(t, err)
	assert.NotContains(t, string(raw), "SECRET")
	assert.NotContains(t, string(raw), "DEMO-4")
}

// TestSuggestionRefusals: no draft for a guardrail approval, for an issue
// that waits on nothing, or for a question that already has one (the
// first draft stays); an empty or oversized draft never reaches the loop.
func TestSuggestionRefusals(t *testing.T) {
	o, state := suggestionRig(t)
	state = suggest(t, o, state, "ENG-1", InputSuggestion{Text: "first"})
	state = suggest(t, o, state, "ENG-1", InputSuggestion{Text: "second"})
	assert.Equal(t, "first", state.InputRequiredIssues["ENG-1"].Suggestion.Text, "one draft per question")

	state = suggest(t, o, state, "ENG-404", InputSuggestion{Text: "nobody asked"})
	assert.NotContains(t, state.InputRequiredIssues, "ENG-404")

	state.InputRequiredIssues["ENG-2"] = &InputRequiredEntry{IssueID: "id2", Identifier: "ENG-2", GuardrailApprovalID: "appr-1", Context: "approve?"}
	state = suggest(t, o, state, "ENG-2", InputSuggestion{Text: "approve"})
	assert.Nil(t, state.InputRequiredIssues["ENG-2"].Suggestion, "a guardrail approval never gets a draft")

	assert.ErrorIs(t, o.SuggestInput("ENG-1", InputSuggestion{Text: "  "}), ErrSuggestionInvalid)
	assert.ErrorIs(t, o.SuggestInput("ENG-1", InputSuggestion{Text: strings.Repeat("é", MaxSuggestionRunes+1)}), ErrSuggestionInvalid)
	assert.NoError(t, o.SuggestInput("ENG-1", InputSuggestion{Text: strings.Repeat("é", MaxSuggestionRunes)}))
	<-o.events
	many := make([]string, MaxSuggestionSources+1)
	for i := range many {
		many[i] = "DEMO-" + strconv.Itoa(i) // distinct: a repeated source counts once
	}
	assert.ErrorIs(t, o.SuggestInput("ENG-1", InputSuggestion{Text: "x", Sources: many}), ErrSuggestionInvalid)
	assert.ErrorIs(t, o.SuggestInput("ENG-1", InputSuggestion{Text: "x", Sources: []string{strings.Repeat("s", MaxSuggestionSourceRunes+1)}}), ErrSuggestionInvalid)
	select {
	case ev := <-o.events:
		t.Fatalf("a refused draft reached the loop: %v", ev.Type)
	default:
	}
}

// TestSecondDraftIsRefusedToTheAgent: once the published snapshot shows
// the question with a draft, a second suggest_input is refused at once
// (ErrSuggestionExists), so the agent is told, and nothing reaches the
// loop. The loop still keeps the first draft against one that was queued
// before the snapshot showed it.
func TestSecondDraftIsRefusedToTheAgent(t *testing.T) {
	o, state := suggestionRig(t)
	require.NoError(t, o.SuggestInput("ENG-1", InputSuggestion{Text: "first"}))
	queued := <-o.events
	require.NoError(t, o.SuggestInput("ENG-1", InputSuggestion{Text: "second, before the snapshot"}))
	early := <-o.events
	state = o.handleEvent(t.Context(), state, queued)
	o.storeSnap(state)

	assert.ErrorIs(t, o.SuggestInput("ENG-1", InputSuggestion{Text: "third"}), ErrSuggestionExists)
	select {
	case ev := <-o.events:
		t.Fatalf("a refused draft reached the loop: %v", ev.Type)
	default:
	}
	state = o.handleEvent(t.Context(), state, early)
	assert.Equal(t, "first", state.InputRequiredIssues["ENG-1"].Suggestion.Text, "the loop keeps the first draft")
}

// TestSuggestionIsRedacted: a secret in the draft or a source never
// reaches the entry.
func TestSuggestionIsRedacted(t *testing.T) {
	o, state := suggestionRig(t)
	token := "ghp_abcdefghijklmnopqrstuvwxyz0123456789AB"
	state = suggest(t, o, state, "ENG-1", InputSuggestion{Text: "use " + token, Sources: []string{"see " + token}})
	s := state.InputRequiredIssues["ENG-1"].Suggestion
	require.NotNil(t, s)
	assert.NotContains(t, s.Text, token)
	assert.NotContains(t, s.Sources[0], token)
}

// TestSuggestionSourcesAreDistinct: a source named twice is kept once, in
// the order first named (each source is shown, and keyed, by its text).
func TestSuggestionSourcesAreDistinct(t *testing.T) {
	o, state := suggestionRig(t)
	state = suggest(t, o, state, "ENG-1", InputSuggestion{Text: "Round half-up.", Sources: []string{"DEMO-9", " DEMO-9 ", "https://example.com/adr", "DEMO-9"}})
	assert.Equal(t, []string{"DEMO-9", "https://example.com/adr"}, state.InputRequiredIssues["ENG-1"].Suggestion.Sources)
}

// TestSuggestionSurvivesRestart: the draft is persisted with its waiting
// question and loaded back; a snapshot copy does not share it.
func TestSuggestionSurvivesRestart(t *testing.T) {
	o, state := suggestionRig(t)
	path := filepath.Join(t.TempDir(), "input_required.json")
	o.SetInputRequiredFile(path)
	state = suggest(t, o, state, "ENG-1", InputSuggestion{Text: "Round half-up.", Sources: []string{"DEMO-9"}, DraftedBy: "manager", RunID: "run-m"})
	o.storeSnap(state)

	raw, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Contains(t, string(raw), `"suggestion"`)

	o2, _ := suggestionRig(t)
	o2.SetInputRequiredFile(path)
	loaded := o2.loadInputRequiredFromDisk(NewState(testConfig()))
	got := loaded.InputRequiredIssues["ENG-1"]
	require.NotNil(t, got)
	require.NotNil(t, got.Suggestion)
	assert.Equal(t, "Round half-up.", got.Suggestion.Text)
	assert.Equal(t, []string{"DEMO-9"}, got.Suggestion.Sources)
	assert.Equal(t, "manager", got.Suggestion.DraftedBy)
	assert.False(t, got.Suggestion.DraftedAt.IsZero())
	assert.Equal(t, "checkout", got.ProjectSlug, "the issue's project is kept with the question")

	snap := o.Snapshot()
	snap.InputRequiredIssues["ENG-1"].Suggestion.Sources[0] = "changed"
	assert.Equal(t, "DEMO-9", state.InputRequiredIssues["ENG-1"].Suggestion.Sources[0], "the snapshot owns its copy")
}

// TestRunContextCarriesTheDraft: the issue's run context (GET
// /api/v1/issues/{identifier}/context, where the hub's Slack channel
// reads it) carries the waiting question's draft, as a copy.
func TestRunContextCarriesTheDraft(t *testing.T) {
	o, state := suggestionRig(t)
	state.RunContexts = map[string]RunContext{"run-1": {RunID: "run-1", Identifier: "ENG-1", FinishedAt: time.Now()}}
	state = suggest(t, o, state, "ENG-1", InputSuggestion{Text: "Round half-up.", Sources: []string{"DEMO-9"}, DraftedBy: "manager", RunID: "run-m"})
	o.storeSnap(state)

	v, ok := o.RunContext("ENG-1")
	require.True(t, ok)
	require.NotNil(t, v.Suggestion, "the run context carries the draft")
	assert.Equal(t, *state.InputRequiredIssues["ENG-1"].Suggestion, *v.Suggestion)
	assert.Equal(t, "Round half-up.", v.Suggestion.Text)
	assert.Equal(t, []string{"DEMO-9"}, v.Suggestion.Sources)
	assert.Equal(t, "manager", v.Suggestion.DraftedBy)

	v.Suggestion.Sources[0] = "changed"
	again, _ := o.RunContext("ENG-1")
	assert.Equal(t, "DEMO-9", again.Suggestion.Sources[0], "each view owns its copy")
	assert.Equal(t, "DEMO-9", state.InputRequiredIssues["ENG-1"].Suggestion.Sources[0])
}

// TestDraftAcceptedIsDraftReloaded: the bounds are measured on the draft
// as stored (redacted), so a draft that redaction made longer is refused
// when it arrives instead of being accepted and then dropped, without a
// word, from the waiting question at the next restart or reload. A draft
// at the bound once masked survives the restart; one dropped on load (a
// hand-edited file) is logged.
func TestDraftAcceptedIsDraftReloaded(t *testing.T) {
	grows := " Use https://ci:x@builds.example.com/job and set password=\"\" in the test env."
	atBound := strings.Repeat("a", MaxSuggestionRunes-utf8.RuneCountInString(grows)) + grows
	o, _ := suggestionRig(t)
	assert.ErrorIs(t, o.SuggestInput("ENG-1", InputSuggestion{Text: atBound}), ErrSuggestionInvalid,
		"masked, the draft is past the bound")
	longSource := strings.Repeat("s", MaxSuggestionSourceRunes-len(" https://u:x@host")) + " https://u:x@host"
	assert.ErrorIs(t, o.SuggestInput("ENG-1", InputSuggestion{Text: "Round half-up.", Sources: []string{longSource}}), ErrSuggestionInvalid,
		"masked, the source is past its bound")

	masked := logging.RedactString(atBound)
	fits := masked[utf8.RuneCountInString(masked)-MaxSuggestionRunes:]
	path := filepath.Join(t.TempDir(), "input_required.json")
	o, state := suggestionRig(t)
	o.SetInputRequiredFile(path)
	state = suggest(t, o, state, "ENG-1", InputSuggestion{Text: fits, Sources: []string{longSource[3:]}, DraftedBy: "manager"})
	o.storeSnap(state)
	o2, _ := suggestionRig(t)
	o2.SetInputRequiredFile(path)
	got := o2.loadInputRequiredFromDisk(NewState(testConfig())).InputRequiredIssues["ENG-1"]
	require.NotNil(t, got)
	require.NotNil(t, got.Suggestion, "the accepted draft survives the restart")
	assert.Equal(t, state.InputRequiredIssues["ENG-1"].Suggestion.Text, got.Suggestion.Text)

	raw, err := os.ReadFile(path)
	require.NoError(t, err)
	edited := strings.Replace(string(raw), `"text":"`, `"text":"`+strings.Repeat("x", MaxSuggestionRunes), 1)
	require.NotEqual(t, string(raw), edited)
	require.NoError(t, os.WriteFile(path, []byte(edited), 0o600))
	logs := captureSlog(t)
	got = o2.loadInputRequiredFromDisk(NewState(testConfig())).InputRequiredIssues["ENG-1"]
	require.NotNil(t, got, "the question still waits")
	assert.Nil(t, got.Suggestion, "an oversized draft on disk is dropped")
	assert.Contains(t, logs.String(), "drafted answer dropped", "and the drop is logged")
}

// TestAnswersAreLoggedWithTheDraftOutcome: each answered question is
// appended to the answers log with how it arrived and what the person did
// with the draft; an opposite answer counts as their own.
func TestAnswersAreLoggedWithTheDraftOutcome(t *testing.T) {
	o, state := suggestionRig(t)
	log := answers.New(filepath.Join(t.TempDir(), answers.FileName))
	o.SetAnswersLog(log)
	state = suggest(t, o, state, "ENG-1", InputSuggestion{Text: "Round totals to the cent.", DraftedBy: "manager"})

	require.NoError(t, o.ProvideInputVia("ENG-1", "Do not round totals to the cent.", InputViaSlack))
	state = o.handleEvent(t.Context(), state, <-o.events)
	o.answersWg.Wait()

	got, err := log.Read()
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.Equal(t, "ENG-1", got[0].Identifier)
	assert.Equal(t, "slack", got[0].Via)
	assert.Equal(t, "Do not round totals to the cent.", got[0].Answer)
	assert.Equal(t, answers.DraftOwn, got[0].Draft, "the opposite of the draft is the person's own answer")
	assert.Equal(t, "manager", got[0].DraftedBy)
	assert.Equal(t, "Round totals to the cent?\nSecond line\nThird", got[0].Question, "the question's first lines")
	assert.Nil(t, state.InputRequiredIssues["ENG-1"], "the person's reply answered it")
}

// TestTrackerAnswerIsLogged: a reply written on the tracker is logged too,
// as sent as is when it repeats the draft.
func TestTrackerAnswerIsLogged(t *testing.T) {
	cfg := testConfig()
	cfg.Agent.MaxConcurrentAgents = 0
	issues := issuesWithQuestion(1)
	tr := tracker.NewMemoryTracker(issues, cfg.Tracker.ActiveStates, cfg.Tracker.TerminalStates)
	o := New(cfg, tr, &blockedRunner{}, nil)
	log := answers.New(filepath.Join(t.TempDir(), answers.FileName))
	o.SetAnswersLog(log)
	state := NewState(cfg)
	for k, e := range inputRequiredState(issues).InputRequiredIssues {
		state.InputRequiredIssues[k] = e
		e.Suggestion = &InputSuggestion{Text: "blue", DraftedBy: "manager"}
	}
	tr.AddHumanComment("id-a", "blue")

	state = o.checkTrackerReplies(t.Context(), state)
	o.answersWg.Wait()
	assert.Empty(t, state.InputRequiredIssues)
	got, err := log.Read()
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.Equal(t, "tracker", got[0].Via)
	assert.Equal(t, answers.DraftAsIs, got[0].Draft)
}

// TestAnswersLogTheDraftsSourcesAndTheProject (docs/design/manager.md §5):
// an answer to a question that had a draft records what the draft cited;
// one without a draft records no sources; both record the issue's project.
func TestAnswersLogTheDraftsSourcesAndTheProject(t *testing.T) {
	o, state := suggestionRig(t)
	log := answers.New(filepath.Join(t.TempDir(), answers.FileName))
	o.SetAnswersLog(log)
	state = suggest(t, o, state, "ENG-1", InputSuggestion{Text: "Round totals half-up to the cent.",
		Sources: []string{"answer:3f2a9c1b7d4e", "DEMO-9"}, DraftedBy: "manager"})
	require.NoError(t, o.ProvideInputVia("ENG-1", "Round totals half-up to the cent.", InputViaSlack))
	state = o.handleEvent(t.Context(), state, <-o.events)

	state.InputRequiredIssues["ENG-2"] = &InputRequiredEntry{IssueID: "id2", Identifier: "ENG-2",
		Context: "Which port does the API use?", ProjectSlug: "checkout", QueuedAt: time.Now()}
	require.NoError(t, o.ProvideInput("ENG-2", "8080"))
	_ = o.handleEvent(t.Context(), state, <-o.events)
	o.answersWg.Wait()

	got, err := log.Read()
	require.NoError(t, err)
	require.Len(t, got, 2)
	byIssue := map[string]answers.Entry{got[0].Identifier: got[0], got[1].Identifier: got[1]}
	drafted, own := byIssue["ENG-1"], byIssue["ENG-2"]
	assert.Equal(t, answers.DraftAsIs, drafted.Draft)
	assert.Equal(t, []string{"answer:3f2a9c1b7d4e", "DEMO-9"}, drafted.Sources, "the draft's sources, in its order")
	assert.Empty(t, own.Draft)
	assert.Nil(t, own.Sources, "no draft, no sources")
	assert.Equal(t, "checkout", drafted.Project)
	assert.Equal(t, "checkout", own.Project)
}

// TestDraftedQuestionDoesNotStartItsDrafterAgain: a restart or a reload
// replays the input_required rules for every waiting question. A question
// that already has a draft does not start a rule whose profile drafts
// (holds suggest_input) again: its second draft would be refused. A rule
// whose profile does not draft still runs, a question without a draft
// still gets its drafter, and a drafter queued before the draft arrived is
// dropped when the queue drains.
func TestDraftedQuestionDoesNotStartItsDrafterAgain(t *testing.T) {
	cfg := automationBaseCfg()
	cfg.Agent.Profiles = map[string]config.AgentProfile{
		"manager":   {Command: "claude", Backend: "claude", AllowedActions: []string{config.AgentActionComment, config.AgentActionSuggestInput}},
		"responder": {Command: "claude", Backend: "claude", AllowedActions: []string{config.AgentActionComment}},
	}
	issue := automationIssue("Todo")
	waiting := func(drafted bool) *InputRequiredEntry {
		e := &InputRequiredEntry{IssueID: issue.ID, Identifier: issue.Identifier, Context: "Round totals?", QueuedAt: time.Now()}
		if drafted {
			e.Suggestion = &InputSuggestion{Text: "Round half-up.", DraftedBy: "manager"}
		}
		return e
	}
	for _, tc := range []struct {
		name    string
		profile string
		drafted bool
		starts  bool
	}{
		{"a drafter, for a drafted question", "manager", true, false},
		{"a drafter, for a question without a draft", "manager", false, true},
		{"a rule that does not draft, for a drafted question", "responder", true, true},
	} {
		o := newOrchestratorForTest(cfg)
		o.SetInputRequiredAutomations([]InputRequiredAutomation{{ID: "rule", ProfileName: tc.profile}})
		state := NewState(cfg)
		entry := waiting(tc.drafted)
		state.InputRequiredIssues[issue.Identifier] = entry
		o.dispatchMatchingInputRequiredAutomations(t.Context(), &state, issue, entry, time.Now(), nil)
		_, started := state.Claimed[issue.ID]
		assert.Equal(t, tc.starts, started, tc.name)
		assert.Empty(t, state.AutomationQueue, "%s: nothing queued", tc.name)
	}

	o := newOrchestratorForTest(cfg)
	state := NewState(cfg)
	state.InputRequiredIssues[issue.Identifier] = waiting(true)
	now := time.Now()
	require.True(t, enqueueAutomation(&state, issue, AutomationDispatch{AutomationID: "rule", ProfileName: "manager",
		Trigger: AutomationTriggerContext{Type: config.AutomationTriggerInputRequired, FiredAt: now}}, string(AutomationQueueReasonNoSlots), now))
	o.drainAutomationQueueWithCandidates(t.Context(), &state, now, map[string]domain.Issue{issue.ID: issue})
	_, started := state.Claimed[issue.ID]
	assert.False(t, started, "a queued drafter does not start for a drafted question")
	assert.Empty(t, state.AutomationQueue, "it is dropped, not kept")
}
