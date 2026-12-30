package main

import (
	"fmt"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"strings"

	"github.com/vnovick/itervox/internal/atomicfs"
	"github.com/vnovick/itervox/internal/config"
	"github.com/vnovick/itervox/internal/server"
)

func (a *orchestratorAdapter) ProfileDefs() map[string]server.ProfileDef {
	profiles := a.orch.ProfilesCfg()
	defs := make(map[string]server.ProfileDef, len(profiles))
	for name, p := range profiles {
		defs[name] = profileDefFromConfig(p)
	}
	return defs
}

// DefaultAgentCommand returns agent.command, read-only after startup (not a
// cfgMu field), for the dashboard's automation validation (CORE-010).
func (a *orchestratorAdapter) DefaultAgentCommand() string { return a.cfg.Agent.Command }

func (a *orchestratorAdapter) UpsertProfile(name string, def server.ProfileDef, originalName string) error {
	unlock, lockErr := a.beginSettingsSave()
	if lockErr != nil {
		return lockErr
	}
	defer unlock()
	currentProfiles := a.orch.ProfilesCfg()
	if currentProfiles == nil {
		currentProfiles = make(map[string]config.AgentProfile)
	}
	if err := refusePackProfileEdit(currentProfiles, name, originalName); err != nil {
		return err
	}
	renamingProfile := originalName != "" && originalName != name
	if originalName != "" && originalName != name {
		if _, exists := currentProfiles[name]; exists {
			return fmt.Errorf("profile %q already exists", name)
		}
	} else if _, exists := currentProfiles[name]; exists && originalName == "" {
		return fmt.Errorf("profile %q already exists", name)
	}
	// The save writes the project settings file only (profiles_project.go):
	// a profile the local or user file declares would stay set there, and
	// one neither WORKFLOW.md nor the project file holds any more (a change
	// waiting for a restart) would come back as a partial entry.
	project, err := projectProfileSet(a.workflowPath)
	if err != nil {
		return err
	}
	if renamingProfile {
		if path := profileSetOutsideProject(a.workflowPath, originalName); path != "" {
			return fmt.Errorf("profile %q is also set in %s; rename or remove it there first", originalName, path)
		}
	}
	if source := originalName; source != "" && project[source] == nil {
		if path := profileSetOutsideProject(a.workflowPath, source); path != "" {
			return fmt.Errorf("profile %q is set in %s, not in the project's settings; edit it there", source, path)
		}
		return fmt.Errorf("profile %q is no longer in WORKFLOW.md or %s (a change there applies at the next restart); restart itervox, then edit it", source, config.ProjectSettingsPath(a.workflowPath))
	}
	finalProfiles := make(map[string]config.AgentProfile, len(currentProfiles)+1)
	maps.Copy(finalProfiles, currentProfiles)
	if originalName != "" && originalName != name {
		delete(finalProfiles, originalName)
	}
	existingProfile := config.AgentProfile{}
	if originalName != "" {
		existingProfile = currentProfiles[originalName]
	} else {
		existingProfile = currentProfiles[name]
	}
	soulFile := strings.TrimSpace(def.SoulFile)
	instructionsFile := strings.TrimSpace(def.InstructionsFile)
	if originalName == "" || originalName == name {
		if soulFile == "" {
			soulFile = existingProfile.SoulFile
		}
		if instructionsFile == "" {
			instructionsFile = existingProfile.InstructionsFile
		}
	}
	soul := existingProfile.Soul
	if originalName == "" || def.SoulSet {
		soul = def.Soul
	}
	instructions := existingProfile.Instructions
	if originalName == "" || def.InstructionsSet {
		instructions = def.Instructions
	}
	if !def.InstructionsSet && instructions == "" {
		instructions = def.Prompt
	}
	nextProfile := config.AgentProfile{
		Command:          strings.TrimSpace(def.Command),
		Prompt:           def.Prompt,
		SoulFile:         soulFile,
		InstructionsFile: instructionsFile,
		Soul:             soul,
		Instructions:     instructions,
		Backend:          def.Backend,
		Enabled:          func() *bool { enabled := def.Enabled; return &enabled }(),
		AllowedActions:   config.NormalizeAllowedActions(def.AllowedActions),
		CreateIssueState: strings.TrimSpace(def.CreateIssueState),
		// Not edited by the dashboard: carried over from the saved profile
		// so a dashboard save does not strip them from WORKFLOW.md.
		PermissionMode: existingProfile.PermissionMode,
		// The quota pool (backend_fallback lanes) is load-time only; one
		// derived from model_server is derived again below, over the whole
		// set (AssignModelServerPools).
		Pool:              existingProfile.Pool,
		PoolAuto:          existingProfile.PoolAuto,
		ModelServer:       existingProfile.ModelServer,
		ModelServerName:   existingProfile.ModelServerName, // load-time, carried over
		ReadTimeoutMs:     existingProfile.ReadTimeoutMs,   // per-profile timeouts: load-time, carried over
		TurnTimeoutMs:     existingProfile.TurnTimeoutMs,
		StallTimeoutMs:    existingProfile.StallTimeoutMs,
		RequireEvidence:   existingProfile.RequireEvidence,
		Verify:            existingProfile.Verify, // signed checks: load-time, carried over
		CreateIssueLabels: existingProfile.CreateIssueLabels,
		// #258: likewise the sandbox settings.
		Isolation:           existingProfile.Isolation,
		IsolationExtraWrite: existingProfile.IsolationExtraWrite,
		IsolationExtraDeny:  existingProfile.IsolationExtraDeny,
		// Egress (agent.egress: allowlist): load-time, carried over.
		Egress:         existingProfile.Egress,
		EgressAllow:    existingProfile.EgressAllow,
		EgressDefaults: existingProfile.EgressDefaults,
		// Patches only (push: daemon): load-time, carried over.
		Push: existingProfile.Push,
	}
	if def.ModelServerSet {
		nextProfile.ModelServer = def.ModelServer
	}
	// Resolves the model server ($VAR), checks it against the profile's
	// backend and command, and derives its pool, exactly as config.Load.
	defaultCommand := ""
	if a.cfg != nil {
		defaultCommand = a.cfg.Agent.Command // read-only after startup
	}
	if err := config.ApplyProfileModelServer(name, &nextProfile, defaultCommand); err != nil {
		return err
	}
	// The prompt files are written only once every check below has passed
	// (writeProfileFiles): a refused save leaves them as they were.
	writeProfileFiles := func() error { return nil }
	if a.cfg != nil && a.cfg.SchemaVersion >= config.LatestWorkflowSchemaVersion {
		if strings.TrimSpace(nextProfile.Instructions) == "" && strings.TrimSpace(def.Prompt) != "" {
			nextProfile.Instructions = def.Prompt
		}
		nextProfile.Prompt = ""
		nextProfile = schema2ProfilePaths(name, nextProfile)
		useStarterSoul := originalName == "" && !def.SoulSet
		useStarterInstructions := originalName == "" && !def.InstructionsSet && strings.TrimSpace(def.Prompt) == ""
		writeProfileFiles = func() error {
			written, err := ensureSchema2ProfileFiles(a.workflowPath, name, nextProfile, useStarterSoul, useStarterInstructions)
			if err == nil {
				nextProfile = written
			}
			return err
		}
	}
	finalProfiles[name] = nextProfile
	// A derived pool is named after the first profile on its server, so
	// a save (new URL, rename) can change other profiles' pools too.
	if err := config.AssignModelServerPools(finalProfiles); err != nil {
		return err
	}
	if err := a.checkProfileSetLoads(finalProfiles); err != nil {
		return err
	}
	automations := a.orch.AutomationsCfg()
	automationsChanged := false
	if renamingProfile {
		var renamed bool
		automations, renamed = renameAutomationsProfile(automations, originalName, name)
		automationsChanged = automationsChanged || renamed
	}
	if !def.Enabled {
		var disabled bool
		automations, disabled = disableAutomationsForProfile(automations, name)
		automationsChanged = automationsChanged || disabled
	}
	// Persist profiles + automations + reviewer config in ONE save
	// (persistProfileSave), then the same keys leave WORKFLOW.md (#239).
	// Previously this issued up to four sequential writes; a SIGKILL or
	// atomicfs failure between them could leave a file referencing a renamed
	// profile that the profiles had not yet been updated to declare. Only
	// what the form changed is written over the profile's file entry
	// (profileEntryFor), and each file's own references are rewritten
	// (profileRefSettings).
	source := name
	if renamingProfile {
		source = originalName
	}
	entry, err := profileEntryFor(a.workflowPath, source, project[source], existingProfile, nextProfile)
	if err != nil {
		return err
	}
	delete(project, source)
	project[name] = entry
	var projectRefs, localRefs []setting
	// A profile that was already disabled has nothing naming it (the load
	// refuses an enabled automation, reviewer or deps analyzer naming a
	// disabled profile), so only a save that turns it off disables.
	refs := profileRefs{Old: source, Disable: !def.Enabled && config.ProfileEnabled(existingProfile)}
	if renamingProfile {
		refs.New = name
	}
	changesRefs := renamingProfile || refs.Disable
	if changesRefs {
		if projectRefs, localRefs, err = profileRefSettings(a.workflowPath, refs, profileUsable(finalProfiles), a.teamProfileUsable(project, finalProfiles)); err != nil {
			return err
		}
	}
	if err := writeProfileFiles(); err != nil {
		return err
	}
	saved := finalProfiles[name] // keeps the pool AssignModelServerPools derived
	saved.Soul, saved.Instructions = nextProfile.Soul, nextProfile.Instructions
	finalProfiles[name] = saved
	if err := persistProfileSave(a.workflowPath, project, projectRefs, localRefs); err != nil {
		return err
	}
	a.orch.SetProfilesCfg(finalProfiles)
	if automationsChanged {
		a.orch.SetAutomationsCfg(automations)
	}
	if changesRefs {
		a.followSavedReferences(refs)
	}
	a.notify()
	return nil
}

// checkProfileSetLoads refuses a profile save or delete whose profile set
// the next start or reload would refuse: agent.backend_fallback checked
// against it as config.ValidateDispatch does (main.go, config_watch.go). A
// save can rename a pool derived from model_server (model-local becomes
// model-a when a profile that sorts first joins the server), or delete a
// profile, that a profile_map entry still names. agent.backend_fallback and
// agent.command are load-time (not cfgMu fields).
func (a *orchestratorAdapter) checkProfileSetLoads(profiles map[string]config.AgentProfile) error {
	return checkProfileSetLoads(a.cfg, profiles)
}

// checkProfileSetLoads is the check above for any writer of the profiles
// block (the dashboard save and delete, quickstart's `local` profile):
// config.Load does not run it, so a profile set that passes Load can still
// be refused by the next start.
func checkProfileSetLoads(cfg *config.Config, profiles map[string]config.AgentProfile) error {
	if cfg == nil {
		return nil
	}
	if err := config.ValidateAgentCommands("", profiles); err != nil {
		return fmt.Errorf("profile save refused: %w", err)
	}
	if err := config.ValidateBackendFallback(cfg.Agent.BackendFallback, profiles, cfg.Agent.Command); err != nil {
		return fmt.Errorf("profile save refused: the next start would reject the config: %w; change agent.backend_fallback first", err)
	}
	// The daemon's workspace-mode check (config.ValidateIsolationWorkspace,
	// at load): enabling a profile under isolation: process in directory
	// mode would run it sandboxed in directory mode now and stop the next
	// start. A probe of the load-time fields it reads, so the cfgMu-guarded
	// ones are not copied.
	probe := &config.Config{}
	probe.Workspace.Worktree = cfg.Workspace.Worktree
	probe.Agent.Isolation = cfg.Agent.Isolation
	probe.Agent.IsolationAllowDirectoryMode = cfg.Agent.IsolationAllowDirectoryMode
	probe.Agent.Profiles = profiles
	if err := config.ValidateIsolationWorkspace(probe); err != nil {
		return fmt.Errorf("profile save refused: the next start would reject the config: %w", err)
	}
	return nil
}

// schema2ProfilePaths is profile with its prompt files' default paths
// (.itervox/agents/<name>/SOUL.md and INSTRUCTIONS.md) where it names none.
func schema2ProfilePaths(name string, profile config.AgentProfile) config.AgentProfile {
	if strings.TrimSpace(profile.SoulFile) == "" {
		profile.SoulFile = filepath.ToSlash(filepath.Join(".itervox", "agents", name, "SOUL.md"))
	}
	if strings.TrimSpace(profile.InstructionsFile) == "" {
		profile.InstructionsFile = filepath.ToSlash(filepath.Join(".itervox", "agents", name, "INSTRUCTIONS.md"))
	}
	return profile
}

func ensureSchema2ProfileFiles(workflowPath, name string, profile config.AgentProfile, useStarterSoul, useStarterInstructions bool) (config.AgentProfile, error) {
	baseDir := filepath.Dir(workflowPath)
	if baseDir == "" {
		baseDir = "."
	}
	profile = schema2ProfilePaths(name, profile)

	soulPath := resolveProfileFilePath(baseDir, profile.SoulFile)
	instructionsPath := resolveProfileFilePath(baseDir, profile.InstructionsFile)
	if err := os.MkdirAll(filepath.Dir(soulPath), 0o755); err != nil {
		return profile, fmt.Errorf("profile %q: create profile files: %w", name, err)
	}
	if err := os.MkdirAll(filepath.Dir(instructionsPath), 0o755); err != nil {
		return profile, fmt.Errorf("profile %q: create profile files: %w", name, err)
	}
	soul := profile.Soul
	if useStarterSoul && strings.TrimSpace(soul) == "" {
		soul = initSoulContent(name)
	}
	instructions := profile.Instructions
	if useStarterInstructions && strings.TrimSpace(instructions) == "" {
		instructions = initInstructionsContent(name, profile.Command)
	}
	if err := atomicfs.WriteFile(soulPath, []byte(soul), 0o644); err != nil {
		return profile, fmt.Errorf("profile %q: write %s: %w", name, soulPath, err)
	}
	if err := atomicfs.WriteFile(instructionsPath, []byte(instructions), 0o644); err != nil {
		return profile, fmt.Errorf("profile %q: write %s: %w", name, instructionsPath, err)
	}
	profile.Soul = soul
	profile.Instructions = instructions
	return profile, nil
}

func resolveProfileFilePath(baseDir, configuredPath string) string {
	cleaned := filepath.FromSlash(strings.TrimSpace(configuredPath))
	if filepath.IsAbs(cleaned) {
		return cleaned
	}
	return filepath.Join(baseDir, cleaned)
}

// refusePackProfileEdit refuses a dashboard save or delete of a profile an
// enabled pack provides (docs/design/packs.md): its files live in the
// installed pack, which the lock pins. The operator overrides it with a
// project profile of the same name in WORKFLOW.md, or disables the pack.
func refusePackProfileEdit(profiles map[string]config.AgentProfile, names ...string) error {
	for _, n := range names {
		if p, ok := profiles[n]; ok && n != "" && p.Pack != "" {
			return fmt.Errorf("profile %q comes from the pack %s: override it with a project profile of the same name in WORKFLOW.md, or disable the pack (itervox pack disable)", n, p.Pack)
		}
	}
	return nil
}

func profileDefFromConfig(p config.AgentProfile) server.ProfileDef {
	prompt := p.Prompt
	if strings.TrimSpace(p.Instructions) != "" {
		prompt = p.Instructions
	}
	return server.ProfileDef{
		Command:          p.Command,
		Prompt:           prompt,
		Soul:             p.Soul,
		Instructions:     p.Instructions,
		SoulFile:         p.SoulFile,
		InstructionsFile: p.InstructionsFile,
		Backend:          p.Backend,
		Enabled:          config.ProfileEnabled(p),
		AllowedActions:   config.NormalizeAllowedActions(p.AllowedActions),
		CreateIssueState: p.CreateIssueState,
		ModelServer:      p.ModelServer,
	}
}

func (a *orchestratorAdapter) DeleteProfile(name string) error {
	unlock, lockErr := a.beginSettingsSave()
	if lockErr != nil {
		return lockErr
	}
	defer unlock()
	profiles := a.orch.ProfilesCfg()
	if err := refusePackProfileEdit(profiles, name, ""); err != nil {
		return err
	}
	if path := profileSetOutsideProject(a.workflowPath, name); path != "" {
		return fmt.Errorf("profile %q is set in %s; remove it there (a delete here would leave it set there)", name, path)
	}
	project, err := projectProfileSet(a.workflowPath)
	if err != nil {
		return err
	}
	delete(project, name)
	delete(profiles, name)
	// The deleted profile may have named its server's derived pool.
	if err := config.AssignModelServerPools(profiles); err != nil {
		return err
	}
	if err := a.checkProfileSetLoads(profiles); err != nil {
		return err
	}
	automations, automationsChanged := removeAutomationsForProfile(a.orch.AutomationsCfg(), name)
	// One save — see comment in UpsertProfile above for the transactional
	// rationale.
	refs := profileRefs{Old: name, Delete: true}
	projectRefs, localRefs, err := profileRefSettings(a.workflowPath, refs, profileUsable(profiles), a.teamProfileUsable(project, profiles))
	if err != nil {
		return err
	}
	if err := persistProfileSave(a.workflowPath, project, projectRefs, localRefs); err != nil {
		return err
	}
	a.orch.SetProfilesCfg(profiles)
	if automationsChanged {
		a.orch.SetAutomationsCfg(automations)
	}
	a.followSavedReferences(refs)
	a.notify()
	return nil
}

// persistProfileSave writes a profile save: agent.profiles (profiles, the
// project-level set from projectProfileSet with the save applied) and
// projectRefs to the project settings file, and localRefs — the local
// file's own references the save rewrote (profileRefSettings) — to the
// local file; WORKFLOW.md then loses what the project file now holds, in
// one write (persistProjectAndLocal).
func persistProfileSave(path string, profiles map[string]any, projectRefs, localRefs []setting) error {
	return persistProjectAndLocal(path, append([]setting{{Key: "agent.profiles", Value: profiles}}, projectRefs...), localRefs)
}

// followSavedReferences sets the running agent.reviewer_profile,
// agent.auto_review and agent.deps_analyzer_profile after a profile save
// that renamed, deleted or turned off the profile refs.Old. Each file's own
// value decides there (profileRefSettings), so the values are read back
// from the files, as the next reload loads them. Where the files do not
// load (a hand edit the watcher refused) or a value read back does not fit
// the running profiles, the running values follow the profile by name
// instead (refs.follow), which always fits them. The save is written by
// now: this never fails it.
func (a *orchestratorAdapter) followSavedReferences(refs profileRefs) {
	reviewer, autoReview := a.orch.ReviewerCfg()
	nameReviewer := refs.follow(reviewer)
	nameAuto := autoReview && nameReviewer != ""
	nameDeps := refs.follow(a.orch.DepsAnalyzerProfileCfg())
	fileReviewer, fileAuto, fileDeps := nameReviewer, nameAuto, nameDeps
	if cfg, err := config.Load(a.workflowPath); err != nil {
		slog.Warn("settings: the saved settings do not load; the running reviewer and deps analyzer follow the profile by name until the next reload", "error", err)
	} else {
		fileReviewer, fileAuto, fileDeps = cfg.Agent.ReviewerProfile, cfg.Agent.AutoReview, cfg.Agent.DepsAnalyzerProfile
	}
	if err := a.orch.SetReviewerCfg(fileReviewer, fileAuto); err != nil {
		slog.Warn("settings: the saved reviewer does not fit the running profiles; it follows the profile by name until the next reload",
			"reviewer_profile", fileReviewer, "error", err)
		if err := a.orch.SetReviewerCfg(nameReviewer, nameAuto); err != nil {
			slog.Error("settings: the running reviewer did not follow the profile save", "error", err)
		}
	}
	if err := a.orch.SetDepsAnalyzerProfileCfg(fileDeps); err != nil {
		slog.Warn("settings: the saved deps analyzer does not fit the running profiles; it follows the profile by name until the next reload",
			"deps_analyzer_profile", fileDeps, "error", err)
		if err := a.orch.SetDepsAnalyzerProfileCfg(nameDeps); err != nil {
			slog.Error("settings: the running deps analyzer did not follow the profile save", "error", err)
		}
	}
}

// teamProfileUsable reports whether a name is a profile the team has
// enabled after the save: one the project-level set declares (project:
// WORKFLOW.md's front matter and the project settings file, with the save
// applied) and does not disable there, or a pack's profile when the team's
// own settings enable the packs. A profile only this machine's local or
// user file declares is not the team's.
func (a *orchestratorAdapter) teamProfileUsable(project map[string]any, running map[string]config.AgentProfile) func(string) bool {
	teamPacks := a.cfg != nil && (a.cfg.PacksLayer == config.LayerProject || a.cfg.PacksLayer == config.LayerWorkflow) // load-time
	return func(name string) bool {
		if entry, ok := project[name]; ok && entry != nil {
			enabled, set := yamlMap(entry)["enabled"].(bool)
			return !set || enabled
		}
		p, ok := running[name]
		return ok && teamPacks && p.Pack != "" && config.ProfileEnabled(p)
	}
}

// profileUsable reports, for a profile set, whether a name is an enabled
// profile in it.
func profileUsable(profiles map[string]config.AgentProfile) func(string) bool {
	return func(name string) bool {
		p, ok := profiles[name]
		return ok && config.ProfileEnabled(p)
	}
}
