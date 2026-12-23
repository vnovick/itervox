package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/agent"
	"github.com/vnovick/itervox/internal/config"
	"github.com/vnovick/itervox/internal/domain"
	"github.com/vnovick/itervox/internal/outbox"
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
	assert.False(t, state.NeedsPerson[key].Hidden(), "not hidden until the direct sink's post succeeded")
	posted := <-o.events // the direct sink posts off the loop and reports back
	require.Equal(t, EventNeedsPersonAnswerPosted, posted.Type)
	require.NoError(t, posted.Error)
	state = o.handleEvent(t.Context(), state, posted)
	o.needsPersonPostsWg.Wait()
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

	// 60 tokens (2400 runes) redact to far less than the bound; the filler
	// after them keeps the redacted text over it, so the cut runs after
	// redaction: the text is exactly the bound, ends with "…" and keeps
	// every redaction.
	long := "<!-- itervox:needs-person -->\n" + strings.Repeat(token+" ", 60) + strings.Repeat("z", agent.NeedsPersonTextMaxRunes)
	got = o.parseRunNeedsPerson(agent.TurnResult{ResultText: long})
	require.Len(t, got, 1)
	assert.Equal(t, agent.NeedsPersonTextMaxRunes, len([]rune(got[0].Text)), "cut at the bound after redaction")
	assert.True(t, strings.HasSuffix(got[0].Text, "…"))
	assert.NotContains(t, got[0].Text, "ghp_")
	assert.Contains(t, got[0].Text, "z", "the filler past the redacted tokens is kept up to the bound")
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

// failingCommentSink is a direct (not outbox) write sink whose comments
// fail with err while it is set.
type failingCommentSink struct {
	WriteSink
	mu  sync.Mutex
	err error
}

func (s *failingCommentSink) CreateKeyedComment(ctx context.Context, issueID, identifier, key, body string) error {
	s.mu.Lock()
	err := s.err
	s.mu.Unlock()
	if err != nil {
		return err
	}
	return s.WriteSink.CreateKeyedComment(ctx, issueID, identifier, key, body)
}

// answerHarness raises one run-output item on ENG-1 and publishes it.
func answerHarness(t *testing.T) (*Orchestrator, *tracker.MemoryTracker, State, string) {
	t.Helper()
	cfg := automationBaseCfg()
	issue := automationIssue("In Review")
	mt := tracker.NewMemoryTracker([]domain.Issue{issue}, cfg.Tracker.ActiveStates, cfg.Tracker.TerminalStates)
	o := New(cfg, mt, &markerRunner{}, nil)
	o.SetNeedsPersonFile(filepath.Join(t.TempDir(), "needs_person.json"))
	state := o.handleEvent(t.Context(), NewState(cfg), markerExit("run-1", "h1", agent.NeedsPersonMarker{Kind: "product", Text: "Which name?"}))
	key := needsPersonKey("ENG-1", "product", "Which name?", "h1")
	require.Contains(t, state.NeedsPerson, key)
	o.storeSnap(state)
	return o, mt, state, key
}

// TestFailedAnswerPostKeepsTheItemAndTheAnswer (#387): the item is hidden
// only once the answer was posted. With the direct sink a failed post
// (reported back as EventNeedsPersonAnswerPosted) leaves the item shown
// with the error and the answer kept, and it can be answered again — which
// then hides it; while a post is in flight the item cannot be answered
// twice. A post still in flight at a restart is reloaded as failed, its
// answer kept.
func TestFailedAnswerPostKeepsTheItemAndTheAnswer(t *testing.T) {
	o, mt, state, key := answerHarness(t)
	sink := &failingCommentSink{WriteSink: NewDirectWriteSink(mt), err: errors.New("tracker down")}
	o.SetWriteSink(sink)

	require.NoError(t, o.AnswerNeedsPerson("ENG-1", key, "Call it Orbit."))
	state = o.handleEvent(t.Context(), state, <-o.events)
	assert.True(t, state.NeedsPerson[key].AnswerPending, "the post is in flight")
	assert.False(t, state.NeedsPerson[key].Hidden(), "not hidden before the post succeeded")
	o.storeSnap(state)
	assert.ErrorIs(t, o.AnswerNeedsPerson("ENG-1", key, "again"), ErrNeedsPersonAnswerPending)

	posted := <-o.events
	require.Equal(t, EventNeedsPersonAnswerPosted, posted.Type)
	state = o.handleEvent(t.Context(), state, posted)
	item := state.NeedsPerson[key]
	assert.False(t, item.Hidden(), "a failed post leaves the item shown")
	assert.False(t, item.AnswerPending)
	assert.Equal(t, "Call it Orbit.", item.Answer, "the answer is kept")
	assert.Contains(t, item.AnswerError, "tracker down")
	o.storeSnap(state)

	// A restart while it failed: still shown, answer kept.
	o.flushPersistence()
	o2 := newOrchestratorForTest(automationBaseCfg())
	o2.SetNeedsPersonFile(o.needsPersonFile)
	reloaded := o2.loadNeedsPersonFromDisk(NewState(o2.cfg))
	assert.Equal(t, "Call it Orbit.", reloaded.NeedsPerson[key].Answer)
	assert.False(t, reloaded.NeedsPerson[key].Hidden())

	// Answered again once the tracker is back: posted, hidden, answer dropped.
	sink.mu.Lock()
	sink.err = nil
	sink.mu.Unlock()
	require.NoError(t, o.AnswerNeedsPerson("ENG-1", key, "Call it Orbit."))
	state = o.handleEvent(t.Context(), state, <-o.events)
	state = o.handleEvent(t.Context(), state, <-o.events)
	o.needsPersonPostsWg.Wait()
	item = state.NeedsPerson[key]
	assert.True(t, item.Hidden())
	assert.Empty(t, item.Answer)
	assert.Empty(t, item.AnswerError)
	detail, err := mt.FetchIssueDetail(t.Context(), "id1")
	require.NoError(t, err)
	require.Len(t, detail.Comments, 1)
	assert.Contains(t, detail.Comments[0].Body, "Call it Orbit.")

	// A post in flight when the daemon stopped is reloaded as failed.
	pending := NeedsPersonItem{Identifier: "ENG-1", IssueID: "id1", Kind: "owner", Text: "Who?", Answer: "Me.", AnswerPending: true,
		Source: needsPersonSourceRunOutput}
	pending.Key = needsPersonKey(pending.Identifier, pending.Kind, pending.Text, "")
	state.NeedsPerson[pending.Key] = pending
	o.storeSnap(state)
	o.flushPersistence()
	reloaded = o2.loadNeedsPersonFromDisk(NewState(o2.cfg))
	got := reloaded.NeedsPerson[pending.Key]
	assert.False(t, got.AnswerPending)
	assert.Equal(t, "Me.", got.Answer)
	assert.Contains(t, got.AnswerError, "send it again")
}

// TestFailedAnswerEnqueueKeepsTheItem (#387): with the outbox sink, an
// answer the outbox could not take leaves the item shown with the error and
// the answer kept; one it took hides the item at once.
func TestFailedAnswerEnqueueKeepsTheItem(t *testing.T) {
	o, _, state, key := answerHarness(t)
	dir := filepath.Join(t.TempDir(), "outbox")
	require.NoError(t, os.MkdirAll(dir, 0o755))
	ob, err := outbox.New(filepath.Join(dir, "outbox.json"))
	require.NoError(t, err)
	o.SetWriteSink(NewOutboxWriteSink(ob))
	require.NoError(t, os.RemoveAll(dir)) // the outbox can no longer persist an entry

	require.NoError(t, o.AnswerNeedsPerson("ENG-1", key, "Call it Orbit."))
	state = o.handleEvent(t.Context(), state, <-o.events)
	item := state.NeedsPerson[key]
	assert.False(t, item.Hidden(), "a failed enqueue leaves the item shown")
	assert.False(t, item.AnswerPending)
	assert.Equal(t, "Call it Orbit.", item.Answer)
	assert.NotEmpty(t, item.AnswerError)
	o.storeSnap(state)

	require.NoError(t, os.MkdirAll(dir, 0o755))
	require.NoError(t, o.AnswerNeedsPerson("ENG-1", key, "Call it Orbit."))
	state = o.handleEvent(t.Context(), state, <-o.events)
	assert.True(t, state.NeedsPerson[key].Hidden(), "an enqueued answer hides the item")
	assert.Empty(t, state.NeedsPerson[key].Answer)
}

// TestAnswerWithoutAnIssueIDIsKept (#387): an item that names no tracker
// issue cannot be posted: it stays shown with the error and the answer.
func TestAnswerWithoutAnIssueIDIsKept(t *testing.T) {
	o := newOrchestratorForTest(automationBaseCfg())
	state := NewState(o.cfg)
	item := NeedsPersonItem{Identifier: "ENG-1", Kind: "owner", Text: "Who?", Source: needsPersonSourceRunOutput}
	require.True(t, o.raiseNeedsPerson(&state, item))
	key := needsPersonKey("ENG-1", "owner", "Who?", "")
	o.applyAnswerNeedsPerson(&state, OrchestratorEvent{Identifier: "ENG-1", NeedsPersonKey: key, Message: "Me."}, time.Now())
	got := state.NeedsPerson[key]
	assert.False(t, got.Hidden())
	assert.Equal(t, "Me.", got.Answer)
	assert.Contains(t, got.AnswerError, "no tracker issue")
}

// gatedCommentSink is a direct write sink whose comments wait for release
// (or their context's end) and then fail with err (nil: succeed).
type gatedCommentSink struct {
	WriteSink
	release chan struct{}
	once    sync.Once
	err     error
}

// open releases every comment, once.
func (s *gatedCommentSink) open() { s.once.Do(func() { close(s.release) }) }

func (s *gatedCommentSink) CreateKeyedComment(ctx context.Context, issueID, identifier, key, body string) error {
	select {
	case <-s.release:
	case <-ctx.Done():
		return ctx.Err()
	}
	if s.err != nil {
		return s.err
	}
	return s.WriteSink.CreateKeyedComment(ctx, issueID, identifier, key, body)
}

// answerRun is a real Run on a project with one needs-person item whose
// answer is being posted through a direct sink that waits for release.
type answerRun struct {
	o       *Orchestrator
	sink    *gatedCommentSink
	cancel  context.CancelFunc
	runDone chan struct{}
	key     string
	path    string
	cfg     *config.Config
}

// startAnswerRun starts Run (with grace as its shutdown grace, 0: the
// default), answers the item and waits until the answer is being posted.
// A cleanup stops Run and releases the post, so a failing test leaks
// neither goroutine.
func startAnswerRun(t *testing.T, postErr error, grace time.Duration) *answerRun {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	cfg := automationBaseCfg()
	issue := automationIssue("In Review")
	mt := tracker.NewMemoryTracker([]domain.Issue{issue}, cfg.Tracker.ActiveStates, cfg.Tracker.TerminalStates)
	path := filepath.Join(t.TempDir(), "needs_person.json")
	item := NeedsPersonItem{Identifier: issue.Identifier, IssueID: issue.ID, Kind: "product", Text: "Which name?",
		Source: needsPersonSourceRunOutput, RaisedAt: time.Now()}
	item.Key = needsPersonKey(item.Identifier, item.Kind, item.Text, "")
	data, err := json.Marshal(needsPersonDisk{Version: 1, Items: map[string]NeedsPersonItem{item.Key: item}})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(path, data, 0o600))

	o := New(cfg, mt, &markerRunner{}, nil)
	o.SetNeedsPersonFile(path)
	if grace > 0 {
		o.SetWorkerJoinGrace(grace)
	}
	sink := &gatedCommentSink{WriteSink: NewDirectWriteSink(mt), release: make(chan struct{}), err: postErr}
	o.SetWriteSink(sink)
	ctx, cancel := context.WithCancel(context.Background())
	r := &answerRun{o: o, sink: sink, cancel: cancel, runDone: make(chan struct{}), key: item.Key, path: path, cfg: cfg}
	go func() {
		defer close(r.runDone)
		_ = o.Run(ctx)
	}()
	t.Cleanup(func() {
		r.cancel()
		r.sink.open()
		<-r.runDone
	})
	require.Eventually(t, func() bool { _, ok := o.Snapshot().NeedsPerson[item.Key]; return ok }, 5*time.Second, time.Millisecond)
	require.NoError(t, o.AnswerNeedsPerson(issue.Identifier, item.Key, "Call it Orbit."))
	require.Eventually(t, func() bool { return o.Snapshot().NeedsPerson[item.Key].AnswerPending }, 5*time.Second, time.Millisecond)
	return r
}

// reload waits for Run to return and reads the item from the ledger.
func (r *answerRun) reload() NeedsPersonItem {
	<-r.runDone
	next := newOrchestratorForTest(r.cfg)
	next.SetNeedsPersonFile(r.path)
	return next.loadNeedsPersonFromDisk(NewState(r.cfg)).NeedsPerson[r.key]
}

// waitFlushed waits until Run's final flush is done (loopExited closed).
func (r *answerRun) waitFlushed(t *testing.T) {
	t.Helper()
	require.Eventually(t, func() bool {
		select {
		case <-r.o.loopExitedCh():
			return true
		default:
			return false
		}
	}, 5*time.Second, time.Millisecond, "Run's final flush happened with the post still in flight")
}

// assertSettled checks a reloaded item against its post's outcome: posted,
// it is hidden with nothing kept; failed, it is shown with the post's own
// error and the answer kept. Never still pending.
func assertSettled(t *testing.T, got NeedsPersonItem, postErr error, msg string) {
	t.Helper()
	require.False(t, got.AnswerPending, "%s: the outcome was lost; the item reloads pending", msg)
	if postErr == nil {
		require.True(t, got.Hidden(), "%s: a posted answer reloads hidden (error %q)", msg, got.AnswerError)
		require.Empty(t, got.AnswerError, msg)
		require.Empty(t, got.Answer, msg)
		return
	}
	require.False(t, got.Hidden(), msg)
	require.Equal(t, "Call it Orbit.", got.Answer, "%s: the answer is kept", msg)
	require.Contains(t, got.AnswerError, postErr.Error(), "%s: its own error, not the restart's", msg)
}

// postOutcomes are the post outcomes the shutdown tests cover.
var postOutcomes = []error{nil, errors.New("tracker down")}

// TestNeedsPersonAnswerPostedAfterTheFinalFlush (#387): a post that
// outlives Run's shutdown grace finishes after Run handed the ledger over
// (its final flush is on disk); its goroutine then settles the ledger
// itself: a posted answer reloads hidden, a failed one with its own error
// and the answer kept.
func TestNeedsPersonAnswerPostedAfterTheFinalFlush(t *testing.T) {
	for _, postErr := range postOutcomes {
		r := startAnswerRun(t, postErr, 20*time.Millisecond)
		r.cancel()
		r.waitFlushed(t)
		r.sink.open()
		assertSettled(t, r.reload(), postErr, fmt.Sprintf("post error %v", postErr))
	}
}

// TestNeedsPersonAnswerPostedBetweenHandOverAndFlush (#387): a post that
// finishes after Run handed the ledger over but before its final flush
// waits for that flush, so the loop's last (pending) version never
// overwrites the settled one, posted or failed.
func TestNeedsPersonAnswerPostedBetweenHandOverAndFlush(t *testing.T) {
	for _, postErr := range postOutcomes {
		r := startAnswerRun(t, postErr, 20*time.Millisecond)
		r.o.testHookAfterNeedsPersonHandOver = func() {
			r.sink.open()
			time.Sleep(100 * time.Millisecond) // the post finishes and hands over before the flush
		}
		r.cancel()
		assertSettled(t, r.reload(), postErr, fmt.Sprintf("post error %v", postErr))
	}
}

// TestNeedsPersonOutcomeWithoutANudgeIsSettledOnATick (#387): an outcome in
// the mailbox whose nudge was lost (a full event channel) is settled on the
// loop's next tick.
func TestNeedsPersonOutcomeWithoutANudgeIsSettledOnATick(t *testing.T) {
	r := startAnswerRun(t, nil, 0)
	r.o.needsPersonMu.Lock() // the outcome, as if its nudge was dropped
	r.o.needsPersonOutcomes = append(r.o.needsPersonOutcomes, needsPersonOutcome{key: r.key, answer: "Call it Orbit."})
	r.o.needsPersonMu.Unlock()
	r.o.Refresh()
	require.Eventually(t, func() bool { return r.o.Snapshot().NeedsPerson[r.key].Hidden() }, 5*time.Second, time.Millisecond)
}

// TestNeedsPersonAnswerPostedAtShutdownIsNotReloadedAsFailed (#387): with a
// real Run, an answer whose direct-sink post finishes around Run's cancel is
// settled exactly once, posted or failed, so a posted answer never reloads
// as "not posted, send it again" (a resend would post a second comment) and
// a failed one reloads with its own error and the answer kept. Even
// iterations release the post concurrently with the cancel under the
// default grace (the loop settles it: before the hand-over, in the mailbox
// or in flight); odd ones use a short grace and release it only after the
// final flush (its goroutine settles the ledger on disk).
func TestNeedsPersonAnswerPostedAtShutdownIsNotReloadedAsFailed(t *testing.T) {
	for i := range 200 {
		postErr := postOutcomes[(i/2)%2]
		if i%2 == 0 {
			r := startAnswerRun(t, postErr, 0)
			go r.cancel()
			r.sink.open()
			assertSettled(t, r.reload(), postErr, fmt.Sprintf("iteration %d (concurrent)", i))
			continue
		}
		r := startAnswerRun(t, postErr, 20*time.Millisecond)
		r.cancel()
		r.waitFlushed(t)
		r.sink.open()
		assertSettled(t, r.reload(), postErr, fmt.Sprintf("iteration %d (after the flush)", i))
	}
}

// TestLateNeedsPersonOutcomesAllLand (#387): outcomes that arrive after Run
// handed the ledger over are written by their goroutines, and concurrent
// read-modify-writes never overwrite each other: every one lands.
func TestLateNeedsPersonOutcomesAllLand(t *testing.T) {
	for i := range 50 {
		o := newOrchestratorForTest(automationBaseCfg())
		o.SetNeedsPersonFile(filepath.Join(t.TempDir(), "needs_person.json"))
		state := NewState(o.cfg)
		const n = 8
		keys := make([]string, n)
		for j := range n {
			it := NeedsPersonItem{Identifier: "ENG-1", IssueID: "id1", Kind: "owner", Text: fmt.Sprintf("Who %d?", j),
				Source: needsPersonSourceRunOutput, Answer: "Me.", AnswerPending: true}
			it.Key = needsPersonKey(it.Identifier, it.Kind, it.Text, "")
			keys[j] = it.Key
			state.NeedsPerson[it.Key] = it
		}
		o.storeSnap(state)
		o.stopPersistence()
		o.needsPersonLoopGone = true // Run handed the ledger over
		var wg sync.WaitGroup
		for _, key := range keys {
			wg.Go(func() { o.handOverNeedsPersonOutcome(needsPersonOutcome{key: key, answer: "Me."}) })
		}
		wg.Wait()
		reloaded := newOrchestratorForTest(automationBaseCfg())
		reloaded.SetNeedsPersonFile(o.needsPersonFile)
		got := reloaded.loadNeedsPersonFromDisk(NewState(reloaded.cfg)).NeedsPerson
		for _, key := range keys {
			require.True(t, got[key].Hidden(), "iteration %d: an outcome was overwritten", i)
		}
	}
}

// TestNeedsPersonAnswerGuards (#387): while an answer is being posted the
// event loop ignores a second answer for the item, and an outcome for an
// older answer than the one the item keeps changes nothing. An item
// dismissed while its answer was being posted (Dismiss stays offered) keeps
// no pending answer, whatever the outcome; an item a new head cleared
// meanwhile takes the outcome without harm.
func TestNeedsPersonAnswerGuards(t *testing.T) {
	o, mt, state, key := answerHarness(t)
	sink := &gatedCommentSink{WriteSink: NewDirectWriteSink(mt), release: make(chan struct{}), err: errors.New("down")}
	o.SetWriteSink(sink)
	defer func() { sink.open(); o.needsPersonPostsWg.Wait() }()

	answer := func(msg string) OrchestratorEvent {
		return OrchestratorEvent{Type: EventAnswerNeedsPerson, Identifier: "ENG-1", NeedsPersonKey: key, Message: msg}
	}
	state = o.handleEvent(t.Context(), state, answer("first"))
	require.True(t, state.NeedsPerson[key].AnswerPending)
	state = o.handleEvent(t.Context(), state, answer("second"))
	assert.Equal(t, "first", state.NeedsPerson[key].Answer, "the loop ignores a second answer while one is posted")

	state = o.handleEvent(t.Context(), state, OrchestratorEvent{Type: EventNeedsPersonAnswerPosted, Identifier: "ENG-1",
		NeedsPersonKey: key, Message: "an older answer"})
	assert.True(t, state.NeedsPerson[key].AnswerPending, "an outcome for an older answer changes nothing")
	assert.True(t, state.NeedsPerson[key].AnsweredAt.IsZero())

	// Dismissed while posting: Dismiss is allowed, and the outcome only
	// drops the pending answer.
	o.storeSnap(state)
	require.NoError(t, o.DismissNeedsPerson("ENG-1", key))
	state = o.handleEvent(t.Context(), state, <-o.events)
	for _, postErr := range []error{errors.New("down"), nil} {
		it := state.NeedsPerson[key]
		it.AnswerPending, it.Answer = true, "first"
		state.NeedsPerson[key] = it
		state = o.handleEvent(t.Context(), state, OrchestratorEvent{Type: EventNeedsPersonAnswerPosted, Identifier: "ENG-1",
			NeedsPersonKey: key, Message: "first", Error: postErr})
		got := state.NeedsPerson[key]
		assert.True(t, got.Hidden())
		assert.False(t, got.AnswerPending)
		assert.Empty(t, got.Answer)
		assert.Empty(t, got.AnswerError)
		assert.True(t, got.AnsweredAt.IsZero(), "dismissed, not answered")
	}

	// Cleared meanwhile (a new head): the outcome finds nothing.
	delete(state.NeedsPerson, key)
	assert.NotPanics(t, func() {
		state = o.handleEvent(t.Context(), state, OrchestratorEvent{Type: EventNeedsPersonAnswerPosted, Identifier: "ENG-1",
			NeedsPersonKey: key, Message: "first"})
	})
	assert.NotContains(t, state.NeedsPerson, key)
}

// TestDismissedPendingAnswerReloadsWithoutIt (#387): an item dismissed while
// its answer was being posted, persisted pending, reloads without the
// answer or an error (nothing to send again on a hidden item).
func TestDismissedPendingAnswerReloadsWithoutIt(t *testing.T) {
	path := filepath.Join(t.TempDir(), "needs_person.json")
	require.NoError(t, os.WriteFile(path, []byte(`{"version": 1, "items": {"x": {"identifier": "ENG-1", "kind": "owner",
  "text": "Who?", "source": "run_output", "dismissed_at": "2026-10-22T09:00:00Z", "answer": "Me.", "answer_pending": true}}}`), 0o600))
	o := newOrchestratorForTest(automationBaseCfg())
	o.SetNeedsPersonFile(path)
	loaded := o.loadNeedsPersonFromDisk(NewState(o.cfg))
	require.Len(t, loaded.NeedsPerson, 1)
	for _, it := range loaded.NeedsPerson {
		assert.True(t, it.Hidden())
		assert.False(t, it.AnswerPending)
		assert.Empty(t, it.Answer)
		assert.Empty(t, it.AnswerError)
	}
}
