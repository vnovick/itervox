package main

import (
	"fmt"
	"maps"
	"reflect"
	"strings"

	"github.com/vnovick/itervox/internal/config"
	"github.com/vnovick/itervox/internal/workflow"
)

// A dashboard profile save writes the PROJECT settings file: profiles are
// the team's. What it writes is computed from the files, never copied from
// the running config, which merges every layer and may be older than the
// files (a Settings page JSON view edit applies at the next restart):
//
//   - agent.profiles is the set WORKFLOW.md's front matter and the project
//     file declare (projectProfileSet), with the saved profile's entry
//     changed only in the fields the form changed (profileEntryFor);
//   - the settings that name a profile — the reviewer, the automations —
//     are rewritten in each project-level file that names it, in that
//     file's own value (profileRefSettings).
//
// What another layer decides is refused instead of overwritten: a profile
// the local or user file declares (it would stay set there), a field one
// of them sets for the profile (the change would not apply), a profile no
// file holds any more, and a reference only the user file makes.

// projectProfileSet is the profiles WORKFLOW.md's front matter and the
// project settings file declare, merged as the loader merges them (the
// file's entries winning key by key).
func projectProfileSet(workflowPath string) (map[string]any, error) {
	front, project, err := projectLevelSettings(workflowPath)
	if err != nil {
		return nil, err
	}
	merged := config.MergeFrontMatterAndSettings(front, project)
	out := map[string]any{}
	if profiles, ok := asMap(yamlMap(merged["agent"])["profiles"]); ok {
		for name, entry := range profiles {
			if entry != nil {
				out[name] = normalizeYAMLValue(entry)
			}
		}
	}
	return out, nil
}

// projectLevelSettings is WORKFLOW.md's front matter and the project
// settings file's data.
func projectLevelSettings(workflowPath string) (front, project map[string]any, err error) {
	wf, err := workflow.Load(workflowPath)
	if err != nil {
		return nil, nil, err
	}
	projectPath := config.ProjectSettingsPath(workflowPath)
	if project, err = config.ReadSettingsFile(projectPath); err != nil {
		return nil, nil, fmt.Errorf("%s: %w", projectPath, err)
	}
	return wf.Config, project, nil
}

// outsideLayers are the local and user settings files' data, highest first
// (path, data); a file that is off, missing or does not parse is left out
// (the load reports a broken one).
func outsideLayers(workflowPath string) [][2]any {
	var out [][2]any
	for _, path := range []string{config.LocalSettingsPath(workflowPath), config.UserSettingsPath()} {
		if path == "" {
			continue
		}
		if data, err := config.ReadSettingsFile(path); err == nil && data != nil {
			out = append(out, [2]any{path, data})
		}
	}
	return out
}

// profileSetOutsideProject is the local or user settings file that declares
// profile name (its entry, or any key of it), "" when neither does. A null
// entry declares nothing (the layers merge it as unset).
func profileSetOutsideProject(workflowPath, name string) string {
	for _, l := range outsideLayers(workflowPath) {
		profiles, _ := asMap(yamlMap(l[1].(map[string]any)["agent"])["profiles"])
		if entry := profiles[name]; entry != nil {
			return l[0].(string)
		}
	}
	return ""
}

// profileKeyOutsideProject is the local or user settings file that sets key
// of profile name, "" when neither does.
func profileKeyOutsideProject(workflowPath, name, key string) string {
	for _, l := range outsideLayers(workflowPath) {
		profiles, _ := asMap(yamlMap(l[1].(map[string]any)["agent"])["profiles"])
		entry, _ := asMap(profiles[name])
		if v, set := entry[key]; set && v != nil {
			return l[0].(string)
		}
	}
	return ""
}

// profileFormKeys are the settings keys of a profile the dashboard form
// edits; every other key of its entry is carried over as the file has it.
var profileFormKeys = []string{"command", "prompt", "soul_file", "instructions_file", "backend", "create_issue_state", "model_server", "enabled", "allowed_actions"}

// builtinFilledKeys are the keys Load fills in from an embedded profile
// when its entry leaves them out (config.IsBuiltinProfile).
var builtinFilledKeys = []string{"command", "backend", "allowed_actions", "soul_file", "instructions_file"}

// profileForm is a profile's settings form, normalized as the writer
// writes it (workflow.ProfilesSetting: a typed "command: " prefix dropped,
// enabled only when false, and so on).
func profileForm(p config.AgentProfile) map[string]any {
	form, _ := workflow.ProfilesSetting(profilesToEntries(map[string]config.AgentProfile{"p": p}))["p"].(map[string]any)
	if form == nil {
		form = map[string]any{}
	}
	return form
}

// profileChanges is what a dashboard save changes on a profile: each form
// key whose normalized value differs between the running profile (existing;
// the zero profile for a new one) and the saved one, with its new value
// (nil removes the key). A key the save leaves as it was keeps what its
// file holds, so the save never writes back a value another layer supplies
// or one the running config has not caught up with.
func profileChanges(existing, next config.AgentProfile) map[string]any {
	was, now := profileForm(existing), profileForm(next)
	changes := map[string]any{}
	for _, key := range profileFormKeys {
		before, after := was[key], now[key]
		if key == "command" && after == "" {
			after = nil
		}
		if key == "command" && before == "" {
			before = nil
		}
		if reflect.DeepEqual(before, after) {
			continue
		}
		changes[key] = after
	}
	return changes
}

// profileEntryFor is the settings entry a save writes for a profile: base
// (its entry from projectProfileSet, nil for a new profile) with the form's
// changes applied. A built-in profile's entry (source names it) gets the
// keys Load filled in from the embedded profile written out, so an edit of
// its prompt files, or a rename, keeps them. It refuses a changed key the
// local or user file sets for the profile: the change would not apply.
func profileEntryFor(workflowPath, source string, base any, existing, next config.AgentProfile) (map[string]any, error) {
	changes := profileChanges(existing, next)
	for key := range changes {
		if path := profileKeyOutsideProject(workflowPath, source, key); path != "" {
			return nil, fmt.Errorf("profile %q: %s is set in %s, which wins over the project's settings; change it there", source, key, path)
		}
	}
	entry := map[string]any{}
	if m, ok := asMap(base); ok {
		maps.Copy(entry, m)
	}
	for key, value := range changes {
		if value == nil {
			delete(entry, key)
		} else {
			entry[key] = value
		}
	}
	if config.IsBuiltinProfile(source) {
		form := profileForm(next)
		for _, key := range builtinFilledKeys {
			if _, set := entry[key]; set {
				continue
			}
			if v, ok := form[key]; ok && v != "" && profileKeyOutsideProject(workflowPath, source, key) == "" {
				entry[key] = v
			}
		}
	}
	return entry, nil
}

// profileRefs is what a profile save does to the settings that name the
// profile Old: renamed (to New), deleted (Delete: the automations naming it
// are removed) or turned off (Disable, only for a profile that was enabled:
// they are disabled), a rename and a disable together.
type profileRefs struct {
	Old, New        string
	Delete, Disable bool
}

func (r profileRefs) rename() bool { return r.New != "" && r.New != r.Old }

// drop says the profile is gone afterwards, or disabled: a reference to it
// cannot follow it.
func (r profileRefs) drop() bool { return r.Delete || r.Disable }

// follow is what the save makes of a reference v: the new name when it
// names the profile and the profile is renamed and stays enabled, "" when
// it names the profile otherwise, else v.
func (r profileRefs) follow(v string) string {
	switch {
	case v != r.Old:
		return v
	case r.rename() && !r.drop():
		return r.New
	default:
		return ""
	}
}

// profileRefKeys are the agent settings that name one profile.
var profileRefKeys = []string{"reviewer_profile", "deps_analyzer_profile"}

// profileRefSettings is what a profile save writes, per project-level file,
// for the settings that name the profile. Each file's own value decides
// what happens to it, so one file's value is never copied into another,
// and the team's file never changes because of the local or user file:
//
//   - automations: each project-level file's own list (the project file's,
//     WORKFLOW.md's front matter folded in, and the local file's) has the
//     entries naming the profile renamed, removed or disabled;
//   - agent.reviewer_profile and agent.deps_analyzer_profile: a file's value
//     naming the profile follows a rename to an enabled profile, and is
//     removed otherwise, so the layer below shows through;
//   - agent.auto_review: on, with no reviewer left where it was not so
//     before, it is turned off — in the project file when the project file
//     alone is left so, else in the local file (this machine's).
//
// The project file stands for WORKFLOW.md's front matter too (a key written
// there leaves it). The user file is never written: a reference only it
// makes, and WORKFLOW.md's legacy schedules section naming the profile, are
// refused. A user-file value a removed reference used to hide, naming a
// profile this project does not have enabled (valid reports which this
// machine has, teamValid which the team has), is hidden on this machine by
// the local file instead (set to "").
func profileRefSettings(workflowPath string, refs profileRefs, valid, teamValid func(string) bool) (project, local []setting, err error) {
	front, projectData, err := projectLevelSettings(workflowPath)
	if err != nil {
		return nil, nil, err
	}
	projectLevel := config.MergeFrontMatterAndSettings(front, projectData)
	localPath := config.LocalSettingsPath(workflowPath)
	localData, _ := config.ReadSettingsFile(localPath)
	userPath := config.UserSettingsPath()
	var userData map[string]any
	if userPath != "" {
		userData, _ = config.ReadSettingsFile(userPath)
	}

	if schedules, ok := front["schedules"].([]any); ok {
		if _, names := automationsWithRefs(schedules, refs); names {
			return nil, nil, fmt.Errorf("WORKFLOW.md's legacy schedules section names profile %q; rewrite it as automations first", refs.Old)
		}
	}
	// agent.reviewer_profiles (the reviewer chain) is load-time: the running
	// chain cannot follow a rewrite, so a list naming the profile is changed
	// by hand first (the edit reloads). The lists checked are the ones that
	// apply: the team's (the project file's, else the front matter's), this
	// machine's local one, and the user file's when neither sets one.
	listFile := workflowPath
	if setsKey(yamlMap(projectData["agent"]), "reviewer_profiles") {
		listFile = config.ProjectSettingsPath(workflowPath)
	}
	userList := setsKey(yamlMap(userData["agent"]), "reviewer_profiles") &&
		!setsKey(yamlMap(projectLevel["agent"]), "reviewer_profiles") && !setsKey(yamlMap(localData["agent"]), "reviewer_profiles")
	for _, layer := range []struct {
		data    map[string]any
		path    string
		applies bool
	}{
		{projectLevel, listFile, true},
		{localData, localPath, true},
		{userData, userPath, userList},
	} {
		if layer.applies && listNames(yamlMap(layer.data["agent"])["reviewer_profiles"], refs.Old) {
			return nil, nil, fmt.Errorf("agent.reviewer_profiles in %s names profile %q; remove it from the list there first", layer.path, refs.Old)
		}
	}

	// Automations: a file sets the whole list.
	automationsSet := false
	for _, layer := range []struct {
		data map[string]any
		out  *[]setting
	}{{projectLevel, &project}, {localData, &local}} {
		list, set := layer.data["automations"].([]any)
		if !set {
			continue
		}
		automationsSet = true
		if updated, changed := automationsWithRefs(list, refs); changed {
			*layer.out = append(*layer.out, setting{Key: "automations", Value: normalizeYAMLValue(updated)})
		}
	}
	if list, set := userData["automations"].([]any); set && !automationsSet {
		if _, names := automationsWithRefs(list, refs); names {
			return nil, nil, fmt.Errorf("automations in %s name profile %q; change them there first", userPath, refs.Old)
		}
	}

	// The settings naming the profile, in each file's own value.
	projectAfter, localAfter := agentCopy(projectLevel), agentCopy(localData)
	removedProject, removedLocal := map[string]bool{}, map[string]bool{}
	for _, layer := range []struct {
		agent   map[string]any
		out     *[]setting
		removed map[string]bool
	}{{projectAfter, &project, removedProject}, {localAfter, &local, removedLocal}} {
		for _, key := range profileRefKeys {
			v, set := layer.agent[key]
			if !set || v == nil || strings.TrimSpace(yamlString(v)) != refs.Old {
				continue
			}
			if refs.rename() && !refs.drop() {
				layer.agent[key] = refs.New
				*layer.out = append(*layer.out, setting{Key: "agent." + key, Value: refs.New})
			} else {
				delete(layer.agent, key)
				layer.removed[key] = true
				*layer.out = append(*layer.out, setting{Key: "agent." + key, Value: nil})
			}
		}
	}
	userAgent := yamlMap(userData["agent"])
	for _, key := range profileRefKeys {
		value := effectiveAgentValue(key, userAgent, projectAfter, localAfter)
		switch {
		case value == refs.Old:
			return nil, nil, fmt.Errorf("agent.%s names %q in %s; change it there first", key, refs.Old, userPath)
		case (removedProject[key] || removedLocal[key]) && value != "" && !valid(value) && !setsKey(projectAfter, key) && !setsKey(localAfter, key):
			// The user file's value, which the removed one hid, names a
			// profile this project does not have: this machine hides it.
			localAfter[key] = ""
			local = append(local, setting{Key: "agent." + key, Value: ""})
		}
	}

	// A reviewer_profile left empty takes the first entry of the reviewer
	// list in effect (config.Load promotes it). Where the save removed the
	// reviewer and that entry is not a profile this project has enabled,
	// this machine's user list is hidden by the local file (an empty list),
	// and a list the team's or the local file holds is refused.
	if removedProject["reviewer_profile"] {
		if promoted := effectiveReviewer(projectAfter); promoted != "" && !teamValid(promoted) {
			return nil, nil, fmt.Errorf("agent.reviewer_profiles in %s would give the project the reviewer %q, which it does not have enabled; change the list there first", listFile, promoted)
		}
	}
	if removedProject["reviewer_profile"] || removedLocal["reviewer_profile"] {
		if promoted := effectiveReviewer(userAgent, projectAfter, localAfter); promoted != "" && !valid(promoted) {
			switch {
			case setsKey(localAfter, "reviewer_profiles"):
				return nil, nil, fmt.Errorf("agent.reviewer_profiles in %s would give this machine the reviewer %q, which this project does not have enabled; change the list there first", localPath, promoted)
			case setsKey(projectAfter, "reviewer_profiles"):
				return nil, nil, fmt.Errorf("agent.reviewer_profiles in %s would give the project the reviewer %q, which it does not have enabled; change the list there first", listFile, promoted)
			default:
				localAfter["reviewer_profiles"] = []any{}
				local = append(local, setting{Key: "agent.reviewer_profiles", Value: []any{}})
			}
		}
	}

	// auto_review on with no reviewer left: the team's file alone first.
	if reviewLeftWithout(projectAfter) && !reviewLeftWithout(agentCopy(projectLevel)) {
		projectAfter["auto_review"] = false
		project = append(project, setting{Key: "agent.auto_review", Value: false})
	}
	thisMachineBefore := []map[string]any{userAgent, agentCopy(projectLevel), agentCopy(localData)}
	if reviewLeftWithout(userAgent, projectAfter, localAfter) && !reviewLeftWithout(thisMachineBefore...) {
		local = append(local, setting{Key: "agent.auto_review", Value: false})
	}
	return dedupeSettings(project), dedupeSettings(local), nil
}

// setsKey reports whether settings data sets key to a value (a null sets
// nothing: the merge skips it).
func setsKey(m map[string]any, key string) bool {
	v, ok := m[key]
	return ok && v != nil
}

// listNames reports whether a settings list value holds name (trimmed).
func listNames(v any, name string) bool {
	list, _ := v.([]any)
	for _, entry := range list {
		if strings.TrimSpace(yamlString(entry)) == name {
			return true
		}
	}
	return false
}

// agentCopy is a copy of settings data's agent section (empty for none).
func agentCopy(data map[string]any) map[string]any {
	out := map[string]any{}
	maps.Copy(out, yamlMap(data["agent"]))
	return out
}

// effectiveAgentValue is the agent key's value the layers give (lowest
// first; the last that sets it wins), trimmed; "" when none sets it.
func effectiveAgentValue(key string, layers ...map[string]any) string {
	value := ""
	for _, l := range layers {
		if v, set := l[key]; set && v != nil {
			value = strings.TrimSpace(yamlString(v))
		}
	}
	return value
}

// reviewLeftWithout reports whether the layers (lowest first) turn
// auto_review on with no reviewer, which the load refuses.
func reviewLeftWithout(layers ...map[string]any) bool {
	auto := false
	for _, l := range layers {
		if v, set := l["auto_review"].(bool); set {
			auto = v
		}
	}
	return auto && effectiveReviewer(layers...) == ""
}

// effectiveReviewer is the reviewer the layers (lowest first) give, as
// config.Load reads it: agent.reviewer_profile, else the first entry of the
// agent.reviewer_profiles list in effect (normalizeReviewerProfiles).
func effectiveReviewer(layers ...map[string]any) string {
	// The load keeps the string as written and promotes only for "": a
	// blank one gives no reviewer and no promotion (strFieldValue).
	raw := ""
	for _, l := range layers {
		if setsKey(l, "reviewer_profile") {
			raw, _ = l["reviewer_profile"].(string)
		}
	}
	if raw != "" {
		return strings.TrimSpace(raw)
	}
	var list []any
	for _, l := range layers {
		if setsKey(l, "reviewer_profiles") {
			list, _ = l["reviewer_profiles"].([]any)
		}
	}
	for _, entry := range list {
		if name := strings.TrimSpace(yamlString(entry)); name != "" {
			return name
		}
	}
	return ""
}

// dedupeSettings keeps the last assignment of each key, in first-seen order.
func dedupeSettings(in []setting) []setting {
	last := map[string]int{}
	for i, s := range in {
		last[s.Key] = i
	}
	var out []setting
	for i, s := range in {
		if last[s.Key] == i {
			out = append(out, s)
		}
	}
	return out
}

// automationsWithRefs is one file's automations list with refs applied to
// the entries naming the profile (profile or policy.switch_to_profile):
// renamed, removed (Delete) or disabled; changed says whether any did.
func automationsWithRefs(list []any, refs profileRefs) ([]any, bool) {
	out := make([]any, 0, len(list))
	changed := false
	for _, item := range list {
		m, ok := asMap(item)
		if !ok {
			out = append(out, item)
			continue
		}
		policy, _ := asMap(m["policy"])
		namesProfile := strings.TrimSpace(yamlString(m["profile"])) == refs.Old
		namesSwitch := strings.TrimSpace(yamlString(policy["switch_to_profile"])) == refs.Old
		if !namesProfile && !namesSwitch {
			out = append(out, item)
			continue
		}
		if refs.Delete {
			changed = true
			continue
		}
		cp := maps.Clone(m)
		if refs.rename() {
			if namesProfile {
				cp["profile"] = refs.New
			}
			if namesSwitch {
				p := maps.Clone(policy)
				p["switch_to_profile"] = refs.New
				cp["policy"] = p
			}
			changed = true
		}
		if enabled, set := m["enabled"].(bool); refs.Disable && (!set || enabled) {
			cp["enabled"] = false
			changed = true
		}
		out = append(out, cp)
	}
	return out, changed
}
