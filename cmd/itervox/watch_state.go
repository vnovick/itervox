package main

import (
	"time"

	"github.com/vnovick/itervox/internal/guardrails"
	"github.com/vnovick/itervox/internal/server"
)

// The parts of GET /api/v1/state that `itervox watch` and `itervox approve`
// read (#240). Unknown fields are ignored, so an older or newer daemon
// decodes.

// watchState is the part of GET /api/v1/state that watch shows.
type watchState struct {
	MaxConcurrentAgents int            `json:"maxConcurrentAgents"`
	Capabilities        []string       `json:"capabilities"`
	Running             []watchRunning `json:"running"`
	Retrying            []struct {
		Identifier string    `json:"identifier"`
		Attempt    int       `json:"attempt"`
		DueAt      time.Time `json:"dueAt"`
		Error      string    `json:"error"`
	} `json:"retrying"`
	InputRequired []watchInput `json:"inputRequired"`
	// NeedsYou is the daemon's "Needs you" lane (server.BuildNeedsYou);
	// absent from an older daemon and when nothing waits.
	NeedsYou        []server.NeedsYouRow `json:"needsYou"`
	AutomationQueue []struct {
		Identifier   string `json:"identifier"`
		AutomationID string `json:"automationId"`
		Reason       string `json:"reason"`
	} `json:"automationQueue"`
	Paused           []string          `json:"paused"`
	PauseReasons     map[string]string `json:"pauseReasons"`
	DispatchPressure struct {
		EligibleWaiting     int `json:"eligibleWaiting"`
		BlockedByDependency int `json:"blockedByDependency"`
	} `json:"dispatchPressure"`
	// DispatchPaused is the daemon-wide dispatch pause (#213), nil when none.
	DispatchPaused *struct {
		Reason string `json:"reason"`
		Halt   bool   `json:"halt"` // #375
	} `json:"dispatchPaused"`
}

// watchRunning is one running issue: one lane.
type watchRunning struct {
	Identifier       string   `json:"identifier"`
	Title            string   `json:"title"`
	State            string   `json:"state"`
	Kind             string   `json:"kind"`
	Backend          string   `json:"backend"`
	Profile          string   `json:"profile"`
	WorkerHost       string   `json:"workerHost"`
	TurnCount        int      `json:"turnCount"`
	Tokens           int      `json:"tokens"`
	CostUSDEstimated *float64 `json:"costUsdEstimated"`
	ElapsedMs        int64    `json:"elapsedMs"`
	LastEvent        string   `json:"lastEvent"`
	LastEventAt      string   `json:"lastEventAt"`
}

// watchInput is one input-required entry.
type watchInput struct {
	Identifier        string `json:"identifier"`
	State             string `json:"state"`
	Context           string `json:"context"`
	GuardrailApproval bool   `json:"guardrailApproval"`
	// QueuedAt is when the request started waiting (RFC 3339): NEEDS YOU
	// lists the oldest first, with the wait.
	QueuedAt string `json:"queuedAt"`
	// GuardrailLanePaths marks a held pipeline change (guardrails.lanes).
	GuardrailLanePaths []string `json:"guardrailLanePaths"`
	// GuardrailLaneReasons say why a held push needs a person
	// (guardrails.lanes), with their total.
	GuardrailLaneReasons      []guardrails.LaneReason `json:"guardrailLaneReasons"`
	GuardrailLaneReasonsTotal int                     `json:"guardrailLaneReasonsTotal"`
	// Suggestion is a question's drafted answer (suggest_input).
	Suggestion *server.InputSuggestionView `json:"suggestion"`
}

// inputRows is the input-required rows in the daemon's own shape, for
// server.BuildNeedsYou when the daemon sent no lane.
func (st *watchState) inputRows() []server.InputRequiredRow {
	rows := make([]server.InputRequiredRow, len(st.InputRequired))
	for i, in := range st.InputRequired {
		rows[i] = server.InputRequiredRow{Identifier: in.Identifier, State: in.State, Context: in.Context,
			QueuedAt: in.QueuedAt, GuardrailApproval: in.GuardrailApproval, GuardrailLanePaths: in.GuardrailLanePaths,
			Suggestion: in.Suggestion}
	}
	return rows
}

// waiting reports whether the entry waits for a human (not an answered
// question whose agent is resuming).
func (in watchInput) waiting() bool { return in.State == "" || in.State == "input_required" }
