package orchestrator

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/config"
)

func capItem(identifier, kind, head string, at time.Time) NeedsPersonItem {
	return prLaneCapItem(PRLane{Lane: "pr-fix", PRURL: testPRURL, IssueID: "id1", Identifier: identifier}, kind, head, at)
}

// TestNeedsPersonItemsDedupeAndFeed (#389): raising the same item again
// adds nothing and emits no second needs_person feed event; another head is
// another item. The feed event names the kind and pull request, never more
// text than the daemon's sentence. The issue stays eligible to run, and
// nothing enters the input-required queue (needs-input is unchanged).
func TestNeedsPersonItemsDedupeAndFeed(t *testing.T) {
	cfg := automationBaseCfg()
	o := newOrchestratorForTest(cfg)
	state := NewState(cfg)
	now := time.Now()

	assert.True(t, o.raiseNeedsPerson(&state, capItem("ENG-1", "CI", "abcdef0123456789", now)))
	assert.False(t, o.raiseNeedsPerson(&state, capItem("ENG-1", "ci", "abcdef0123456789", now.Add(time.Minute))), "the same item again")
	require.Len(t, state.NeedsPerson, 1)
	require.Len(t, state.Feed, 1)
	ev := state.Feed[0]
	assert.Equal(t, FeedNeedsPerson, ev.Kind)
	assert.Equal(t, "ENG-1", ev.Identifier)
	assert.Equal(t, FeedPayload{Kind: "ci", PRURL: testPRURL}, ev.Payload)
	for _, it := range state.NeedsPerson {
		assert.Equal(t, "PR "+testPRURL+" reached its round cap for ci at abcdef01: a person needs to look.", it.Text)
		assert.Equal(t, now, it.RaisedAt, "the first raise is kept")
	}

	assert.True(t, o.raiseNeedsPerson(&state, capItem("ENG-1", "ci", "fedcba", now)), "another head, another item")
	assert.True(t, o.raiseNeedsPerson(&state, capItem("ENG-1", "review", "fedcba", now)), "another kind, another item")
	assert.Len(t, state.NeedsPerson, 3)
	assert.Len(t, state.Feed, 3)

	assert.Empty(t, state.InputRequiredIssues, "a needs-person item is not an input request")
	assert.Equal(t, "", ineligibleReasonForAutomation(automationIssue("In Review"), state, cfg), "the issue stays eligible")
	assert.Equal(t, "", IneligibleReason(automationIssue("Todo"), state, cfg), "for its normal dispatch too")

	// A new head clears the items raised for the pull request's other heads.
	o.clearNeedsPersonForPR(&state, testPRURL, "fedcba")
	require.Len(t, state.NeedsPerson, 2)
	for _, it := range state.NeedsPerson {
		assert.Equal(t, "fedcba", it.HeadSHA)
	}
}

// TestNeedsPersonItemsAreBounded (#389): past maxNeedsPersonItems the
// oldest item goes.
func TestNeedsPersonItemsAreBounded(t *testing.T) {
	o := newOrchestratorForTest(automationBaseCfg())
	state := NewState(o.cfg)
	start := time.Now()
	for i := range maxNeedsPersonItems + 5 {
		o.raiseNeedsPerson(&state, capItem("ENG-1", "ci", "head"+time.Duration(i).String(), start.Add(time.Duration(i)*time.Second)))
	}
	assert.Len(t, state.NeedsPerson, maxNeedsPersonItems)
	for _, it := range state.NeedsPerson {
		assert.False(t, it.RaisedAt.Before(start.Add(5*time.Second)), "the five oldest went")
	}
}

// TestNeedsPersonDismiss (#389): DismissNeedsPerson finds the item in the
// published snapshot and hands the dismissal to the event loop, which hides
// it; an unknown key, another issue's or a dismissed one is not found. The
// same item raised again on that head stays dismissed and feeds nothing; a
// new head clears it.
func TestNeedsPersonDismiss(t *testing.T) {
	o := newOrchestratorForTest(automationBaseCfg())
	state := NewState(o.cfg)
	item := capItem("ENG-1", "ci", "h3", time.Now())
	require.True(t, o.raiseNeedsPerson(&state, item))
	key := needsPersonKey(item.Identifier, item.Kind, item.Text, item.HeadSHA)
	o.storeSnap(state)

	assert.ErrorIs(t, o.DismissNeedsPerson("ENG-1", "nope"), ErrNeedsPersonNotFound)
	assert.ErrorIs(t, o.DismissNeedsPerson("ENG-2", key), ErrNeedsPersonNotFound, "another issue's item")
	require.NoError(t, o.DismissNeedsPerson("eng-1", key), "the identifier matches without case")
	ev := <-o.events
	require.Equal(t, EventDismissNeedsPerson, ev.Type)
	state = o.handleEvent(context.Background(), state, ev)
	require.Contains(t, state.NeedsPerson, key, "a dismissed item stays, hidden")
	assert.False(t, state.NeedsPerson[key].DismissedAt.IsZero())
	o.storeSnap(state)
	assert.ErrorIs(t, o.DismissNeedsPerson("ENG-1", key), ErrNeedsPersonNotFound, "dismissed already")

	// The same item raised again (the capped kind fired again on that head)
	// adds nothing: no new item, no feed event, still dismissed.
	feed := len(state.Feed)
	assert.False(t, o.raiseNeedsPerson(&state, capItem("ENG-1", "ci", "h3", time.Now())))
	assert.Len(t, state.Feed, feed)
	assert.False(t, state.NeedsPerson[key].DismissedAt.IsZero())

	// A new head clears it; the cap on the new head is a new item.
	o.clearNeedsPersonForPR(&state, item.PRURL, "h4")
	assert.Empty(t, state.NeedsPerson)
	assert.True(t, o.raiseNeedsPerson(&state, capItem("ENG-1", "ci", "h4", time.Now())))
	assert.Len(t, state.Feed, feed+1)
}

// TestNeedsPersonBoundDropsDismissedFirst (#389): past the bound, a
// dismissed item goes before an older one a person has not seen to.
func TestNeedsPersonBoundDropsDismissedFirst(t *testing.T) {
	o := newOrchestratorForTest(automationBaseCfg())
	state := NewState(o.cfg)
	base := time.Now().Add(-time.Hour)
	for i := range maxNeedsPersonItems {
		require.True(t, o.raiseNeedsPerson(&state, capItem("ENG-1", "ci", fmt.Sprintf("h%03d", i), base.Add(time.Duration(i)*time.Second))))
	}
	newest := needsPersonKey("ENG-1", "ci", capItem("ENG-1", "ci", "h199", base).Text, "h199")
	applyDismissNeedsPerson(&state, OrchestratorEvent{Identifier: "ENG-1", Message: newest}, time.Now())
	require.True(t, o.raiseNeedsPerson(&state, capItem("ENG-1", "ci", "h200", time.Now())))
	assert.Len(t, state.NeedsPerson, maxNeedsPersonItems)
	assert.NotContains(t, state.NeedsPerson, newest, "the dismissed item went first")
	oldest := needsPersonKey("ENG-1", "ci", capItem("ENG-1", "ci", "h000", base).Text, "h000")
	assert.Contains(t, state.NeedsPerson, oldest, "the oldest item a person has not dismissed stays")
}

// TestNeedsPersonItemsPersist (#389): needs_person.json round-trips through
// the ledger writer; an item's key is recomputed from its content at load,
// so an edited key cannot alias another item.
func TestNeedsPersonItemsPersist(t *testing.T) {
	path := filepath.Join(t.TempDir(), "needs_person.json")
	o := newOrchestratorForTest(automationBaseCfg())
	o.SetNeedsPersonFile(path)
	state := NewState(o.cfg)
	require.True(t, o.raiseNeedsPerson(&state, capItem("ENG-1", "ci", "h3", time.Now())))
	state.NeedsPerson["edited"] = NeedsPersonItem{Key: "edited", Identifier: "ENG-1", Kind: "review", Text: "x", HeadSHA: "h3"}
	state.NeedsPerson["empty"] = NeedsPersonItem{Key: "empty"}
	o.storeSnap(state)
	o.flushPersistence()

	o2 := newOrchestratorForTest(automationBaseCfg())
	o2.SetNeedsPersonFile(path)
	loaded := o2.loadNeedsPersonFromDisk(NewState(o2.cfg))
	require.Len(t, loaded.NeedsPerson, 2, "an item with no issue or kind is dropped")
	assert.NotContains(t, loaded.NeedsPerson, "edited")
	for key, it := range loaded.NeedsPerson {
		assert.Equal(t, needsPersonKey(it.Identifier, it.Kind, it.Text, it.HeadSHA), key)
		assert.Equal(t, key, it.Key)
		assert.Equal(t, "h3", it.HeadSHA)
	}
}

// TestNeedsPersonKindLabel (#389): a check name is made safe for the
// daemon's sentence: lower case, no control characters, bounded.
func TestNeedsPersonKindLabel(t *testing.T) {
	assert.Equal(t, "ci / build[31m", needsPersonKindLabel(" CI / Build\x1b[31m\x07\n"))
	assert.Len(t, []rune(needsPersonKindLabel(strings.Repeat("é", 200))), needsPersonKindMaxRunes)
	assert.Equal(t, config.AutomationTriggerCron, needsPersonKindLabel("cron"))
}
