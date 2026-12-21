package main

import (
	"encoding/json"
	"errors"
	"flag"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/agent/agenttest"
	"github.com/vnovick/itervox/internal/config"
	"github.com/vnovick/itervox/internal/hub/slack"
	"github.com/vnovick/itervox/internal/orchestrator"
	"github.com/vnovick/itervox/internal/server"
	"github.com/vnovick/itervox/internal/tracker"
)

// TestSuggestInputActionBody: `itervox action suggest-input` takes the
// draft from --text or --text-file and repeatable --source values, with
// the daemon's bounds.
func TestSuggestInputActionBody(t *testing.T) {
	body, err := suggestInputActionBody([]string{"--text", " Round half-up. ", "--source", "DEMO-9", "--source", "https://example.com/pr/4"}, io.Discard)
	require.NoError(t, err)
	assert.Equal(t, map[string]any{"text": "Round half-up.", "sources": []string{"DEMO-9", "https://example.com/pr/4"}}, body)

	f := filepath.Join(t.TempDir(), "draft.md")
	require.NoError(t, os.WriteFile(f, []byte("Line one\nLine two\n"), 0o600))
	body, err = suggestInputActionBody([]string{"--text-file", f}, io.Discard)
	require.NoError(t, err)
	assert.Equal(t, map[string]any{"text": "Line one\nLine two"}, body, "no sources key when none are given")

	for name, args := range map[string][]string{
		"no text":      {},
		"blank text":   {"--text", "  "},
		"both inputs":  {"--text", "a", "--text-file", f},
		"missing file": {"--text-file", filepath.Join(t.TempDir(), "nope")},
		"too long":     {"--text", strings.Repeat("é", orchestrator.MaxSuggestionRunes+1)},
		"empty source": {"--text", "a", "--source", " "},
	} {
		_, err := suggestInputActionBody(args, io.Discard)
		assert.Error(t, err, name)
	}
	many := []string{"--text", "a"}
	for i := range orchestrator.MaxSuggestionSources + 1 {
		many = append(many, "--source", "DEMO-"+strconv.Itoa(i))
	}
	_, err = suggestInputActionBody(many, io.Discard)
	assert.Error(t, err)

	// The daemon's own check: a source named twice counts once, and a
	// source past its bound is refused before the request.
	named := append(many[:len(many)-1:len(many)-1], "DEMO-0")
	_, err = suggestInputActionBody(named, io.Discard)
	assert.NoError(t, err, "nine --source values, one named twice, are eight sources")
	_, err = suggestInputActionBody([]string{"--text", "a", "--source", strings.Repeat("s", orchestrator.MaxSuggestionSourceRunes+1)}, io.Discard)
	assert.Error(t, err, "a source past its bound")
	_, err = suggestInputActionBody([]string{"-h"}, io.Discard)
	assert.True(t, errors.Is(err, flag.ErrHelp))
}

// TestSlackDraftBoundsMatchSuggestInput: the Slack channel bounds a draft
// with suggest_input's own bounds, in characters, so it offers every draft
// the daemon accepts whole (hub/slack cannot import the orchestrator).
func TestSlackDraftBoundsMatchSuggestInput(t *testing.T) {
	assert.Equal(t, orchestrator.MaxSuggestionRunes, slack.MaxReplyChars)
	assert.Equal(t, orchestrator.MaxSuggestionSources, slack.MaxDraftSources)
	assert.Equal(t, orchestrator.MaxSuggestionSourceRunes, slack.MaxDraftSourceChars)
}

// TestInputRequiredRowCarriesTheDraft: the snapshot's input-required row
// carries the question's draft, as a copy.
func TestInputRequiredRowCarriesTheDraft(t *testing.T) {
	at := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	s := &orchestrator.InputSuggestion{Text: "Round half-up.", Sources: []string{"DEMO-9"}, DraftedBy: "manager", DraftedAt: at}
	rows := sortedInputRequiredRows(map[string]*orchestrator.InputRequiredEntry{
		"ENG-1": {Identifier: "ENG-1", Context: "Round?", QueuedAt: at, Suggestion: s},
		"ENG-2": {Identifier: "ENG-2", Context: "Colour?", QueuedAt: at},
	}, nil, 0, at.Add(time.Minute))
	require.Len(t, rows, 2)
	require.NotNil(t, rows[0].Suggestion)
	assert.Equal(t, server.InputSuggestionView{Text: "Round half-up.", Sources: []string{"DEMO-9"}, DraftedBy: "manager", DraftedAt: at}, *rows[0].Suggestion)
	assert.Nil(t, rows[1].Suggestion)
	rows[0].Suggestion.Sources[0] = "changed"
	assert.Equal(t, "DEMO-9", s.Sources[0])
}

// TestRunContextRowCarriesTheDraft: the run context row (GET
// /api/v1/issues/{identifier}/context, where the hub's Slack channel
// reads run.suggestion) carries the question's draft, as a copy.
func TestRunContextRowCarriesTheDraft(t *testing.T) {
	at := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	s := &orchestrator.InputSuggestion{Text: "Round half-up.", Sources: []string{"DEMO-9"}, DraftedBy: "manager", DraftedAt: at}
	row := runContextRow(orchestrator.RunContextView{PendingInput: "Round?", Suggestion: s})
	require.NotNil(t, row.Suggestion, "the row carries the draft")
	assert.Equal(t, server.InputSuggestionView{Text: "Round half-up.", Sources: []string{"DEMO-9"}, DraftedBy: "manager", DraftedAt: at}, *row.Suggestion)

	raw, err := json.Marshal(row)
	require.NoError(t, err)
	var wire struct {
		Suggestion struct {
			Text      string   `json:"text"`
			Sources   []string `json:"sources"`
			DraftedBy string   `json:"draftedBy"`
		} `json:"suggestion"`
	}
	require.NoError(t, json.Unmarshal(raw, &wire))
	assert.Equal(t, "Round half-up.", wire.Suggestion.Text)
	assert.Equal(t, []string{"DEMO-9"}, wire.Suggestion.Sources)
	assert.Equal(t, "manager", wire.Suggestion.DraftedBy)

	row.Suggestion.Sources[0] = "changed"
	assert.Equal(t, "DEMO-9", s.Sources[0])
	assert.Nil(t, runContextRow(orchestrator.RunContextView{PendingInput: "Colour?"}).Suggestion)
}

// TestSuggestInputAdapterErrors: the adapter turns the orchestrator's
// refusal into server.ErrSuggestionInvalid with its reason, a second draft
// into server.ErrSuggestionExists, and a full event channel into
// server.ErrBusy.
func TestSuggestInputAdapterErrors(t *testing.T) {
	cfg := &config.Config{Tracker: config.TrackerConfig{ActiveStates: []string{"Todo"}, TerminalStates: []string{"Done"}}}
	mt := tracker.NewMemoryTracker(nil, cfg.Tracker.ActiveStates, cfg.Tracker.TerminalStates)
	a := &orchestratorAdapter{orch: orchestrator.New(cfg, mt, &agenttest.FakeRunner{}, nil), cfg: cfg, tr: mt, notify: func() {}}
	err := a.SuggestInput("ENG-1", server.InputSuggestionRequest{Text: "  "})
	require.ErrorIs(t, err, server.ErrSuggestionInvalid)
	assert.Equal(t, "server: invalid drafted answer: the text is empty", err.Error())
	require.NoError(t, a.SuggestInput("ENG-1", server.InputSuggestionRequest{Text: "ok", Profile: "manager"}))
	assert.ErrorIs(t, mapSuggestionErr(orchestrator.ErrSuggestionExists), server.ErrSuggestionExists,
		"a second draft is the server's conflict")
	for {
		if err := a.SuggestInput("ENG-1", server.InputSuggestionRequest{Text: "ok"}); err != nil {
			assert.ErrorIs(t, err, server.ErrBusy, "a full event channel is busy, not invalid")
			break
		}
	}
}
