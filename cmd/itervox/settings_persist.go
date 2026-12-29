package main

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"sync/atomic"

	"github.com/vnovick/itervox/internal/atomicfs"
	"github.com/vnovick/itervox/internal/config"
	"github.com/vnovick/itervox/internal/workflow"
)

// setting is one layered key a settings save writes.
type setting = config.SettingAssignment

// persistSettings is the one persistence step of a dashboard/TUI save of
// layered settings (#129, #239: every config.LayeredSections key — agent,
// automations, dependencies, hooks, hub, polling, server, tracker,
// workspace). Every key goes to one settings file with config.SetSettings,
// which keeps the file's comments and creates it when missing: the
// project-local file (.itervox/settings.local.jsonc) when it already sets one
// of the keys — the layer the operator chose for them, which a project-file
// value would not override — else the PROJECT settings file,
// .itervox/settings.jsonc next to WORKFLOW.md (settingsSaveLayer). The same
// save then removes each key, and its deprecated alias spelling, from
// WORKFLOW.md's front matter: the settings file wins over it (#239), so a
// copy left there would only be reported as a conflict. extra mutators (the
// profiles block) ride in that same single WORKFLOW.md write.
//
// The two files move together: JSONC first, then WORKFLOW.md. When the
// WORKFLOW.md step fails, the JSONC file is put back to its previous bytes,
// or removed (with the .itervox directory, if this save created it and it is
// empty) when it did not exist. A restore that fails is logged at ERROR and
// returned alongside the WORKFLOW.md error. Callers change memory only after
// this returns nil, so a failed save leaves memory untouched.
//
// Neither write reloads the daemon (CORE-116, #245). The watcher watches
// WORKFLOW.md and the settings files, and both writes are registered
// self-writes (the settings file by config.SetSettings, the key removal by
// the workflow patcher); when no key is present in WORKFLOW.md and there is
// no extra mutator, nothing is written to it at all. A later reload (an
// operator edit of either file) re-reads the settings layers through
// config.Load, so the saved value survives it.
//
// The caller holds beginSettingsSave, which serializes it against every
// other save and fences it against a reload.
func persistSettings(workflowPath string, settings []setting, extra ...workflow.Mutator) error {
	return persistLayer(workflowPath, settingsSaveLayer(workflowPath, settings),
		func(path string) error { return config.SetSettings(path, settings...) }, nil, settingsRemoveKeys(settings), extra...)
}

// settingsRemoveKeys are the WORKFLOW.md keys a save of settings takes out
// of the front matter: each key, and for automations the legacy schedules
// spelling they replace.
func settingsRemoveKeys(settings []setting) []string {
	remove := make([]string, 0, len(settings)+1)
	for _, s := range settings {
		remove = append(remove, s.Key)
	}
	for _, s := range settings {
		if s.Key == "automations" {
			remove = append(remove, "schedules")
		}
	}
	return remove
}

// persistSettingsSplit is persistSettings for a save part of which always
// goes to the project settings file: pinned (a profile save's
// agent.profiles — profiles are the team's, so they never land in the
// gitignored local file just because it sets one of their keys), while
// rest goes to the file settingsSaveLayer picks for it. When that is the
// local file, it is written first and put back if the project file or the
// WORKFLOW.md step fails; WORKFLOW.md loses every key of the save in one
// write.
func persistSettingsSplit(workflowPath string, pinned, rest []setting) error {
	project := config.ProjectSettingsPath(workflowPath)
	all := append(slices.Clone(pinned), rest...)
	remove := settingsRemoveKeys(all)
	other := project
	if len(rest) > 0 {
		other = settingsSaveLayer(workflowPath, rest)
	}
	if other == project {
		return persistLayer(workflowPath, project, func(path string) error { return config.SetSettings(path, all...) }, nil, remove)
	}
	state, err := captureSettingsFile(other)
	if err != nil {
		return err
	}
	if err := config.SetSettings(other, rest...); err != nil {
		return err // written once, atomically: nothing changed
	}
	if err := persistLayer(workflowPath, project, func(path string) error { return config.SetSettings(path, pinned...) }, nil, remove); err != nil {
		if rbErr := state.restore(); rbErr != nil {
			return fmt.Errorf("%w; restoring %s also failed: %w", err, other, rbErr)
		}
		return err
	}
	return nil
}

// settingsFileState is a settings layer file as a save found it, so the
// save can put it back (restoreProjectSettings) when a later step fails.
type settingsFileState struct {
	path                string
	before              []byte
	existed, dirExisted bool
}

func captureSettingsFile(path string) (settingsFileState, error) {
	_, statErr := os.Stat(filepath.Dir(path))
	before, readErr := os.ReadFile(path)
	if readErr != nil && !errors.Is(readErr, os.ErrNotExist) {
		return settingsFileState{}, fmt.Errorf("settings: read %s: %w", path, readErr)
	}
	return settingsFileState{path: path, before: before, existed: readErr == nil, dirExisted: statErr == nil}, nil
}

func (s settingsFileState) restore() error {
	return restoreProjectSettings(s.path, s.before, s.existed, s.dirExisted)
}

// settingsSaveLayer is the file a dashboard/TUI save of settings writes: the
// project-local file when it already sets one of their keys, else the project
// file. A local file that does not parse is left alone (the project file is
// written, and the load reports the broken file).
func settingsSaveLayer(workflowPath string, settings []setting) string {
	local := config.LocalSettingsPath(workflowPath)
	if data, err := config.ReadSettingsFile(local); err == nil && data != nil {
		for _, s := range settings {
			if config.SettingsDataSets(data, s.Key) {
				return local
			}
		}
	}
	return config.ProjectSettingsPath(workflowPath)
}

// persistLayer is persistSettings for any settings layer file (#158): write
// changes the file at jsonc (SetSettings, or the JSON view's text), check —
// when not nil — runs after that write and refuses it (the file is put back)
// by returning an error, and then each key in remove, with its alias
// spelling, is removed from WORKFLOW.md together with the extra mutators. A
// nil remove with no extra mutators leaves WORKFLOW.md alone (a user-layer
// save never edits the project's workflow).
func persistLayer(workflowPath, jsonc string, write func(path string) error, check func() error, remove []string, extra ...workflow.Mutator) error {
	state, err := captureSettingsFile(jsonc)
	if err != nil {
		return err
	}
	if err := write(jsonc); err != nil {
		return err // both writers write once, atomically: nothing changed
	}
	if check != nil {
		if err := check(); err != nil {
			if rbErr := state.restore(); rbErr != nil {
				return fmt.Errorf("%w; restoring %s also failed: %w", err, jsonc, rbErr)
			}
			return err
		}
	}
	if len(remove) == 0 && len(extra) == 0 {
		return nil
	}

	keys := make([]string, 0, 2*len(remove))
	for _, k := range remove {
		keys = append(keys, k)
		if alt, ok := config.SettingAlias(k); ok {
			keys = append(keys, alt)
		}
	}
	wfErr := runSettingsWorkflowStep(workflowPath)
	if wfErr == nil {
		wfErr = workflow.RemoveFrontMatterKeys(workflowPath, keys, extra...)
	}
	if wfErr == nil {
		return nil
	}
	if rbErr := state.restore(); rbErr != nil {
		slog.Error("settings: WORKFLOW.md write failed and restoring the settings file also failed; "+
			"the settings file holds a value the running config does not until the next reload",
			"path", jsonc, "workflow_error", wfErr, "restore_error", rbErr)
		return fmt.Errorf("%w; restoring %s also failed: %w", wfErr, jsonc, rbErr)
	}
	return wfErr
}

// restoreProjectSettings puts a settings layer file back the way
// persistLayer found it. The restore is registered as this process's own
// write (#245), like the save it undoes, so the watcher reloads for neither.
// It is registered from the bytes on disk just before the restore: if those
// are not what the save wrote (something else wrote the file in between),
// the chain breaks and the watcher reloads, which is the safe outcome.
func restoreProjectSettings(path string, before []byte, existed, dirExisted bool) error {
	cur, curErr := os.ReadFile(path)
	if existed {
		if err := atomicfs.WriteFile(path, before, 0o644); err != nil {
			return err
		}
		workflow.RecordSelfWrite(path, cur, curErr == nil, before, true)
		return nil
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	workflow.RecordSelfWrite(path, cur, curErr == nil, nil, false)
	if !dirExisted {
		_ = os.Remove(filepath.Dir(path)) // only if empty; a leftover empty dir is harmless
	}
	return nil
}

// settingsWorkflowStep runs just before persistSettings' WORKFLOW.md write,
// with the workflow path. A no-op in production; tests use it to fail that
// step (root ignores permission bits, so chmod cannot) and reach the JSONC
// restore.
var settingsWorkflowStep atomic.Pointer[func(workflowPath string) error]

func runSettingsWorkflowStep(workflowPath string) error {
	if f := settingsWorkflowStep.Load(); f != nil {
		return (*f)(workflowPath)
	}
	return nil
}
