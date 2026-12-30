package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"github.com/vnovick/itervox/internal/config"
	"github.com/vnovick/itervox/internal/orchestrator"
	"github.com/vnovick/itervox/internal/server"
	"github.com/vnovick/itervox/internal/skills"
)

// initSkillsCache builds the in-memory skills cache and runs the first scan
// synchronously so the dashboard can serve a populated inventory on the very
// first /api/v1/skills/inventory request.
func (a *orchestratorAdapter) initSkillsCache() {
	a.skillsCache = skills.NewCache()
	if err := a.refreshSkillsInventory(context.Background()); err != nil {
		slog.Warn("skills: initial scan failed; serving empty inventory", "err", err)
	}
}

// projectAndHome resolves the (projectDir, homeDir) pair the scanners use.
// Project dir is derived from the WORKFLOW.md path; home dir falls back to
// "" if it can't be determined.
func (a *orchestratorAdapter) projectAndHome() (string, string) {
	projectDir := ""
	if a.workflowPath != "" {
		projectDir = filepath.Dir(a.workflowPath)
	}
	homeDir, err := os.UserHomeDir()
	if err != nil {
		homeDir = ""
	}
	return projectDir, homeDir
}

func (a *orchestratorAdapter) refreshSkillsInventory(ctx context.Context) error {
	if a.skillsCache == nil {
		a.skillsCache = skills.NewCache()
	}
	projectDir, homeDir := a.projectAndHome()
	scanFn := func() (*skills.Inventory, error) {
		return skills.Scan(projectDir, homeDir, skills.ScanOptions{})
	}
	tracked := skills.TrackedPathsFor(projectDir, homeDir)
	_ = ctx // reserved for future cancellable scans
	return a.skillsCache.Refresh(scanFn, tracked)
}

// --- server.SkillsClient implementation ---

func (a *orchestratorAdapter) Inventory() *skills.Inventory {
	if a.skillsCache == nil {
		return nil
	}
	return a.skillsCache.Get()
}

func (a *orchestratorAdapter) RefreshInventory(ctx context.Context) error {
	return a.refreshSkillsInventory(ctx)
}

func (a *orchestratorAdapter) Issues() []skills.InventoryIssue {
	inv := a.Inventory()
	if inv == nil {
		return nil
	}
	return skills.Analyze(inv, a.skillsAnalyzeInputs())
}

func (a *orchestratorAdapter) skillsAnalyzeInputs() skills.AnalyzeInputs {
	// Agent.Profiles and Agent.SSHHosts are cfgMu-guarded with live writers:
	// read them through the orchestrator's locked accessors whenever one
	// exists; a.cfg is the no-orchestrator (tests) fallback only.
	profiles := a.cfg.Agent.Profiles
	sshHosts := a.cfg.Agent.SSHHosts
	var recentlyActive map[string]struct{}
	if a.orch != nil {
		profiles = a.orch.ProfilesCfg()
		sshHosts, _ = a.orch.SSHHostsCfg()
		recentlyActive = recentlyActiveProfilesFromState(a.orch.RunHistory(), a.orch.Snapshot())
	}
	return skills.AnalyzeInputs{
		Profiles:               profiles,
		RecentlyActiveProfiles: recentlyActive,
		SSHHosts:               sshHosts,
		BackendDefaults:        a.refBackendDefaults(),
	}
}

func recentlyActiveProfilesFromState(history []orchestrator.CompletedRun, snap orchestrator.State) map[string]struct{} {
	hasRuntimeEvidence := len(history) > 0 ||
		len(snap.Running) > 0 ||
		len(snap.InputRequiredIssues) > 0 ||
		len(snap.PendingInputResumes) > 0 ||
		len(snap.PausedSessions) > 0
	if !hasRuntimeEvidence {
		return nil
	}
	active := make(map[string]struct{})
	add := func(name string) {
		name = strings.TrimSpace(name)
		if name != "" {
			active[name] = struct{}{}
		}
	}
	for _, run := range history {
		add(run.ProfileName)
	}
	for _, entry := range snap.Running {
		if entry != nil {
			add(entry.ProfileName)
		}
	}
	for _, entry := range snap.InputRequiredIssues {
		if entry != nil {
			add(entry.ProfileName)
		}
	}
	for _, entry := range snap.PendingInputResumes {
		if entry != nil {
			add(entry.ProfileName)
		}
	}
	for _, entry := range snap.PausedSessions {
		if entry != nil {
			add(entry.ProfileName)
		}
	}
	if len(active) == 0 {
		return nil
	}
	return active
}

// Analytics builds an AnalyticsSnapshot from the cached inventory + best-effort
// runtime evidence (T-100, T-102). Phase-2: runtime is parsed lazily on each
// call to keep the adapter simple. If this becomes hot, cache the runtime
// snapshot in a sibling struct alongside `skillsCache`.
func (a *orchestratorAdapter) Analytics() *skills.AnalyticsSnapshot {
	inv := a.Inventory()
	if inv == nil {
		return nil
	}
	_, homeDir := a.projectAndHome()
	// Derive THIS project's logs dir rather than the bare ~/.itervox/logs.
	//
	// That shared path is no longer where the daemon writes: logs are now
	// namespaced per project, so reading the bare base returned either
	// nothing or another project's leftovers — silently wrong analytics
	// rather than an error. defaultLogsDir applies the same derivation the
	// daemon used.
	//
	// a.logsDir is the directory the daemon actually writes to, with any
	// --logs-dir already applied, so it wins whenever it is set. The
	// derivations below are the fallback for callers that never threaded it
	// (tests, and any run without a log file); defaultLogsDir applies the
	// same per-project derivation the daemon uses.
	logsDir := a.logsDir
	if logsDir == "" {
		if a.workflowPath != "" {
			logsDir = defaultLogsDir(a.workflowPath)
		} else if homeDir != "" {
			logsDir = filepath.Join(homeDir, ".itervox", "logs")
		}
	}
	claudeRT, _ := skills.ParseClaudeRuntime(logsDir, 25)
	codexRT, _ := skills.ParseCodexRuntime(homeDir, 25)
	merged := skills.MergeRuntimeSnapshots(claudeRT, codexRT)
	// ProfilesCfg reads under cfgMu. The a.cfg fallback is only for the
	// no-orchestrator case (tests): Agent.Profiles is on the cfgMu allowlist
	// and has a live runtime writer, so reading it directly whenever an
	// orchestrator exists would race the settings handler.
	profilesCfg := a.cfg.Agent.Profiles
	if a.orch != nil {
		profilesCfg = a.orch.ProfilesCfg()
	}
	profiles := make([]string, 0, len(profilesCfg))
	for name := range profilesCfg {
		profiles = append(profiles, name)
	}
	return skills.BuildAnalytics(inv, merged, profiles)
}

// AnalyticsRecommendations runs the T-101 recommendation engine over the
// current Analytics + Inventory blend.
func (a *orchestratorAdapter) AnalyticsRecommendations() []skills.Recommendation {
	snap := a.Analytics()
	inv := a.Inventory()
	if snap == nil || inv == nil {
		return nil
	}
	return skills.RecommendAnalytics(snap, inv)
}

// ApplyFix implements server.SkillsClient.ApplyFix.
//
// Phase-1 supports a focused subset:
//   - "edit-yaml" with target "agent.profiles.<name>.enabled" → disables the
//     profile by calling UpsertProfile with Enabled=false (which saves the
//     profiles to the settings file, like the Agents page).
//     Used by UNUSED_PROFILE (T-96).
//
// "remove-mcp" (DUPLICATE_MCP) is intentionally rejected here for stale
// clients or manually-crafted requests: editing the user's settings.json from
// the daemon is high-risk. The analyzer keeps DUPLICATE_MCP advisory-only so
// the dashboard shows guidance without an automatic mutation path. Automatic
// removal will land only once four safety guards are in place — file locking
// against concurrent edits, a backup of the prior settings.json, a structured
// edit that preserves comments and ordering, and a per-call confirm — none
// of which exist today.
func (a *orchestratorAdapter) ApplyFix(_ context.Context, issueID string, fix skills.Fix) error {
	switch fix.Action {
	case "edit-yaml":
		const prefix = "agent.profiles."
		const suffix = ".enabled"
		if !strings.HasPrefix(fix.Target, prefix) || !strings.HasSuffix(fix.Target, suffix) {
			return fmt.Errorf("skills.ApplyFix: unsupported edit-yaml target %q for issue %s", fix.Target, issueID)
		}
		profileName := strings.TrimSuffix(strings.TrimPrefix(fix.Target, prefix), suffix)
		profiles := a.cfg.Agent.Profiles
		if a.orch != nil {
			profiles = a.orch.ProfilesCfg()
		}
		current, ok := profiles[profileName]
		if !ok {
			return fmt.Errorf("skills.ApplyFix: profile %q does not exist", profileName)
		}
		def := serverProfileFromConfig(current)
		def.Enabled = false
		return a.UpsertProfile(profileName, def, profileName)
	case "remove-mcp":
		return fmt.Errorf("skills.ApplyFix: %s 'remove-mcp' is intentionally deferred — edit settings.json by hand (automatic removal needs file locking + backup + structured edit + per-call confirm before it is safe)", issueID)
	default:
		return fmt.Errorf("skills.ApplyFix: unknown action %q for issue %s", fix.Action, issueID)
	}
}

func serverProfileFromConfig(p config.AgentProfile) server.ProfileDef {
	return profileDefFromConfig(p)
}

// refBackendDefaults are the workflow-level runner settings a profile
// inherits. agent.command / agent.backend are read-only after startup (not
// in the cfgMu allowlist).
func (a *orchestratorAdapter) refBackendDefaults() skills.RefBackendDefaults {
	return skills.RefBackendDefaults{Command: a.cfg.Agent.Command, Backend: a.cfg.Agent.Backend}
}

// CheckPromptRefs runs the doctor reference validator over one draft
// prompt (#123). The draft's command/backend resolve the backend exactly as
// skills.ProfileBackend does for saved profiles.
func (a *orchestratorAdapter) CheckPromptRefs(req server.PromptRefCheckRequest) (server.PromptRefCheck, bool) {
	inv := a.Inventory()
	if inv == nil {
		return server.PromptRefCheck{}, false
	}
	sshHosts := a.cfg.Agent.SSHHosts
	if a.orch != nil {
		sshHosts, _ = a.orch.SSHHostsCfg()
	}
	backend := skills.ProfileBackend(config.AgentProfile{Command: req.Command, Backend: req.Backend}, a.refBackendDefaults())
	profile := strings.TrimSpace(req.Profile)
	if profile == "" {
		profile = "new profile"
	}
	return server.PromptRefCheck{
		Backend:  backend,
		SSHHosts: sshHosts,
		Findings: skills.CheckPromptRefs(inv, profile, backend, req.Text, sshHosts),
	}, true
}

// ProfileBackends maps each configured profile to its backend, plus the
// workflow default under "" (#123).
func (a *orchestratorAdapter) ProfileBackends() map[string]string {
	profiles := a.cfg.Agent.Profiles
	if a.orch != nil {
		profiles = a.orch.ProfilesCfg()
	}
	defaults := a.refBackendDefaults()
	out := make(map[string]string, len(profiles)+1)
	out[""] = skills.ProfileBackend(config.AgentProfile{}, defaults)
	for name, p := range profiles {
		out[name] = skills.ProfileBackend(p, defaults)
	}
	return out
}
