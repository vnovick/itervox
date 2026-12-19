package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"unicode/utf8"

	"github.com/vnovick/itervox/internal/orchestrator"
	"github.com/vnovick/itervox/internal/server"
)

// Drafted answers (suggest_input, docs/design/manager.md §4.4): the
// adapter that hands an agent's draft to the orchestrator, and the view
// every surface reads it through.

// SuggestInput implements server.InputSuggester: the drafting run's
// profile and session come from its action grant.
func (a *orchestratorAdapter) SuggestInput(identifier string, s server.InputSuggestionRequest) error {
	return mapSuggestionErr(a.orch.SuggestInput(identifier, orchestrator.InputSuggestion{
		Text: s.Text, Sources: s.Sources, DraftedBy: s.Profile, RunID: s.RunSessionID,
	}))
}

// mapSuggestionErr turns the orchestrator's refusals of a draft into the
// server's: an invalid draft with its reason, and a second draft.
func mapSuggestionErr(err error) error {
	switch {
	case errors.Is(err, orchestrator.ErrSuggestionInvalid):
		reason := strings.TrimPrefix(err.Error(), orchestrator.ErrSuggestionInvalid.Error()+": ")
		return fmt.Errorf("%w: %s", server.ErrSuggestionInvalid, reason)
	case errors.Is(err, orchestrator.ErrSuggestionExists):
		return server.ErrSuggestionExists
	}
	return mapIssueControlErr(err)
}

// suggestionView is the API view of a drafted answer; nil when none.
func suggestionView(s *orchestrator.InputSuggestion) *server.InputSuggestionView {
	if s == nil {
		return nil
	}
	return &server.InputSuggestionView{
		Text: s.Text, Sources: append([]string(nil), s.Sources...), DraftedBy: s.DraftedBy, DraftedAt: s.DraftedAt,
	}
}

// sourceFlags collects a repeatable --source flag.
type sourceFlags []string

func (l *sourceFlags) String() string { return strings.Join(*l, ",") }

func (l *sourceFlags) Set(v string) error {
	v = strings.TrimSpace(v)
	if v == "" {
		return errors.New("a source cannot be empty")
	}
	*l = append(*l, v)
	return nil
}

// suggestInputActionBody parses `itervox action suggest-input` flags into
// the /agent-actions/{identifier}/suggest-input request body: the draft as
// --text, or read from --text-file for a long or multi-line one, and each
// item it relied on as a repeatable --source (an issue identifier, a link,
// an earlier answer). The daemon applies the same bounds.
func suggestInputActionBody(args []string, stderr io.Writer) (map[string]any, error) {
	fs := flag.NewFlagSet("action suggest-input", flag.ContinueOnError)
	fs.SetOutput(stderr)
	text := fs.String("text", "", "the drafted answer for a person to send")
	textFile := fs.String("text-file", "", "read the drafted answer from this file instead of --text")
	var sources sourceFlags
	fs.Var(&sources, "source", fmt.Sprintf("an item the draft relied on (repeatable, at most %d)", orchestrator.MaxSuggestionSources))
	if err := fs.Parse(args); err != nil {
		return nil, err
	}
	draft := *text
	if *textFile != "" {
		if draft != "" {
			return nil, errors.New("use --text or --text-file, not both")
		}
		raw, err := os.ReadFile(*textFile)
		if err != nil {
			return nil, fmt.Errorf("read --text-file: %w", err)
		}
		draft = string(raw)
	}
	draft = strings.TrimSpace(draft)
	switch {
	case draft == "":
		return nil, errors.New("--text or --text-file is required")
	case utf8.RuneCountInString(draft) > orchestrator.MaxSuggestionRunes:
		return nil, fmt.Errorf("the draft must be at most %d characters", orchestrator.MaxSuggestionRunes)
	case len(sources) > orchestrator.MaxSuggestionSources:
		return nil, fmt.Errorf("at most %d --source values", orchestrator.MaxSuggestionSources)
	}
	body := map[string]any{"text": draft}
	if len(sources) > 0 {
		body["sources"] = []string(sources)
	}
	return body, nil
}
