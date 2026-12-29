package config

import "fmt"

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
			if layerSets(l.data, k) {
				return fmt.Errorf("config: %s cannot be set in the user settings file %s: its values apply to every project; set it in the project's %s or .itervox/settings.local.jsonc", k, l.path, FrontMatterMovesTo)
			}
		}
	}
	return nil
}
