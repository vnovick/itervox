package main

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/config"
	"github.com/vnovick/itervox/internal/server"
)

type fakeLabelLister struct {
	labels []string
	err    error
}

func (f fakeLabelLister) FetchLabels(context.Context) ([]string, error) { return f.labels, f.err }

func labelTransitionsCfg(kind string) *config.Config {
	cfg := &config.Config{}
	cfg.Tracker.Kind = kind
	cfg.Tracker.APIKey = "k"
	cfg.Tracker.LabelTransitions = []config.LabelTransition{
		{OnState: "Done", Remove: []string{"itervox-compatible"}, Add: []string{"itervox-built"}, OnlyManaged: true},
		{OnState: "Canceled", Add: []string{"dropped"}, OnlyManaged: false},
	}
	return cfg
}

func withLabelLister(t *testing.T, l labelLister) {
	t.Helper()
	prev := newLabelLister
	newLabelLister = func(*config.Config) (labelLister, error) { return l, nil }
	t.Cleanup(func() { newLabelLister = prev })
}

// TestDoctorLabelTransitionsNamesMissingLabel (#368 acceptance 5): doctor
// lists the transitions and names each label the tracker lacks.
func TestDoctorLabelTransitionsNamesMissingLabel(t *testing.T) {
	withLabelLister(t, fakeLabelLister{labels: []string{"Itervox-Compatible", "dropped"}})
	c := checkLabelTransitions(t.Context(), labelTransitionsCfg("linear"))
	require.True(t, c.Ran)
	assert.Equal(t, []string{"itervox-built"}, c.Missing)
	var b strings.Builder
	renderLabelTransitionCheck(&b, c)
	out := b.String()
	assert.Contains(t, out, "label transitions: 2 configured")
	assert.Contains(t, out, "on Done: remove itervox-compatible; add itervox-built (issues Itervox ran on)")
	assert.Contains(t, out, "on Canceled: add dropped (every issue in scope)")
	assert.Contains(t, out, "WARNING: label transitions name 1 label(s) the tracker does not have: itervox-built")
}

func TestDoctorLabelTransitionsAllPresent(t *testing.T) {
	withLabelLister(t, fakeLabelLister{labels: []string{"itervox-compatible", "itervox-built", "dropped"}})
	c := checkLabelTransitions(t.Context(), labelTransitionsCfg("github"))
	assert.Empty(t, c.Missing)
	var b strings.Builder
	renderLabelTransitionCheck(&b, c)
	assert.Contains(t, b.String(), "labels: OK")
	assert.NotContains(t, b.String(), "WARNING")
}

func TestDoctorLabelTransitionsSkipsAndErrors(t *testing.T) {
	c := checkLabelTransitions(t.Context(), labelTransitionsCfg("local"))
	assert.False(t, c.Ran)
	assert.Contains(t, c.SkipReason, "free-form")
	assert.Len(t, c.Transitions, 2, "the transitions are listed even when labels are not checked")

	withLabelLister(t, fakeLabelLister{err: errors.New("boom")})
	c = checkLabelTransitions(t.Context(), labelTransitionsCfg("linear"))
	assert.Contains(t, c.APIError, "boom")
	var b strings.Builder
	renderLabelTransitionCheck(&b, c)
	assert.Contains(t, b.String(), "labels not checked — boom")

	assert.Empty(t, checkLabelTransitions(t.Context(), &config.Config{}).Transitions, "nothing configured, nothing said")
}

// TestDoctorReportLabelTransitions (#368 acceptance 5, end to end): a
// GitHub workflow with label transitions; doctor's report lists them and
// names the label the repository lacks, and a missing label is a warning,
// not a failure.
func TestDoctorReportLabelTransitions(t *testing.T) {
	repo := &fakeLabelRepo{labels: []string{"todo", "in-progress", "in-review", "done", "cancelled", "backlog", "itervox-compatible"}}
	wf := writeLabelWorkflow(t, "github", repo.serve(t).URL)
	data, err := os.ReadFile(wf)
	require.NoError(t, err)
	withTransitions := strings.Replace(string(data), "  backlog_states: [\"backlog\"]\n",
		"  backlog_states: [\"backlog\"]\n  label_transitions:\n    - on_state: done\n      remove: [itervox-compatible]\n      add: [itervox-built]\n", 1)
	require.NoError(t, os.WriteFile(wf, []byte(withTransitions), 0o644))

	report, _ := collectDoctorReport(wf)
	require.True(t, report.LabelTransitions.Ran, "%+v", report.LabelTransitions)
	assert.Equal(t, []string{"itervox-built"}, report.LabelTransitions.Missing)
	out := renderDoctorReport(report)
	assert.Contains(t, out, "on done: remove itervox-compatible; add itervox-built (issues Itervox ran on)")
	assert.Contains(t, out, "does not have: itervox-built")
	assert.Equal(t, 0, doctorExitCode(report), "a missing transition label is a warning")
}

// TestWatchShowsLabelTransition (#368): `itervox watch` prints the
// daemon's label edit, and a failure as such.
func TestWatchShowsLabelTransition(t *testing.T) {
	w := &watcher{p: paint(false)}
	line, _ := w.eventText(server.FeedEvent{Kind: "label_transition", Identifier: "ENG-1",
		Payload: server.FeedPayload{Outcome: "applied", Reason: "Done: -itervox-compatible +itervox-built"}})
	assert.Contains(t, line, "labels Done: -itervox-compatible +itervox-built")
	line, _ = w.eventText(server.FeedEvent{Kind: "label_transition", Identifier: "ENG-1",
		Payload: server.FeedPayload{Outcome: "failed", Reason: "Done: +itervox-built"}})
	assert.Contains(t, line, "label transition failed (retrying): Done: +itervox-built")
}
