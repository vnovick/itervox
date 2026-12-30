package workflow

import "strings"

// ProfilesSetting is profiles as the value of agent.profiles in a settings
// file: each profile's keys as the loader reads them, unset fields left out.
func ProfilesSetting(profiles map[string]ProfileEntry) map[string]any {
	out := make(map[string]any, len(profiles))
	for name, e := range profiles {
		out[name] = profileSetting(e)
	}
	return out
}

func profileSetting(e ProfileEntry) map[string]any {
	m := map[string]any{}
	// A "command: " prefix typed in the dashboard is not part of it.
	cmd := strings.TrimPrefix(strings.TrimPrefix(e.Command, "command: "), "command:")
	m["command"] = strings.TrimSpace(cmd)
	setString := func(key, v string) {
		if v != "" {
			m[key] = v
		}
	}
	setList := func(key string, items []string) {
		var list []any
		for _, it := range items {
			if it != "" {
				list = append(list, it)
			}
		}
		if len(list) > 0 {
			m[key] = list
		}
	}
	setString("soul_file", e.SoulFile)
	setString("instructions_file", e.InstructionsFile)
	setString("backend", e.Backend)
	setString("pool", e.Pool)
	setString("model_server", e.ModelServer)
	setString("model_server_name", e.ModelServerName)
	for key, ms := range map[string]int{"read_timeout_ms": e.ReadTimeoutMs, "turn_timeout_ms": e.TurnTimeoutMs, "stall_timeout_ms": e.StallTimeoutMs} {
		if ms > 0 {
			m[key] = ms
		}
	}
	if e.Enabled != nil && !*e.Enabled {
		m["enabled"] = false
	}
	setList("allowed_actions", e.AllowedActions)
	setString("create_issue_state", e.CreateIssueState)
	setList("create_issue_labels", e.CreateIssueLabels)
	setString("permission_mode", e.PermissionMode)
	setList("require_evidence", e.RequireEvidence)
	var verify []any
	for _, c := range e.Verify {
		if c.Name == "" || c.Run == "" {
			continue
		}
		check := map[string]any{"name": c.Name, "run": c.Run}
		if c.TimeoutMs > 0 {
			check["timeout_ms"] = c.TimeoutMs
		}
		verify = append(verify, check)
	}
	if len(verify) > 0 {
		m["verify"] = verify
	}
	setString("isolation", e.Isolation)
	setList("isolation_extra_write", e.IsolationExtraWrite)
	setList("isolation_extra_deny", e.IsolationExtraDeny)
	setString("egress", e.Egress)
	setList("egress_allow", e.EgressAllow)
	if e.EgressDefaults != nil {
		m["egress_defaults"] = *e.EgressDefaults
	}
	setString("push", e.Push)
	setString("prompt", e.Prompt)
	return m
}
