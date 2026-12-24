package server

import (
	"maps"
	"net/url"
	"strings"

	"github.com/vnovick/itervox/internal/apitokens"
	"github.com/vnovick/itervox/internal/config"
	"github.com/vnovick/itervox/internal/logging"
)

// Secret redaction below admin (#214). Tracker API keys and webhook secrets
// are never served by any route (WORKFLOW.md holds $VAR references that are
// resolved in memory only). What can carry a secret in a response is free
// text the operator wrote: a profile or agent command with an inline env
// assignment (`ANTHROPIC_API_KEY=... claude`), a clone URL with credentials,
// and the raw text of a settings file. Viewers and operators get those
// redacted; admins get them as written, because admins edit them.

// redactedValue replaces a secret value.
const redactedValue = "[redacted]"

// redactSecretString redacts env-assignment values, URL credentials and
// every known secret shape (logging.RedactString) from s.
func redactSecretString(s string) string {
	fields := strings.Fields(s)
	changed := false
	for i, f := range fields {
		switch {
		case config.IsEnvAssignment(f):
			name, _, _ := strings.Cut(f, "=")
			fields[i] = name + "=" + redactedValue
			changed = true
		case strings.Contains(f, "://") && strings.Contains(f, "@"):
			if u, err := url.Parse(f); err == nil && u.User != nil {
				u.User = url.User(redactedValue)
				fields[i] = u.String()
				changed = true
			}
		}
	}
	if changed {
		s = strings.Join(fields, " ")
	}
	return logging.RedactString(s)
}

// redactSecretValue applies redactSecretString to every string inside v (a
// decoded JSON value).
func redactSecretValue(v any) any {
	switch t := v.(type) {
	case string:
		return redactSecretString(t)
	case []any:
		out := make([]any, len(t))
		for i, e := range t {
			out[i] = redactSecretValue(e)
		}
		return out
	case []string:
		out := make([]string, len(t))
		for i, e := range t {
			out[i] = redactSecretString(e)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, e := range t {
			out[k] = redactSecretValue(e)
		}
		return out
	}
	return v
}

// snapshotForScope returns snap as a caller of scope may see it: with
// CallerScope set and, below admin, profile commands redacted. snap's maps
// are shared with other callers, so redaction copies them.
func snapshotForScope(snap StateSnapshot, scope apitokens.Scope) StateSnapshot {
	snap.CallerScope = string(scope)
	snap.ProfileDefs = profileDefsForScope(snap.ProfileDefs, scope)
	snap.Running = runningForScope(snap.Running, scope)
	snap.InputRequired = inputRequiredForScope(snap.InputRequired, scope)
	if scope != "" && !scope.Allows(apitokens.ScopeOperator) { // #375: who halted or stopped, like the feed's actor
		snap.DispatchPaused = pauseRowWithoutActor(snap.DispatchPaused)
		snap.PauseNotes = pauseNotesWithoutActors(snap.PauseNotes)
		// #387: a needs-person answer not posted yet is an operator's
		// unsent text; a viewer cannot answer, so it is withheld.
		snap.NeedsPerson, snap.NeedsYou = needsPersonWithoutAnswers(snap.NeedsPerson, snap.NeedsYou)
	}
	return snap
}

// needsPersonWithoutAnswers copies the rows without a needs-person item's
// kept answer (#387).
func needsPersonWithoutAnswers(people []NeedsPersonRow, lane []NeedsYouRow) ([]NeedsPersonRow, []NeedsYouRow) {
	var outPeople []NeedsPersonRow
	if people != nil {
		outPeople = make([]NeedsPersonRow, len(people))
		for i, p := range people {
			p.Answer = ""
			outPeople[i] = p
		}
	}
	var outLane []NeedsYouRow
	if lane != nil {
		outLane = make([]NeedsYouRow, len(lane))
		for i, r := range lane {
			r.Answer = ""
			outLane[i] = r
		}
	}
	return outPeople, outLane
}

func pauseRowWithoutActor(row *DispatchPauseRow) *DispatchPauseRow {
	if row == nil || row.By == "" {
		return row
	}
	cp := *row
	cp.By = ""
	return &cp
}

func pauseNotesWithoutActors(notes map[string]PauseNoteRow) map[string]PauseNoteRow {
	if notes == nil {
		return nil
	}
	out := make(map[string]PauseNoteRow, len(notes))
	for k, n := range notes {
		n.By = ""
		out[k] = n
	}
	return out
}

// inputRequiredForScope withholds the added line of a held push's finding
// (GuardrailLaneReasons[].Text) below operator and redacts it again below
// admin (laneReasonsForScope). The question (Context) never holds it.
func inputRequiredForScope(rows []InputRequiredRow, scope apitokens.Scope) []InputRequiredRow {
	if scope == apitokens.ScopeAdmin || rows == nil {
		return rows
	}
	out := make([]InputRequiredRow, len(rows))
	for i, r := range rows {
		r.GuardrailLaneReasons = laneReasonsForScope(r.GuardrailLaneReasons, scope)
		out[i] = r
	}
	return out
}

// profileDefsForScope redacts profile commands below admin.
func profileDefsForScope(defs map[string]ProfileDef, scope apitokens.Scope) map[string]ProfileDef {
	if scope == apitokens.ScopeAdmin || defs == nil {
		return defs
	}
	out := make(map[string]ProfileDef, len(defs))
	maps.Copy(out, defs)
	for name, d := range out {
		d.Command = redactSecretString(d.Command)
		d.ModelServer = redactSecretString(d.ModelServer)
		out[name] = d
	}
	return out
}

// settingsLayersForScope redacts the Settings page's layers below admin:
// the raw file text is withheld (it may hold anything) and every value is
// passed through redactSecretValue.
func settingsLayersForScope(view SettingsLayersView, scope apitokens.Scope) SettingsLayersView {
	if scope == apitokens.ScopeAdmin {
		return view
	}
	layers := make([]SettingsLayerView, len(view.Layers))
	for i, l := range view.Layers {
		l.Raw = ""
		l.Redacted = true
		values := make(map[string]any, len(l.Values))
		for k, v := range l.Values {
			values[k] = redactSecretValue(v)
		}
		l.Values = values
		layers[i] = l
	}
	view.Layers = layers
	effective := make([]SettingsEffective, len(view.Effective))
	for i, e := range view.Effective {
		e.Value = redactSecretValue(e.Value)
		effective[i] = e
	}
	view.Effective = effective
	return view
}
