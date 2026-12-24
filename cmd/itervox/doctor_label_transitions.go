package main

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/vnovick/itervox/internal/config"
	"github.com/vnovick/itervox/internal/logging"
	"github.com/vnovick/itervox/internal/tracker"
)

// Label transitions check for `itervox doctor` (#368): it lists
// tracker.label_transitions and names every label they add or remove that
// the tracker does not have. Labels are named, never created, so a missing
// added label fails each transition (it is retried until the label
// exists). A warning only.

// labelTransitionCheckTimeout bounds the tracker's label listing.
const labelTransitionCheckTimeout = 15 * time.Second

// LabelTransitionCheck is the outcome of the check.
type LabelTransitionCheck struct {
	// Transitions are the configured transitions, rendered one per line.
	Transitions []string `json:"transitions,omitempty"`
	// Ran is true when the tracker's labels were listed; SkipReason says
	// why they were not when that is worth telling.
	Ran        bool   `json:"ran,omitempty"`
	SkipReason string `json:"skipReason,omitempty"`
	// Missing are the transitions' labels the tracker does not have.
	Missing []string `json:"missing,omitempty"`
	// APIError is a redacted error from listing labels.
	APIError string `json:"apiError,omitempty"`
}

// describeLabelTransition renders one transition for the report.
func describeLabelTransition(lt config.LabelTransition) string {
	var parts []string
	if len(lt.Remove) > 0 {
		parts = append(parts, "remove "+strings.Join(lt.Remove, ", "))
	}
	if len(lt.Add) > 0 {
		parts = append(parts, "add "+strings.Join(lt.Add, ", "))
	}
	scope := "issues Itervox ran on"
	if !lt.OnlyManaged {
		scope = "every issue in scope"
	}
	return fmt.Sprintf("on %s: %s (%s)", lt.OnState, strings.Join(parts, "; "), scope)
}

// labelLister lists a tracker's labels (tracker.FilterManager's FetchLabels).
type labelLister interface {
	FetchLabels(ctx context.Context) ([]string, error)
}

// newLabelLister builds the lister from the loaded workflow: the same
// tracker client the daemon builds. A variable so tests can substitute it.
var newLabelLister = func(cfg *config.Config) (labelLister, error) {
	tr, err := buildTracker(cfg)
	if err != nil {
		return nil, err
	}
	fm, ok := tr.(tracker.FilterManager)
	if !ok {
		return nil, nil
	}
	return fm, nil
}

// checkLabelTransitions lists the transitions and diffs their labels
// against the tracker's (names compare ignoring case).
func checkLabelTransitions(ctx context.Context, cfg *config.Config) LabelTransitionCheck {
	if cfg == nil || len(cfg.Tracker.LabelTransitions) == 0 {
		return LabelTransitionCheck{}
	}
	var c LabelTransitionCheck
	for _, lt := range cfg.Tracker.LabelTransitions {
		c.Transitions = append(c.Transitions, describeLabelTransition(lt))
	}
	switch cfg.Tracker.Kind {
	case "local", "memory":
		c.SkipReason = "the " + cfg.Tracker.Kind + " tracker's labels are free-form: every label is written as named"
		return c
	}
	if strings.TrimSpace(cfg.Tracker.APIKey) == "" {
		c.SkipReason = "tracker.api_key is empty (set it, or run `itervox doctor --deploy`, which loads .itervox/.env)"
		return c
	}
	lister, err := newLabelLister(cfg)
	if err != nil {
		c.SkipReason = logging.RedactString(err.Error())
		return c
	}
	if lister == nil {
		c.SkipReason = "the tracker cannot list its labels"
		return c
	}
	have, err := lister.FetchLabels(ctx)
	if err != nil {
		c.APIError = logging.RedactString(err.Error())
		return c
	}
	c.Ran = true
	for _, n := range cfg.Tracker.LabelTransitionLabels() {
		if !containsLabelFold(have, n) {
			c.Missing = append(c.Missing, n)
		}
	}
	return c
}

func containsLabelFold(list []string, s string) bool {
	for _, v := range list {
		if strings.EqualFold(strings.TrimSpace(v), strings.TrimSpace(s)) {
			return true
		}
	}
	return false
}

func renderLabelTransitionCheck(b *strings.Builder, c LabelTransitionCheck) {
	if len(c.Transitions) == 0 {
		return
	}
	fmt.Fprintf(b, "label transitions: %d configured\n", len(c.Transitions))
	for _, t := range c.Transitions {
		fmt.Fprintf(b, "  %s\n", t)
	}
	switch {
	case c.APIError != "":
		fmt.Fprintf(b, "  labels not checked — %s\n", c.APIError)
	case c.SkipReason != "":
		fmt.Fprintf(b, "  labels not checked — %s\n", c.SkipReason)
	case len(c.Missing) == 0:
		fmt.Fprintln(b, "  labels: OK (every label exists in the tracker)")
	default:
		fmt.Fprintf(b, "WARNING: label transitions name %d label(s) the tracker does not have: %s — Itervox never creates labels; a transition that adds a missing label fails and is retried until it exists\n",
			len(c.Missing), strings.Join(c.Missing, ", "))
	}
}
