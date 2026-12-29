package config

import (
	"fmt"
	"strings"
)

// projectOnlyKeys are settings each project decides for itself, refused in
// the user settings file (~/.itervox/settings.jsonc), whose values reach
// every project its owner runs: the guardrails, and the two session
// switches that let the dashboard type into a terminal. WORKFLOW.md and the
// project and local settings files may set them.
var projectOnlyKeys = []string{"guardrails", "sessions.terminal_write", "sessions.tmux_control"}

// CheckUserSettings refuses user settings file data (path is the file's,
// for the message) that sets a project-only key, as Load would refuse it.
// `itervox config set --user` checks with it, since outside a project
// there is no load to refuse the change.
func CheckUserSettings(path string, data map[string]any) error {
	return checkProjectOnlyKeys([]settingsLayer{{name: LayerUser, path: path, data: data}})
}

// checkProjectOnlyKeys refuses a user settings layer that sets a
// projectOnlyKeys entry (or a key below one).
func checkProjectOnlyKeys(layers []settingsLayer) error {
	for _, l := range layers {
		if l.name != LayerUser {
			continue
		}
		for _, k := range projectOnlyKeys {
			if setsNonEmpty(l.data, k) {
				return fmt.Errorf("config: %s cannot be set in the user settings file %s: its values apply to every project; set it in the project's %s or .itervox/settings.local.jsonc", k, l.path, FrontMatterMovesTo)
			}
		}
	}
	return nil
}

// setsNonEmpty is layerSets without an empty section: `"guardrails": {}`,
// which an unset of a section's last key leaves behind, sets nothing.
func setsNonEmpty(data map[string]any, key string) bool {
	if !layerSets(data, key) {
		return false
	}
	var cur any = data
	for _, part := range strings.Split(key, ".") {
		m, ok := cur.(map[string]any)
		if !ok {
			return true // a value that is not a section, at a parent
		}
		if cur, ok = m[part]; !ok {
			return true
		}
	}
	return !emptySetting(cur)
}

func emptySetting(v any) bool {
	m, ok := v.(map[string]any)
	if !ok {
		return v == nil
	}
	for _, e := range m {
		if !emptySetting(e) {
			return false
		}
	}
	return true
}
