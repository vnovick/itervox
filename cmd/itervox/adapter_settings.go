package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"

	"github.com/vnovick/itervox/internal/automationconfig"
	"github.com/vnovick/itervox/internal/config"
	"github.com/vnovick/itervox/internal/orchestrator"
	"github.com/vnovick/itervox/internal/server"
	"github.com/vnovick/itervox/internal/tracker"
)

// adapter_settings.go houses the settings/config-mutating methods of
// orchestratorAdapter. Extracted from main.go (G-12, gaps_280426_2) so the
// entry-point file stays under its size-budget cap. All methods follow the
// persist-then-mutate convention enforced by adapter_convention_test.go, and
// every setter that writes its settings holds beginSettingsSave for the whole
// write-then-apply so the files and memory cannot diverge (V4).
//
// Where a save goes (#129, #239): keys in the layered sections (agent,
// automations, dependencies, hooks, hub, polling, server, tracker, workspace)
// go to the settings file through persistSettings, which also moves the key
// out of WORKFLOW.md. Only the file-backed profiles stay in WORKFLOW.md.

// SetWorkers persists agent.max_concurrent_agents FIRST, then
// applies the change to the orchestrator. Persist-then-mutate matches the
// convention used by every other setter in this adapter (UpsertProfile,
// SetAutomations, etc.) — without it, an HTTP 200 could be returned while
// the WORKFLOW.md write silently failed, and the value would revert at the
// next daemon restart, confusing the user.
func (a *orchestratorAdapter) SetWorkers(n int) error {
	unlock, lockErr := a.beginSettingsSave()
	if lockErr != nil {
		return lockErr
	}
	defer unlock()
	clamped := max(1, min(n, 50))
	if err := persistMaxWorkers(a.workflowPath, clamped); err != nil {
		return fmt.Errorf("persist max_concurrent_agents: %w", err)
	}
	a.orch.SetMaxWorkers(clamped)
	return nil
}

func (a *orchestratorAdapter) BumpWorkers(delta int) (int, error) {
	unlock, lockErr := a.beginSettingsSave()
	if lockErr != nil {
		return 0, lockErr
	}
	defer unlock()
	current := a.orch.MaxWorkers()
	next := max(1, min(current+delta, 50))
	if err := persistMaxWorkers(a.workflowPath, next); err != nil {
		return 0, fmt.Errorf("persist max_concurrent_agents: %w", err)
	}
	a.orch.SetMaxWorkers(next)
	return next, nil
}

func (a *orchestratorAdapter) SetIssueProfile(identifier, profile string) {
	a.orch.SetIssueProfile(identifier, profile)
}

// ClearBackendBreaker implements server.BackendBreakerClearer (M3-close).
func (a *orchestratorAdapter) ClearBackendBreaker(backend, host string) bool {
	return a.orch.ClearBackendBreaker(backend, host)
}

// CheckIssueBackendPin implements server.IssueBackendPinChecker (CORE-056).
func (a *orchestratorAdapter) CheckIssueBackendPin(identifier, backend string) error {
	return a.orch.CheckIssueBackendPin(identifier, backend)
}

func (a *orchestratorAdapter) SetIssueBackend(identifier, backend string) {
	a.orch.SetIssueBackend(identifier, backend)
}

// BumpCommentCount delegates to the orchestrator's per-identifier counter
// (T-6). HTTP handlers call this after a successful agent-comment action so
// the dashboard's snapshot row reflects review activity.
func (a *orchestratorAdapter) BumpCommentCount(identifier string) {
	a.orch.BumpCommentCount(identifier)
}

// TestAutomation delegates to the orchestrator's one-off test dispatcher
// (T-10). The HTTP handler invokes it on POST /api/v1/automations/{id}/test
// to fire a single run tagged TriggerType="test" without waiting for the
// rule's normal schedule.
func (a *orchestratorAdapter) TestAutomation(ctx context.Context, automationID, identifier string) error {
	return a.orch.TestAutomation(ctx, automationID, identifier)
}

func (a *orchestratorAdapter) ReviewerConfig() (string, bool) {
	return a.orch.ReviewerCfg()
}

func (a *orchestratorAdapter) SetReviewerConfig(profile string, autoReview bool) error {
	unlock, lockErr := a.beginSettingsSave()
	if lockErr != nil {
		return lockErr
	}
	defer unlock()
	prevProfile, prevAutoReview := a.orch.ReviewerCfg()
	if err := config.ValidateReviewerAutoReview(profile, autoReview); err != nil {
		return err
	}
	if err := config.ValidateReviewerProfile(a.orch.ProfilesCfg(), profile); err != nil {
		return err
	}
	if err := config.ValidateAutoClearAutoReview(a.orch.AutoClearWorkspaceCfg(), profile, autoReview); err != nil {
		return err
	}
	if err := persistReviewerConfig(a.workflowPath, profile, autoReview); err != nil {
		return err
	}
	runSettingsBeforeApply("agent.reviewer_profile/auto_review")
	if err := a.orch.SetReviewerCfg(profile, autoReview); err != nil {
		return rollbackSettingsWrite("agent.reviewer_profile/auto_review", err, func() error {
			return persistReviewerConfig(a.workflowPath, prevProfile, prevAutoReview)
		})
	}
	a.notify()
	return nil
}

func (a *orchestratorAdapter) AvailableModels() map[string][]server.ModelOption {
	models := a.orch.AvailableModelsCfg()
	result := make(map[string][]server.ModelOption, len(models))
	for backend, opts := range models {
		converted := make([]server.ModelOption, len(opts))
		for i, m := range opts {
			converted[i] = server.ModelOption{ID: m.ID, Label: m.Label}
		}
		result[backend] = converted
	}
	return result
}

func (a *orchestratorAdapter) SetAutomations(automations []server.AutomationDef) error {
	unlock, lockErr := a.beginSettingsSave()
	if lockErr != nil {
		return lockErr
	}
	defer unlock()
	// CORE-010: re-validate with the effective default command BEFORE the
	// file is patched, so a mismatching switch_to_backend is never persisted
	// even by a caller that skipped the HTTP handler's validation. cfg.Agent.Command is read-only after startup (not a cfgMu
	// field); ProfilesCfg reads the cfgMu-guarded profiles.
	compiled := automationconfig.ConfigsFromDefinitions(automations)
	if err := config.ValidateAutomationsWithDefaults(compiled, a.orch.ProfilesCfg(), a.cfg.Agent.Command); err != nil {
		return err
	}
	// #389: a rule a PR lane names cannot go (pr_lanes, load-time, would
	// fail the next load).
	if err := config.ValidatePRLanes(a.cfg.PRLanes, compiled); err != nil {
		return fmt.Errorf("%w: %v", server.ErrAutomationInPRLane, err)
	}
	// #239: automations is a layered section; the list goes to the settings
	// file and leaves WORKFLOW.md (with the legacy schedules block).
	if err := persistSettings(a.workflowPath, []setting{{Key: "automations", Value: automationsSetting(automations)}}); err != nil {
		return err
	}
	// no rollback needed: SetAutomationsCfg is infallible (slice assignment under cfgMu).
	a.orch.SetAutomationsCfg(compiled)
	a.notify()
	return nil
}

func (a *orchestratorAdapter) ClearAllWorkspaces() (err error) {
	// CORE-008: turn a panic into an error. internal/server's
	// handleClearAllWorkspaces goroutine also recovers (recoverServerGoroutine);
	// this keeps any other caller of the adapter from crashing on it too.
	defer orchestrator.RecoverGoroutine("clear-all-workspaces", "", func() {
		err = errors.New("clear workspaces: panicked (see log)")
	})
	// Clear run history (in-memory + disk) so Timeline resets.
	a.orch.ClearHistory()

	root := a.cfg.Workspace.Root
	entries, err := os.ReadDir(root)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("clear workspaces: read dir %s: %w", root, err)
	}
	var firstErr error
	for _, e := range entries {
		path := filepath.Join(root, e.Name())
		if err := os.RemoveAll(path); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

func (a *orchestratorAdapter) SetAutoClearWorkspace(enabled bool) error {
	unlock, lockErr := a.beginSettingsSave()
	if lockErr != nil {
		return lockErr
	}
	defer unlock()
	reviewerProfile, autoReview := a.orch.ReviewerCfg()
	prevEnabled := a.orch.AutoClearWorkspaceCfg()
	if err := config.ValidateAutoClearAutoReview(enabled, reviewerProfile, autoReview); err != nil {
		return err
	}
	if err := persistSettings(a.workflowPath, []setting{{Key: "workspace.auto_clear", Value: enabled}}); err != nil {
		return err
	}
	runSettingsBeforeApply("workspace.auto_clear")
	if err := a.orch.SetAutoClearWorkspaceCfg(enabled); err != nil {
		return rollbackSettingsWrite("workspace.auto_clear", err, func() error {
			return persistSettings(a.workflowPath, []setting{{Key: "workspace.auto_clear", Value: prevEnabled}})
		})
	}
	a.notify()
	return nil
}

// SetDepsAnalysisMode persists dependencies.analysis_mode to the settings file (#239) and
// then updates the running config, rolling the file back if the runtime
// update is rejected — same two-phase shape as SetAutoClearWorkspace.
func (a *orchestratorAdapter) SetDepsAnalysisMode(mode string) error {
	unlock, lockErr := a.beginSettingsSave()
	if lockErr != nil {
		return lockErr
	}
	defer unlock()
	if err := config.ValidateDepsAnalysisMode(mode); err != nil {
		return err
	}
	prev := a.orch.DepsAnalysisModeCfg()
	if err := persistDepsAnalysisMode(a.workflowPath, mode); err != nil {
		return err
	}
	if err := a.orch.SetDepsAnalysisModeCfg(mode); err != nil {
		return rollbackSettingsWrite("dependencies.analysis_mode", err, func() error {
			return persistDepsAnalysisMode(a.workflowPath, prev)
		})
	}
	a.notify()
	return nil
}

func (a *orchestratorAdapter) UpdateTrackerStates(active, terminal []string, completion string) error {
	unlock, lockErr := a.beginSettingsSave()
	if lockErr != nil {
		return lockErr
	}
	defer unlock()
	if err := persistTrackerStates(a.workflowPath, active, terminal, completion); err != nil {
		return err
	}
	// no rollback needed: SetTrackerStatesCfg is infallible (3 field assignments under cfgMu).
	a.orch.SetTrackerStatesCfg(active, terminal, completion)
	// CORE-160: the tracker client's own copies (linear/github/memory), so the
	// next poll uses the new lists without a reload.
	if setter, ok := a.tr.(tracker.StateListSetter); ok {
		setter.SetStateLists(active, terminal)
	}
	a.notify()
	return nil
}

func (a *orchestratorAdapter) AddSSHHost(host, description string) error {
	unlock, lockErr := a.beginSettingsSave()
	if lockErr != nil {
		return lockErr
	}
	defer unlock()
	hosts, descs := a.orch.SSHHostsCfg()
	if descs == nil {
		descs = make(map[string]string)
	}
	if !slices.Contains(hosts, host) {
		hosts = append(hosts, host)
	}
	if description == "" {
		delete(descs, host)
	} else {
		descs[host] = description
	}
	// T-30/T-40: one atomic write covering both `ssh_hosts` and
	// `ssh_host_descriptions`. The previous two-Patch* sequence had a torn-write
	// window on SIGKILL between the two writes.
	if err := persistSSHHosts(a.workflowPath, hosts, descs); err != nil {
		return err
	}
	// no rollback needed: AddSSHHostCfg is infallible (slice append + map assignment under cfgMu).
	a.orch.AddSSHHostCfg(host, description)
	a.notify()
	return nil
}

func (a *orchestratorAdapter) RemoveSSHHost(host string) error {
	unlock, lockErr := a.beginSettingsSave()
	if lockErr != nil {
		return lockErr
	}
	defer unlock()
	hosts, descs := a.orch.SSHHostsCfg()
	nextHosts := make([]string, 0, len(hosts))
	for _, existing := range hosts {
		if existing != host {
			nextHosts = append(nextHosts, existing)
		}
	}
	delete(descs, host)
	// T-30/T-40: atomic cascade — same rationale as AddSSHHost above.
	if err := persistSSHHosts(a.workflowPath, nextHosts, descs); err != nil {
		return err
	}
	// no rollback needed: RemoveSSHHostCfg is infallible (slice rebuild + map delete under cfgMu).
	a.orch.RemoveSSHHostCfg(host)
	a.notify()
	return nil
}

func (a *orchestratorAdapter) SetDispatchStrategy(strategy string) error {
	unlock, lockErr := a.beginSettingsSave()
	if lockErr != nil {
		return lockErr
	}
	defer unlock()
	if err := persistSettings(a.workflowPath, []setting{{Key: "agent.dispatch_strategy", Value: strategy}}); err != nil {
		return err
	}
	// no rollback needed: SetDispatchStrategyCfg is infallible (string assignment under cfgMu).
	a.orch.SetDispatchStrategyCfg(strategy)
	a.notify()
	return nil
}

func (a *orchestratorAdapter) ProvideInput(identifier, message string) error {
	return mapIssueControlErr(a.orch.ProvideInput(identifier, message))
}

// ProvideInputVia implements server.InputViaProvider (#230): a human reply
// that arrived through Slack.
func (a *orchestratorAdapter) ProvideInputVia(identifier, message, via string) error {
	return mapIssueControlErr(a.orch.ProvideInputVia(identifier, message, via))
}

func (a *orchestratorAdapter) DismissInput(identifier string) error {
	return mapIssueControlErr(a.orch.DismissInput(identifier))
}

func (a *orchestratorAdapter) SetDepsOverride(identifier string, enabled bool) bool {
	return a.orch.SetDepsOverride(identifier, enabled)
}

func (a *orchestratorAdapter) SetInlineInput(enabled bool) error {
	unlock, lockErr := a.beginSettingsSave()
	if lockErr != nil {
		return lockErr
	}
	defer unlock()
	if err := persistSettings(a.workflowPath, []setting{{Key: "agent.inline_input", Value: enabled}}); err != nil {
		return err
	}
	a.orch.SetInlineInputCfg(enabled)
	a.notify()
	return nil
}
