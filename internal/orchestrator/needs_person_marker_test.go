package orchestrator

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/agent"
	"github.com/vnovick/itervox/internal/config"
	"github.com/vnovick/itervox/internal/domain"
	"github.com/vnovick/itervox/internal/tracker"
)

// markerRunner is a fake agent whose every turn succeeds with text as its
// final output.
type markerRunner struct{ text string }

func (r *markerRunner) RunTurn(context.Context, agent.Logger, func(agent.TurnResult), *string, string, string, string, string, string, int, int, agent.PermissionMode) (agent.TurnResult, error) {
	return agent.TurnResult{ResultText: r.text, LastText: r.text, InputTokens: 10, OutputTokens: 10}, nil
}

const markerOutput = "Fixed findings 1-3 and pushed.\n\n<!-- itervox:needs-person kind=\"product\" -->\n" +
	"Scope question on finding 4: should I keep the old default or change it?\n"

// runMarkerWorker runs one worker of issue ENG-1 whose agent prints out,
// with an after_run hook that writes the needs-person hook variables to a
// file, and returns its exit and what the hook read.
func runMarkerWorker(t *testing.T, cfg *config.Config, out string) (*RunEntry, string) {
	t.Helper()
	t.Setenv("HOME", t.TempDir()) // no user rules or memory files
	ws := t.TempDir()
	hookOut := filepath.Join(t.TempDir(), "hook.txt")
	cfg.Agent.MaxTurns = 1
	cfg.Hooks.AfterRun = `printf '%s|%s' "${ITERVOX_NEEDS_PERSON_KIND--}" "${ITERVOX_NEEDS_PERSON_TEXT--}" > '` + hookOut + `'`
	issue := domain.Issue{ID: "id1", Identifier: "ENG-1", Title: "T", State: "In Progress"}
	mt := tracker.NewMemoryTracker([]domain.Issue{issue}, cfg.Tracker.ActiveStates, cfg.Tracker.TerminalStates)
	o := New(cfg, mt, &markerRunner{text: out}, &stubWorkspaceProvider{path: ws})
	o.events = make(chan OrchestratorEvent, 64)
	o.workersWg.Add(issue.Identifier)
	runCtx := context.WithValue(t.Context(), runHandleKey{}, &runHandle{id: "run-np-1"})
	o.runWorker(runCtx, issue, 0, "", "claude", "claude", "", false, nil, nil, nil)
	var exit *RunEntry
	for len(o.events) > 0 {
		if ev := <-o.events; ev.Type == EventWorkerExited {
			exit = ev.RunEntry
		}
	}
	require.NotNil(t, exit, "the run exited")
	hook, err := os.ReadFile(hookOut)
	require.NoError(t, err, "the after_run hook ran")
	return exit, string(hook)
}

// TestRunOutputMarkerReachesTheExitAndTheHook (#387): a run whose final
// output has the needs-person marker succeeds (its question does not make
// it input-required), its exit carries the item, and its after_run hook
// reads ITERVOX_NEEDS_PERSON_KIND / _TEXT. With needs_person.kinds set, an
// unlisted kind is recorded as other. A run without the marker carries
// nothing and its hook reads neither variable. needs-input is unchanged:
// the sentinel still makes the run input-required.
func TestRunOutputMarkerReachesTheExitAndTheHook(t *testing.T) {
	text := "Scope question on finding 4: should I keep the old default or change it?"

	exit, hook := runMarkerWorker(t, automationBaseCfg(), markerOutput)
	assert.Equal(t, TerminalSucceeded, exit.TerminalReason, "a needs-person item does not pause the run")
	assert.Equal(t, []agent.NeedsPersonMarker{{Kind: "product", Text: text}}, exit.NeedsPerson)
	assert.Equal(t, "product|"+text, hook)

	cfg := automationBaseCfg()
	cfg.NeedsPerson.Kinds = map[string]string{"architecture": "S0456EFGH"}
	exit, hook = runMarkerWorker(t, cfg, markerOutput)
	assert.Equal(t, []agent.NeedsPersonMarker{{Kind: config.NeedsPersonOtherKind, Text: text}}, exit.NeedsPerson, "an unlisted kind is other")
	assert.Equal(t, "other|"+text, hook)

	exit, hook = runMarkerWorker(t, automationBaseCfg(), "Fixed it all.")
	assert.Equal(t, TerminalSucceeded, exit.TerminalReason)
	assert.Empty(t, exit.NeedsPerson)
	assert.Equal(t, "-|-", hook, "no item: the hook reads neither variable")

	exit, _ = runMarkerWorker(t, automationBaseCfg(), markerOutput+"\n<!-- itervox:needs-input -->\nWhich database?")
	assert.Equal(t, TerminalInputRequired, exit.TerminalReason, "the needs-input sentinel still pauses")
}

// markerExit is the exit of a successful run of ENG-1 on testPRURL at head
// carrying the needs-person items.
func markerExit(runID, head string, items ...agent.NeedsPersonMarker) OrchestratorEvent {
	return OrchestratorEvent{Type: EventWorkerExited, IssueID: "id1", RunID: runID, RunEntry: &RunEntry{
		Issue: automationIssue("In Review"), TerminalReason: TerminalSucceeded, HeadPRURL: testPRURL, HeadSHA: head,
		NeedsPerson: items,
	}}
}

func shownNeedsPerson(state State) []NeedsPersonItem {
	var out []NeedsPersonItem
	for _, it := range state.NeedsPerson {
		if !it.Hidden() {
			out = append(out, it)
		}
	}
	return out
}

// TestRunOutputMarkerRaisesOneItem (#387): the exit of a run whose output
// had the marker adds one Needs you item — the issue, the run, the kind
// and the text, keyed to the PR head the worker measured — and a
// needs_person feed event naming whom the kind is for; the issue stays
// eligible to run and nothing waits for input. A second run raising the
// same item at the same head adds nothing; a new head clears the old item.
func TestRunOutputMarkerRaisesOneItem(t *testing.T) {
	cfg := automationBaseCfg()
	cfg.NeedsPerson.Kinds = map[string]string{"product": "U0123ABCD"}
	o := newOrchestratorForTest(cfg)
	state := NewState(cfg)
	item := agent.NeedsPersonMarker{Kind: "product", Text: "Keep the old default or change it?"}

	state = o.handleEvent(t.Context(), state, markerExit("run-1", "h1", item))
	shown := shownNeedsPerson(state)
	require.Len(t, shown, 1)
	got := shown[0]
	assert.Equal(t, "ENG-1", got.Identifier)
	assert.Equal(t, "run-1", got.RunID)
	assert.Equal(t, "product", got.Kind)
	assert.Equal(t, item.Text, got.Text)
	assert.Equal(t, testPRURL, got.PRURL)
	assert.Equal(t, "h1", got.HeadSHA)
	assert.Equal(t, needsPersonSourceRunOutput, got.Source)
	assert.Equal(t, needsPersonKey("ENG-1", "product", item.Text, "h1"), got.Key)
	feed := feedOfKind(state, FeedNeedsPerson)
	require.Len(t, feed, 1)
	assert.Equal(t, FeedPayload{Kind: "product", PRURL: testPRURL, RunID: "run-1", Mention: "U0123ABCD"}, feed[0].Payload,
		"never the item's text")

	assert.Empty(t, state.InputRequiredIssues, "a needs-person item is not an input request")
	assert.NotContains(t, state.PausedIdentifiers, "ENG-1")
	assert.Equal(t, "", ineligibleReasonForAutomation(automationIssue("In Review"), state, cfg), "the next trigger still dispatches")
	assert.Equal(t, "", IneligibleReason(automationIssue("Todo"), state, cfg), "so does its normal dispatch")

	// A later run raising the same item at the same head adds nothing.
	state = o.handleEvent(t.Context(), state, markerExit("run-2", "h1", item))
	assert.Len(t, shownNeedsPerson(state), 1)
	assert.Equal(t, "run-1", shownNeedsPerson(state)[0].RunID, "the first raise is kept")
	assert.Len(t, feedOfKind(state, FeedNeedsPerson), 1, "and no second feed event")

	// A run on a new head with no item clears the item about the old head.
	state = o.handleEvent(t.Context(), state, markerExit("run-3", "h2"))
	assert.Empty(t, state.NeedsPerson, "the new head replaced the one the item names")

	// An item with no pull request is keyed without a head.
	noPR := markerExit("run-4", "h9", item)
	noPR.RunEntry.HeadPRURL = ""
	state = o.handleEvent(t.Context(), state, noPR)
	require.Len(t, shownNeedsPerson(state), 1)
	assert.Empty(t, shownNeedsPerson(state)[0].HeadSHA)
	assert.Empty(t, shownNeedsPerson(state)[0].PRURL)
}

// TestRunOutputItemsClearedByAPush (#387): a pr_synchronized event naming a
// new head of the managed pull request clears the run-output items keyed
// to its old head, and only those (a PR lane's round cap item is the
// lane's to clear).
func TestRunOutputItemsClearedByAPush(t *testing.T) {
	cfg := automationBaseCfg()
	o := newOrchestratorForTest(cfg)
	state := NewState(cfg)
	issue := automationIssue("In Review")
	managePR(&state, issue, time.Now().Add(-time.Hour), "h1")
	state = o.handleEvent(t.Context(), state, markerExit("run-1", "h1", agent.NeedsPersonMarker{Kind: "owner", Text: "Who signs off?"}))
	require.True(t, o.raiseNeedsPerson(&state, capItem("ENG-1", "ci", "h1", time.Now())))
	require.Len(t, state.NeedsPerson, 2)

	push := AutomationDispatch{AutomationID: "sync", Trigger: AutomationTriggerContext{Type: config.AutomationTriggerPRSynchronized, PRURL: testPRURL, HeadSHA: "h1"}}
	o.claimPREventDedup(&state, issue, push, time.Now())
	assert.Len(t, state.NeedsPerson, 2, "the same head replaces nothing")
	push.Trigger.HeadSHA = "h2"
	o.claimPREventDedup(&state, issue, push, time.Now())
	require.Len(t, state.NeedsPerson, 1)
	for _, it := range state.NeedsPerson {
		assert.Equal(t, needsPersonSourcePRLaneCap, it.Source)
	}
}

// TestAnswerNeedsPerson (#387): answering an item hides it and posts the
// answer on the issue under the item's text as an itervox comment (never
// read as a reply to a question); an empty or too-long answer, an unknown
// item, another issue's and an answered one are refused. An answered item
// still dedupes, and both an answered and a dismissed item stay hidden
// across a daemon restart.
func TestAnswerNeedsPerson(t *testing.T) {
	cfg := automationBaseCfg()
	issue := automationIssue("In Review")
	mt := tracker.NewMemoryTracker([]domain.Issue{issue}, cfg.Tracker.ActiveStates, cfg.Tracker.TerminalStates)
	o := New(cfg, mt, &markerRunner{}, nil)
	path := filepath.Join(t.TempDir(), "needs_person.json")
	o.SetNeedsPersonFile(path)
	state := NewState(cfg)
	answered := agent.NeedsPersonMarker{Kind: "product", Text: "Keep the old default\nor change it?"}
	dismissed := agent.NeedsPersonMarker{Kind: "owner", Text: "Who signs off?"}
	state = o.handleEvent(t.Context(), state, markerExit("run-1", "h1", answered, dismissed))
	key := needsPersonKey("ENG-1", "product", answered.Text, "h1")
	other := needsPersonKey("ENG-1", "owner", dismissed.Text, "h1")
	require.Contains(t, state.NeedsPerson, key)
	o.storeSnap(state)

	assert.ErrorIs(t, o.AnswerNeedsPerson("ENG-1", key, "  "), ErrNeedsPersonAnswer)
	assert.ErrorIs(t, o.AnswerNeedsPerson("ENG-1", key, strings.Repeat("x", needsPersonAnswerMaxBytes+1)), ErrNeedsPersonAnswer)
	assert.ErrorIs(t, o.AnswerNeedsPerson("ENG-1", "nope", "yes"), ErrNeedsPersonNotFound)
	assert.ErrorIs(t, o.AnswerNeedsPerson("ENG-2", key, "yes"), ErrNeedsPersonNotFound, "another issue's item")
	require.NoError(t, o.AnswerNeedsPerson("eng-1", key, " Keep it. "))
	ev := <-o.events
	require.Equal(t, EventAnswerNeedsPerson, ev.Type)
	state = o.handleEvent(t.Context(), state, ev)
	o.commentWg.Wait()
	require.Contains(t, state.NeedsPerson, key, "an answered item stays, hidden")
	assert.True(t, state.NeedsPerson[key].Hidden())
	assert.False(t, state.NeedsPerson[key].AnsweredAt.IsZero())

	detail, err := mt.FetchIssueDetail(t.Context(), issue.ID)
	require.NoError(t, err)
	require.Len(t, detail.Comments, 1, "the answer is posted on the issue")
	body := detail.Comments[0].Body
	assert.True(t, tracker.IsManagedComment(detail.Comments[0]), "an itervox comment, never a reply to a question")
	assert.Contains(t, body, "(product)")
	assert.Contains(t, body, "> Keep the old default\n> or change it?\n")
	assert.Contains(t, body, "\n\nKeep it.")

	o.storeSnap(state)
	assert.ErrorIs(t, o.AnswerNeedsPerson("ENG-1", key, "again"), ErrNeedsPersonNotFound, "answered already")
	assert.ErrorIs(t, o.DismissNeedsPerson("ENG-1", key), ErrNeedsPersonNotFound, "an answered item is not dismissed")
	require.NoError(t, o.DismissNeedsPerson("ENG-1", other))
	state = o.handleEvent(t.Context(), state, <-o.events)
	assert.Empty(t, shownNeedsPerson(state))

	// A later run raising the answered item again adds nothing.
	feed := len(feedOfKind(state, FeedNeedsPerson))
	state = o.handleEvent(t.Context(), state, markerExit("run-2", "h1", answered))
	assert.Empty(t, shownNeedsPerson(state))
	assert.Len(t, feedOfKind(state, FeedNeedsPerson), feed)

	// A restart: both stay hidden, and still dedupe.
	o.storeSnap(state)
	o.flushPersistence()
	o2 := newOrchestratorForTest(cfg)
	o2.SetNeedsPersonFile(path)
	loaded := o2.loadNeedsPersonFromDisk(NewState(cfg))
	require.Len(t, loaded.NeedsPerson, 2)
	assert.Empty(t, shownNeedsPerson(loaded), "answered and dismissed survive the restart")
	assert.False(t, loaded.NeedsPerson[key].AnsweredAt.IsZero())
	assert.False(t, loaded.NeedsPerson[other].DismissedAt.IsZero())
	assert.False(t, o2.raiseNeedsPerson(&loaded, NeedsPersonItem{Identifier: "ENG-1", Kind: "product", Text: answered.Text,
		HeadSHA: "h1", PRURL: testPRURL, Source: needsPersonSourceRunOutput}))
}

// feedOfKind is the state's feed events of kind.
func feedOfKind(state State, kind string) []FeedEvent {
	var out []FeedEvent
	for _, ev := range state.Feed {
		if ev.Kind == kind {
			out = append(out, ev)
		}
	}
	return out
}

// TestParseRunNeedsPersonRedactsAndBounds (#387): an item's text has its
// secrets redacted (also what the after_run hook reads) and stays within
// agent.NeedsPersonTextMaxRunes after redaction; the final output is the
// result text, else the last assistant text.
func TestParseRunNeedsPersonRedactsAndBounds(t *testing.T) {
	o := newOrchestratorForTest(automationBaseCfg())
	token := "ghp_" + "aB3dE5fG7hJ9kL1mN3pQ5rS7tU9vW1xY3zA5"
	got := o.parseRunNeedsPerson(agent.TurnResult{ResultText: "<!-- itervox:needs-person kind=\"owner\" -->\nRotate " + token + " before merging?"})
	require.Len(t, got, 1)
	assert.NotContains(t, got[0].Text, token)
	assert.Contains(t, got[0].Text, "Rotate ")

	got = o.parseRunNeedsPerson(agent.TurnResult{LastText: "<!-- itervox:needs-person -->\nfrom the last text"})
	assert.Equal(t, []agent.NeedsPersonMarker{{Kind: "other", Text: "from the last text"}}, got)

	long := "<!-- itervox:needs-person -->\n" + strings.Repeat(token+" ", 60)
	got = o.parseRunNeedsPerson(agent.TurnResult{ResultText: long})
	require.Len(t, got, 1)
	assert.LessOrEqual(t, len([]rune(got[0].Text)), agent.NeedsPersonTextMaxRunes)
}

// TestRunNeedsPersonAcrossTurns (#387): the items a run's turns raise
// accumulate on its handle in order, without repeats and at most
// agent.NeedsPersonMaxMarkers; a context without a run records nothing.
func TestRunNeedsPersonAcrossTurns(t *testing.T) {
	ctx := context.WithValue(t.Context(), runHandleKey{}, &runHandle{id: "run-acc"})
	item := func(i int) agent.NeedsPersonMarker {
		return agent.NeedsPersonMarker{Kind: "product", Text: "item " + strings.Repeat("x", i)}
	}
	addRunNeedsPerson(ctx, []agent.NeedsPersonMarker{item(1), item(2)})
	addRunNeedsPerson(ctx, []agent.NeedsPersonMarker{item(2), item(3)})
	assert.Equal(t, []agent.NeedsPersonMarker{item(1), item(2), item(3)}, runNeedsPersonFrom(ctx), "in order, no repeats")
	for i := 4; i < 10; i++ {
		addRunNeedsPerson(ctx, []agent.NeedsPersonMarker{item(i)})
	}
	assert.Len(t, runNeedsPersonFrom(ctx), agent.NeedsPersonMaxMarkers)

	addRunNeedsPerson(t.Context(), []agent.NeedsPersonMarker{item(1)})
	assert.Nil(t, runNeedsPersonFrom(t.Context()))
}
