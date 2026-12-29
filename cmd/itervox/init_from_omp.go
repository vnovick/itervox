package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/vnovick/itervox/internal/atomicfs"
	"github.com/vnovick/itervox/internal/config"
	"github.com/vnovick/itervox/internal/playbook"
	"github.com/vnovick/itervox/internal/workflow"
	"gopkg.in/yaml.v3"
)

// ompImportOptions configures `itervox init --from-omp`.
type ompImportOptions struct {
	WorkflowPath string
	// OmpUser also reads omp's user agent dir (~/.omp/agent, honouring
	// OMP_PROFILE / PI_CODING_AGENT_DIR).
	OmpUser   bool
	Home      string
	LookupEnv func(string) (string, bool)
	DryRun    bool
	// Force lets the import write a new WORKFLOW.md.bak over a stale one,
	// after moving the stale one aside to a timestamped name. With
	// --from-omp it never re-scaffolds an existing WORKFLOW.md.
	Force bool
	// KeepDefault (--keep-default) leaves the project's default agent
	// (agent.command / agent.backend) as it is and adds an omp-worker
	// profile instead of making omp the default.
	KeepDefault bool
	// Fresh: WORKFLOW.md was just scaffolded by this init, so no backup is
	// kept.
	Fresh bool
	// Planned is the project a dry run of a fresh init would scaffold (no
	// WORKFLOW.md exists yet); nil reads the existing project.
	Planned *ompTargetState
}

const ompCmd = "itervox init --from-omp"

// initFromOmp imports an Oh My Pi (omp) configuration into the itervox
// project of opts.WorkflowPath: the default agent becomes omp (unless
// KeepDefault), omp agents become profiles, model roles set their models,
// commands become playbooks, the approval mode becomes a permission mode and
// restricted folders join the human lane. Existing profiles and playbooks
// are never overwritten. With DryRun it prints the plan and writes nothing.
func initFromOmp(opts ompImportOptions, out io.Writer) error {
	projectRoot := filepath.Dir(opts.WorkflowPath)
	userDir := ""
	if opts.OmpUser {
		if opts.Home == "" {
			// ompUserAgentDir has nothing to resolve against; importing the
			// project layer alone would drop what --omp-user asked for.
			return errors.New("--omp-user: the home directory could not be resolved (is $HOME set?)")
		}
		userDir = ompUserAgentDir(opts.Home, opts.LookupEnv)
	}
	in, err := readOmpInput(projectRoot, opts.Home, userDir)
	if err != nil {
		return err
	}
	var st ompTargetState
	if opts.Planned != nil {
		st = *opts.Planned
	} else if st, err = readOmpTargetState(opts.WorkflowPath); err != nil {
		return err
	}
	plan := planOmpImport(in, st, projectRoot, opts.Home, opts.KeepDefault)
	plan.Default.SettingsFile = displayOmpPath(settingsSaveLayer(opts.WorkflowPath, ompDefaultAgentSettings(plan.Default)), projectRoot)
	printOmpPlan(out, in, plan, projectRoot, opts.DryRun)
	if opts.DryRun {
		_, _ = fmt.Fprintf(out, "%s: dry run, nothing written\n", ompCmd)
		return nil
	}
	return applyOmpImport(opts, st, plan, out)
}

// readOmpTargetState reads what the existing project has: WORKFLOW.md's
// profiles and guardrails, the merged reviewer profile and playbooks dir,
// and the agent and playbook files on disk.
func readOmpTargetState(workflowPath string) (ompTargetState, error) {
	st := ompTargetState{Profiles: map[string]bool{}, Playbooks: map[string]bool{}}
	raw, err := os.ReadFile(workflowPath)
	if err != nil {
		return st, err
	}
	front, _, ok := splitWorkflowFrontMatter(string(raw))
	if !ok {
		return st, fmt.Errorf("%s has no YAML front matter", workflowPath)
	}
	var doc map[string]any
	if err := yaml.Unmarshal([]byte(front), &doc); err != nil {
		return st, fmt.Errorf("parse %s: %w", workflowPath, err)
	}
	st.WorkflowProfiles = map[string]bool{}
	for _, key := range ompDefaultAgentKeys {
		if v, set := yamlMap(doc["agent"])[strings.TrimPrefix(key, "agent.")]; set && v != nil {
			st.WorkflowDefaultKeys = append(st.WorkflowDefaultKeys, key)
		}
	}
	if v, set := yamlMap(doc["agent"])["permission_mode"]; set && v != nil {
		st.WorkflowPermissionMode = true
	}
	// A profile this project declares (WORKFLOW.md, or since the profiles
	// are settings, the project or local settings file) counts as imported.
	for name := range yamlMap(yamlMap(doc["agent"])["profiles"]) {
		st.Profiles[name] = true
		st.WorkflowProfiles[name] = true
	}
	for _, layer := range []string{config.ProjectSettingsPath(workflowPath), config.LocalSettingsPath(workflowPath)} {
		if data, err := config.ReadSettingsFile(layer); err == nil {
			for name := range yamlMap(yamlMap(data["agent"])["profiles"]) {
				st.Profiles[name] = true
				st.WorkflowProfiles[name] = true
			}
		}
	}
	merged, err := config.MergedSettings(workflowPath)
	if err != nil {
		return st, err
	}
	// guardrails is a settings section: the merged layers say what is in
	// effect (the user file may not set it).
	st.DefaultHumanLane = config.DefaultHumanLaneFor(workflowPath, config.ResolvePromptFile(workflowPath, yamlString(yamlMap(merged["agent"])["prompt_file"])))
	st.HumanLane = st.DefaultHumanLane
	if local := config.LocalSettingsPath(workflowPath); projectSettingsLayerSetting(workflowPath, "guardrails.lanes.human") == local {
		st.HumanLaneLocal = local
	}
	if g := yamlMap(merged["guardrails"]); g != nil {
		if b, isBool := g["enabled"].(bool); isBool && !b {
			st.GuardrailsOff = true
		}
		if v, set := yamlMap(g["lanes"])["human"]; set && v != nil {
			st.HumanLaneSet = true
			st.HumanLane = nil
			if list, isList := v.([]any); isList {
				for _, item := range list {
					if s, isStr := item.(string); isStr {
						st.HumanLane = append(st.HumanLane, strings.TrimSpace(s))
					}
				}
			}
		}
	}
	mergedAgent := yamlMap(merged["agent"])
	for name := range yamlMap(mergedAgent["profiles"]) {
		st.Profiles[name] = true // a name another layer uses is taken
	}
	if v, set := mergedAgent["command"]; set && v != nil {
		st.DefaultCommand, st.DefaultCommandSet = strings.TrimSpace(yamlString(v)), true
	}
	if v, set := mergedAgent["backend"]; set && v != nil {
		st.DefaultBackend, st.DefaultBackendSet = strings.TrimSpace(yamlString(v)), true
	}
	if v, set := mergedAgent["permission_mode"]; set && v != nil {
		st.DefaultPermissionMode, st.DefaultPermissionModeSet = strings.TrimSpace(yamlString(v)), true
	}
	st.ProfileModes = map[string]string{}
	for name, p := range yamlMap(mergedAgent["profiles"]) {
		st.ProfileModes[name] = strings.TrimSpace(yamlString(yamlMap(p)["permission_mode"]))
	}
	st.ReviewerProfile = strings.TrimSpace(yamlString(mergedAgent["reviewer_profile"]))
	dir := strings.TrimSpace(yamlString(yamlMap(mergedAgent["playbooks"])["dir"]))
	if dir == "" {
		dir = config.DefaultPlaybooksDir
	}
	if !filepath.IsAbs(dir) {
		dir = filepath.Join(filepath.Dir(workflowPath), dir)
	}
	st.PlaybooksDir = dir
	if entries, err := os.ReadDir(dir); err == nil {
		for _, e := range entries {
			if name, isMD := strings.CutSuffix(e.Name(), ".md"); isMD {
				st.Playbooks[name] = true
			}
		}
	}
	if entries, err := os.ReadDir(filepath.Join(filepath.Dir(workflowPath), ".itervox", "agents")); err == nil {
		for _, e := range entries {
			st.Profiles[e.Name()] = true
		}
	}
	return st, nil
}

// plannedOmpTargetState is the project a fresh `itervox init` would write,
// for a dry run before WORKFLOW.md exists.
func plannedOmpTargetState(workflowPath, trackerKind, runner string, opts initOptions) ompTargetState {
	p := planWorkflow(trackerKind, runner, opts)
	st := ompTargetState{
		Profiles:         map[string]bool{},
		Playbooks:        map[string]bool{},
		PlaybooksDir:     filepath.Join(filepath.Dir(workflowPath), config.DefaultPlaybooksDir),
		HumanLane:        config.DefaultGuardrailHumanLane,
		DefaultHumanLane: config.DefaultGuardrailHumanLane, // a new project has no prompt file
		// init writes agent.command (the runner) to .itervox/settings.jsonc.
		DefaultCommand:    runner,
		DefaultCommandSet: true,
	}
	// The scaffolded profiles set no permission_mode.
	st.ProfileModes = map[string]string{}
	for _, pp := range p.profiles {
		st.Profiles[pp.name] = true
		st.ProfileModes[pp.name] = ""
	}
	switch {
	case p.review == presetCrossReview:
		st.ReviewerProfile = crossReviewerProfile(runner)
	case p.has("reviewer"):
		st.ReviewerProfile = "reviewer"
	}
	for _, n := range playbook.TemplateNames {
		st.Playbooks[n] = true
	}
	return st
}

// printOmpPlan prints what the import does (or, dry, would do).
func printOmpPlan(out io.Writer, in ompInput, plan ompImportPlan, projectRoot string, dry bool) {
	w := func(format string, a ...any) { _, _ = fmt.Fprintf(out, format, a...) }
	verb := "adds"
	if dry {
		verb = "would add"
	}
	for _, d := range []string{in.ProjectDir, in.UserDir} {
		if d != "" {
			w("%s: reading %s\n", ompCmd, displayOmpPath(d, projectRoot))
		}
	}
	for _, warn := range in.Warnings {
		w("  warning: %s\n", warn)
	}
	printOmpDefaultAgent(w, plan.Default, dry)
	w("Profiles (%s, backend omp):\n", verb)
	for _, p := range plan.Profiles {
		w("  %-16s %s  (from %s)\n", p.Name, p.Command(), p.From)
		for _, n := range p.Notes {
			w("  %-16s   %s\n", "", n)
		}
	}
	if plan.SetReviewerProfile != "" {
		w("  agent.reviewer_profile: %s (the project has none)\n", plan.SetReviewerProfile)
	}
	if len(plan.Pins) > 0 {
		pinVerb := "pins"
		if dry {
			pinVerb = "would pin"
		}
		w("Existing profiles (%s permission_mode in %s: agent.permission_mode becomes %s, and they set none or an unknown one):\n", pinVerb, filepath.ToSlash(filepath.Join(".itervox", "settings.jsonc")), plan.Default.PermissionMode)
		for _, pin := range plan.Pins {
			w("  %s: permission_mode %s (pinned so the import doesn't change it)\n", pin.Name, pin.Mode)
		}
	}
	if len(plan.Roles) > 0 {
		w("Model roles (modelRoles):\n")
		for _, r := range plan.Roles {
			w("  %-8s %-30s → %s\n", r.Role, r.Value, r.Target)
		}
	} else {
		w("Model roles: none set in config.yml\n")
	}
	if len(plan.Playbooks) > 0 {
		w("Playbooks (%s, from omp commands):\n", verb)
		for _, pb := range plan.Playbooks {
			w("  %-16s from %s\n", pb.Name, pb.From)
			if pb.Note != "" {
				w("  %-16s   %s\n", "", pb.Note)
			}
		}
	} else {
		w("Playbooks: no omp commands found\n")
	}
	w("Approval: %s\n", plan.ApprovalLine)
	switch {
	case len(plan.LaneAdd) > 0:
		w("Lanes: tools.restrictedFolders → guardrails.lanes.human %s %s (kept: the %d existing patterns)\n", verb, strings.Join(plan.LaneAdd, ", "), len(plan.LaneBase))
	case len(in.Settings.RestrictedFolders) == 0:
		w("Lanes: no tools.restrictedFolders\n")
	default:
		w("Lanes: nothing to add to guardrails.lanes.human\n")
	}
	for _, n := range plan.LaneNotes {
		w("  %s\n", n)
	}
	for _, n := range plan.Notes {
		w("Note: %s\n", n)
	}
	mcp := "omp has no MCP config here"
	if in.HasMCP {
		mcp = "nothing to copy — omp keeps reading its own .omp/mcp.json when itervox runs it"
	}
	w("MCP: %s\n", mcp)
	skills := "nothing to copy — omp keeps reading its own skills"
	if in.HasSkills {
		skills = "nothing to copy — omp keeps reading its own skills (the Skills inventory lists them)"
	}
	w("Skills: %s\n", skills)
	w("Stays in omp: logins and credentials, sessions and agent.db, skills, MCP servers\n")
}

// printOmpDefaultAgent prints the default-agent line of the plan.
func printOmpDefaultAgent(w func(string, ...any), d ompDefaultAgentPlan, dry bool) {
	switch {
	case d.Keep:
		w("Default agent: %s (kept: --keep-default; the omp-worker profile runs issues on omp)\n", d.Old)
	case d.Already:
		w("Default agent: %s (already omp; no change)\n", d.Old)
	default:
		w("Default agent: %s → %s\n", d.Old, d.Command)
		where := fmt.Sprintf("agent.command: %s and agent.backend: %s to %s", d.Command, config.BackendOMP, d.SettingsFile)
		if d.PermissionMode != "" {
			where = fmt.Sprintf("agent.command: %s, agent.backend: %s and agent.permission_mode: %s to %s", d.Command, config.BackendOMP, d.PermissionMode, d.SettingsFile)
		}
		if dry {
			where = "would write " + where
		} else {
			where = "writes " + where
		}
		if len(d.FromWorkflow) > 0 {
			where += "; removes " + strings.Join(d.FromWorkflow, ", ") + " from WORKFLOW.md (backed up to WORKFLOW.md.bak)"
		}
		w("  %s; --keep-default leaves it\n", where)
	}
	for _, n := range d.Notes {
		w("  %s\n", n)
	}
}

// ompDefaultAgentSettings are the settings that switch the default agent.
func ompDefaultAgentSettings(d ompDefaultAgentPlan) []setting {
	s := []setting{
		{Key: "agent.command", Value: d.Command},
		{Key: "agent.backend", Value: config.BackendOMP},
	}
	if d.PermissionMode != "" {
		s = append(s, setting{Key: "agent.permission_mode", Value: d.PermissionMode})
	}
	return s
}

// ompDefaultAgentKeysWritten names the keys ompDefaultAgentSettings writes,
// for the report.
func ompDefaultAgentKeysWritten(d ompDefaultAgentPlan) string {
	if d.PermissionMode != "" {
		return "agent.command, agent.backend: omp, agent.permission_mode: " + d.PermissionMode
	}
	return "agent.command, agent.backend: omp"
}

// ompRestoreHint says how to put the previous default agent back.
func ompRestoreHint(d ompDefaultAgentPlan, settingsPath string) string {
	type prev struct {
		key, val string
		isSet    bool
	}
	keys := []prev{{"agent.command", d.OldCommand, d.OldCommandSet}, {"agent.backend", d.OldBackend, d.OldBackendSet}}
	if d.PermissionMode != "" {
		keys = append(keys, prev{"agent.permission_mode", d.OldPermissionMode, d.OldPermissionModeSet})
	}
	var set, unset []string
	for _, kv := range keys {
		if kv.isSet {
			set = append(set, fmt.Sprintf("%s: %q", kv.key, kv.val))
		} else {
			unset = append(unset, kv.key)
		}
	}
	var parts []string
	if len(set) > 0 {
		parts = append(parts, "set "+strings.Join(set, ", "))
	}
	if len(unset) > 0 {
		parts = append(parts, "remove "+strings.Join(unset, ", "))
	}
	return fmt.Sprintf("to restore it, %s in %s", strings.Join(parts, " and "), settingsPath)
}

// applyOmpImport writes the plan: agent files, then WORKFLOW.md (profiles
// and lanes, with a .bak unless the workflow is fresh), then the default
// agent (through the settings layer, which removes the keys from WORKFLOW.md
// after the same backup), then the reviewer setting, then the playbooks.
// Files that exist are never replaced.
func applyOmpImport(opts ompImportOptions, st ompTargetState, plan ompImportPlan, out io.Writer) error {
	base := filepath.Dir(opts.WorkflowPath)
	itervoxDir := filepath.Join(base, ".itervox")
	// A stale backup is refused before anything is written; with --force it
	// is first moved aside to a timestamped name, never overwritten.
	if bak := opts.WorkflowPath + ".bak"; plan.touchesWorkflow() && !opts.Fresh && !fileMissing(bak) {
		if !opts.Force {
			return staleOmpBackupError(bak)
		}
		aside, err := moveOmpBackupAside(bak, time.Now())
		if err != nil {
			return err
		}
		_, _ = fmt.Fprintf(out, "%s: moved the existing %s to %s (--force)\n", ompCmd, bak, aside)
	}
	for _, p := range plan.Profiles {
		if p.Existing {
			continue
		}
		dir := filepath.Join(itervoxDir, "agents", p.Name)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("%s: create %s: %w", ompCmd, dir, err)
		}
		if err := writeFileIfMissing(filepath.Join(dir, "SOUL.md"), p.Soul); err != nil {
			return err
		}
		if err := writeFileIfMissing(filepath.Join(dir, "INSTRUCTIONS.md"), p.Instr); err != nil {
			return err
		}
	}
	backedUp := false
	if plan.changesWorkflow() {
		backup := ""
		err := workflow.WithEditLock(opts.WorkflowPath, func() error {
			var err error
			backup, err = writeOmpWorkflowLocked(opts, st, plan)
			return err
		})
		if err != nil {
			return err
		}
		backedUp = backup != ""
		_, _ = fmt.Fprintf(out, "%s: wrote %d profile(s) and %d lane pattern(s) to %s\n", ompCmd, len(ompWrittenProfiles(plan)), len(plan.LaneAdd), config.ProjectSettingsPath(opts.WorkflowPath))
		for _, pin := range plan.Pins {
			_, _ = fmt.Fprintf(out, "%s: %s: permission_mode %s (pinned so the import doesn't change it)\n", ompCmd, pin.Name, pin.Mode)
		}
		if backup != "" {
			_, _ = fmt.Fprintf(out, "%s: backup written to %s — remove it once the import is confirmed\n", ompCmd, backup)
		}
	}
	if plan.Default.Changes() {
		if len(plan.Default.FromWorkflow) > 0 && !opts.Fresh && !backedUp {
			backup := opts.WorkflowPath + ".bak"
			err := workflow.WithEditLock(opts.WorkflowPath, func() error {
				return writeOmpBackup(opts.WorkflowPath, opts.Force)
			})
			if err != nil {
				return err
			}
			_, _ = fmt.Fprintf(out, "%s: backup written to %s — remove it once the import is confirmed\n", ompCmd, backup)
		}
		settings := ompDefaultAgentSettings(plan.Default)
		path := settingsSaveLayer(opts.WorkflowPath, settings)
		if err := persistSettings(opts.WorkflowPath, settings); err != nil {
			return fmt.Errorf("%s: set the default agent: %w", ompCmd, err)
		}
		_, _ = fmt.Fprintf(out, "%s: default agent is now %s (%s in %s", ompCmd, plan.Default.Command, ompDefaultAgentKeysWritten(plan.Default), path)
		if len(plan.Default.FromWorkflow) > 0 {
			_, _ = fmt.Fprintf(out, "; removed %s from %s", strings.Join(plan.Default.FromWorkflow, ", "), opts.WorkflowPath)
		}
		_, _ = fmt.Fprintf(out, ")\n%s: the default agent was %s; %s\n", ompCmd, plan.Default.Old, ompRestoreHint(plan.Default, path))
	}
	if plan.SetReviewerProfile != "" {
		path := config.ProjectSettingsPath(opts.WorkflowPath)
		if err := config.SetSetting(path, "agent.reviewer_profile", plan.SetReviewerProfile); err != nil {
			return fmt.Errorf("%s: set agent.reviewer_profile: %w", ompCmd, err)
		}
		_, _ = fmt.Fprintf(out, "%s: set agent.reviewer_profile to %s in %s\n", ompCmd, plan.SetReviewerProfile, path)
	}
	if len(plan.Playbooks) > 0 {
		dir := st.PlaybooksDir
		if dir == "" {
			dir = filepath.Join(base, config.DefaultPlaybooksDir)
		}
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("%s: create %s: %w", ompCmd, dir, err)
		}
		for _, pb := range plan.Playbooks {
			if err := writeFileIfMissing(filepath.Join(dir, pb.Name+".md"), pb.Content); err != nil {
				return err
			}
		}
		_, _ = fmt.Fprintf(out, "%s: wrote %d playbook(s) to %s\n", ompCmd, len(plan.Playbooks), dir)
	}
	if err := finalizeItervoxGitignore(itervoxDir); err != nil {
		_, _ = fmt.Fprintf(out, "%s: warning: %v\n", ompCmd, err)
	}
	_, _ = fmt.Fprintf(out, "%s: done. Run \"itervox doctor\" to check that omp is on PATH before the first run.\n", ompCmd)
	return nil
}

// writeOmpWorkflowLocked adds the plan's profiles and lane patterns to
// WORKFLOW.md's front matter (comments and key order kept, as in
// `init --update`). Runs under workflow.WithEditLock. Returns the backup
// path ("" for a fresh workflow).
func writeOmpWorkflowLocked(opts ompImportOptions, st ompTargetState, plan ompImportPlan) (string, error) {
	path := opts.WorkflowPath
	original, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("read %s: %w", path, err)
	}
	front, body, ok := splitWorkflowFrontMatter(string(original))
	if !ok {
		return "", fmt.Errorf("%s has no YAML front matter", path)
	}
	docNode, root, err := parseFrontMatterNode(front)
	if err != nil {
		return "", fmt.Errorf("parse %s: %w", path, err)
	}
	// Profiles and lane patterns are settings: they go to the project
	// settings file (never the local one: they are the team's), with the
	// front matter's copies folded in (the file wins over them, as at load)
	// and taken out of WORKFLOW.md, so nothing is split across the two.
	projectPath := config.ProjectSettingsPath(path)
	projectData, err := config.ReadSettingsFile(projectPath)
	if err != nil {
		return "", fmt.Errorf("%s: %w", projectPath, err)
	}
	var doc map[string]any
	if err := root.Decode(&doc); err != nil {
		return "", fmt.Errorf("parse %s: %w", path, err)
	}
	merged := config.MergeFrontMatterAndSettings(doc, projectData)
	// What the front matter holds of them moves first, comments included,
	// the file's own values winning key by key (mergeIntoSettingsText).
	settingsText, err := os.ReadFile(projectPath)
	if errors.Is(err, os.ErrNotExist) {
		settingsText, err = config.NewSettingsFileText(), nil
	}
	if err != nil {
		return "", fmt.Errorf("read %s: %w", projectPath, err)
	}
	var carried []string
	if v, set := yamlMap(doc["agent"])["profiles"]; set && v != nil {
		carried = append(carried, "agent.profiles")
	}
	if v, set := yamlMap(yamlMap(doc["guardrails"])["lanes"])["human"]; set && v != nil && len(plan.LaneAdd) > 0 {
		carried = append(carried, "guardrails.lanes.human")
	}
	if len(carried) > 0 {
		if settingsText, err = mergeIntoSettingsText(settingsText, root, carried, nil); err != nil {
			return "", fmt.Errorf("%s: %w", projectPath, err)
		}
	}
	profiles := map[string]any{}
	maps.Copy(profiles, yamlMap(yamlMap(merged["agent"])["profiles"]))
	want := map[string]any{}
	var names []string
	for _, p := range plan.Profiles {
		if p.Existing {
			continue
		}
		if _, taken := profiles[p.Name]; taken {
			return "", fmt.Errorf("%s: profile %q appeared in %s meanwhile; nothing written", ompCmd, p.Name, path)
		}
		entry := map[string]any{
			"command":           p.Command(),
			"backend":           config.BackendOMP,
			"soul_file":         filepath.ToSlash(filepath.Join(".itervox", "agents", p.Name, "SOUL.md")),
			"instructions_file": filepath.ToSlash(filepath.Join(".itervox", "agents", p.Name, "INSTRUCTIONS.md")),
		}
		if plan.PermissionMode != "" {
			entry["permission_mode"] = plan.PermissionMode
		}
		profiles[p.Name] = entry
		want[p.Name] = entry
		names = append(names, p.Name)
	}
	// Pin the existing profiles a new agent.permission_mode would change.
	// A profile only another layer declares gets an entry holding only
	// permission_mode, which the layers merge key by key.
	for _, pin := range plan.Pins {
		entry := map[string]any{}
		if raw, has := profiles[pin.Name]; has && raw != nil {
			m, isMap := raw.(map[string]any)
			if !isMap {
				return "", fmt.Errorf("%s: profile %q in %s is not a mapping; nothing written", ompCmd, pin.Name, path)
			}
			entry = maps.Clone(m)
		}
		if cur := strings.TrimSpace(yamlString(entry["permission_mode"])); cur != "" && cur != pin.Was {
			return "", fmt.Errorf("%s: profile %q gained a permission_mode in %s meanwhile; nothing written", ompCmd, pin.Name, path)
		}
		entry["permission_mode"] = pin.Mode
		profiles[pin.Name] = entry
	}
	// Each new profile and pin by its own key, so the comments on the
	// profiles already in the file stay; the whole map only for a profile
	// name with a dot, which a key path cannot name.
	var assignments []config.SettingAssignment
	if slices.ContainsFunc(names, hasDot) || slices.ContainsFunc(plan.Pins, func(pin ompPermissionPin) bool { return hasDot(pin.Name) }) {
		assignments = append(assignments, config.SettingAssignment{Key: "agent.profiles", Value: profiles})
	} else {
		for _, name := range names {
			assignments = append(assignments, config.SettingAssignment{Key: "agent.profiles." + name, Value: want[name]})
		}
		for _, pin := range plan.Pins {
			assignments = append(assignments, config.SettingAssignment{Key: "agent.profiles." + pin.Name + ".permission_mode", Value: pin.Mode})
		}
	}
	if agentNode := yamlNodeGet(root, "agent"); agentNode != nil {
		yamlNodeDelete(agentNode, "profiles")
		if len(agentNode.Content) == 0 {
			yamlNodeDelete(root, "agent")
		}
	}
	if len(plan.LaneAdd) > 0 {
		// The built-in default list is in effect unless a layer sets one;
		// a list replaces it, so it is written out whole (the project's
		// default: the prompt file included).
		human := slices.Clone(st.DefaultHumanLane)
		if v, set := yamlMap(yamlMap(merged["guardrails"])["lanes"])["human"]; set && v != nil {
			human = nil
			if list, isList := v.([]any); isList {
				for _, item := range list {
					if s, isStr := item.(string); isStr {
						human = append(human, strings.TrimSpace(s))
					}
				}
			}
		}
		for _, p := range plan.LaneAdd {
			if !slices.Contains(human, p) {
				human = append(human, p)
			}
		}
		list := make([]any, 0, len(human))
		for _, p := range human {
			list = append(list, p)
		}
		assignments = append(assignments, config.SettingAssignment{Key: "guardrails.lanes.human", Value: list})
		if g := yamlNodeGet(root, "guardrails"); g != nil {
			if lanes := yamlNodeGet(g, "lanes"); lanes != nil {
				yamlNodeDelete(lanes, "human")
				if len(lanes.Content) == 0 {
					yamlNodeDelete(g, "lanes")
				}
			}
		}
	}
	encoded, err := encodeFrontMatterNode(docNode, detectFrontMatterIndent(front))
	if err != nil {
		return "", fmt.Errorf("marshal %s: %w", path, err)
	}
	backup := ""
	if !opts.Fresh {
		backup = path + ".bak"
		if err := writeOmpBackupOf(path, original, opts.Force); err != nil {
			return "", err
		}
	}
	// The settings file first, then WORKFLOW.md; the settings file is put
	// back if WORKFLOW.md cannot be written.
	before, readErr := os.ReadFile(projectPath)
	existed := readErr == nil
	_, statErr := os.Stat(filepath.Dir(projectPath))
	dirExisted := statErr == nil
	if err := os.MkdirAll(filepath.Dir(projectPath), 0o755); err != nil {
		return backup, err
	}
	if err := config.WriteJSONCFile(projectPath, settingsText, func(b []byte) error { _, err := config.ParseSettings(b); return err }); err != nil {
		return backup, fmt.Errorf("write %s: %w", projectPath, err)
	}
	if len(assignments) > 0 {
		if err := config.SetSettings(projectPath, assignments...); err != nil {
			return backup, errors.Join(fmt.Errorf("write %s: %w", projectPath, err), restoreProjectSettings(projectPath, before, existed, dirExisted))
		}
	}
	if err := checkSettingsProfiles(projectPath, want, names); err != nil {
		return backup, errors.Join(fmt.Errorf("%s: %w", projectPath, err), restoreProjectSettings(projectPath, before, existed, dirExisted))
	}
	var b bytes.Buffer
	b.WriteString("---\n")
	b.WriteString(restoreTopLevelBlankLines(front, string(encoded)))
	b.WriteString("---\n")
	b.WriteString(body)
	if body != "" && !strings.HasSuffix(body, "\n") {
		b.WriteByte('\n')
	}
	if err := atomicfs.WriteFile(path, b.Bytes(), 0o644); err != nil {
		return backup, errors.Join(fmt.Errorf("write %s: %w", path, err), restoreProjectSettings(projectPath, before, existed, dirExisted))
	}
	return backup, nil
}

// checkSettingsProfiles checks that the settings file at path declares each
// of names as want has it (checkMigratedProfiles, for a settings file).
func checkSettingsProfiles(path string, want map[string]any, names []string) error {
	data, err := config.ReadSettingsFile(path)
	if err != nil {
		return err
	}
	encoded, err := json.Marshal(map[string]any{"agent": map[string]any{"profiles": yamlMap(yamlMap(data["agent"])["profiles"])}})
	if err != nil {
		return err
	}
	return checkMigratedProfiles(encoded, want, names)
}

// writeOmpBackup copies WORKFLOW.md to WORKFLOW.md.bak (refused over an
// existing backup without force). Runs under workflow.WithEditLock.
func writeOmpBackup(path string, force bool) error {
	original, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("read %s: %w", path, err)
	}
	return writeOmpBackupOf(path, original, force)
}

// writeOmpBackupOf writes original to path's .bak. An existing backup is
// refused without force, and with it moved aside first (never overwritten).
func writeOmpBackupOf(path string, original []byte, force bool) error {
	backup := path + ".bak"
	if !fileMissing(backup) {
		if !force {
			return staleOmpBackupError(backup)
		}
		if _, err := moveOmpBackupAside(backup, time.Now()); err != nil {
			return err
		}
	}
	if err := atomicfs.WriteFile(backup, original, 0o644); err != nil {
		return fmt.Errorf("write %s: %w", backup, err)
	}
	return nil
}

// staleOmpBackupError is the refusal for an existing WORKFLOW.md.bak.
func staleOmpBackupError(backup string) error {
	return fmt.Errorf("%s already exists (from an earlier run?); move or delete it, or rerun with --force to keep it under a timestamped name (%s.<time>) and write a new backup — --force never replaces WORKFLOW.md itself", backup, backup)
}

// moveOmpBackupAside renames an existing backup to <backup>.<UTC time>
// (with a counter if that name is taken) and returns the new path.
func moveOmpBackupAside(backup string, now time.Time) (string, error) {
	base := backup + "." + now.UTC().Format("20060102T150405Z")
	aside := base
	for i := 2; !fileMissing(aside); i++ {
		aside = fmt.Sprintf("%s-%d", base, i)
	}
	if err := os.Rename(backup, aside); err != nil {
		return "", fmt.Errorf("%s: move %s aside: %w", ompCmd, backup, err)
	}
	return aside, nil
}

// ompWrittenProfiles are the profiles the plan writes.
func ompWrittenProfiles(plan ompImportPlan) []string {
	var out []string
	for _, p := range plan.Profiles {
		if !p.Existing {
			out = append(out, p.Name)
		}
	}
	return out
}

func hasDot(name string) bool { return strings.Contains(name, ".") }
