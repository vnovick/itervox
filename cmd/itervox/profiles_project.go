package main

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/vnovick/itervox/internal/config"
	"github.com/vnovick/itervox/internal/workflow"
)

// projectProfileSet is the profile map a profile save writes: the profiles
// WORKFLOW.md's front matter and the project settings file declare, merged
// as the loader merges them (the file's entries winning key by key). It is
// read from those two files, never taken from the running config, so a
// profile or a value only the user or local settings file sets is never
// copied into the team's file, and an edit saved from the Settings page's
// JSON view (agent.profiles applies at the next restart) is not overwritten
// by the copy the daemon is still running.
func projectProfileSet(workflowPath string) (map[string]any, error) {
	wf, err := workflow.Load(workflowPath)
	if err != nil {
		return nil, err
	}
	projectPath := config.ProjectSettingsPath(workflowPath)
	project, err := config.ReadSettingsFile(projectPath)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", projectPath, err)
	}
	merged := config.MergeFrontMatterAndSettings(wf.Config, project)
	out := map[string]any{}
	if profiles, ok := asMap(yamlMap(merged["agent"])["profiles"]); ok {
		for name, entry := range profiles {
			out[name] = normalizeYAMLValue(entry)
		}
	}
	return out, nil
}

// profileSetOutsideProject is the local or user settings file that declares
// profile name (its entry, or any key of it), "" when neither does. A
// profile save writes only the project settings file, so a profile such a
// file declares cannot be deleted, renamed or edited from the dashboard:
// it would stay set there. A file that does not parse counts as not
// declaring it (the load reports the broken file).
func profileSetOutsideProject(workflowPath, name string) string {
	for _, path := range []string{config.LocalSettingsPath(workflowPath), config.UserSettingsPath()} {
		if path == "" {
			continue
		}
		data, err := config.ReadSettingsFile(path)
		if err != nil {
			continue
		}
		if profiles, ok := asMap(yamlMap(data["agent"])["profiles"]); ok {
			if _, declared := profiles[name]; declared {
				return path
			}
		}
	}
	return ""
}

// profileChanges is what a dashboard save changes on a profile, as
// settings keys: each field the form edits whose value differs from the
// running profile's, with its new value (nil removes the key). A field the
// save leaves as it was keeps whatever its file holds, so the save never
// writes back a value another layer supplies or one the running config has
// not caught up with. For a new profile, existing is the zero profile.
func profileChanges(existing, next config.AgentProfile) map[string]any {
	changes := map[string]any{}
	text := func(key, was, now string) {
		if was, now = strings.TrimSpace(was), strings.TrimSpace(now); was == now {
			return
		}
		if now == "" {
			changes[key] = nil
		} else {
			changes[key] = now
		}
	}
	text("command", existing.Command, next.Command)
	text("prompt", existing.Prompt, next.Prompt)
	text("soul_file", existing.SoulFile, next.SoulFile)
	text("instructions_file", existing.InstructionsFile, next.InstructionsFile)
	text("backend", existing.Backend, next.Backend)
	text("create_issue_state", existing.CreateIssueState, next.CreateIssueState)
	text("model_server", existing.ModelServer, next.ModelServer)
	if was, now := config.ProfileEnabled(existing), config.ProfileEnabled(next); was != now {
		if now {
			changes["enabled"] = nil // the default
		} else {
			changes["enabled"] = false
		}
	}
	if !slices.Equal(existing.AllowedActions, next.AllowedActions) {
		if len(next.AllowedActions) == 0 {
			changes["allowed_actions"] = nil
		} else {
			actions := make([]any, 0, len(next.AllowedActions))
			for _, a := range next.AllowedActions {
				actions = append(actions, a)
			}
			changes["allowed_actions"] = actions
		}
	}
	return changes
}

// withProfileChanges is a profile's settings entry (base, from
// projectProfileSet; nil for a new one) with changes applied.
func withProfileChanges(base any, changes map[string]any) map[string]any {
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
	return entry
}
