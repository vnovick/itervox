package main

import (
	"bytes"
	"cmp"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/vnovick/itervox/internal/atomicfs"
	"github.com/vnovick/itervox/internal/config"
	builtinprofiles "github.com/vnovick/itervox/internal/profiles"
	"github.com/vnovick/itervox/internal/workflow"
	"gopkg.in/yaml.v3"
)

type workflowMigrationResult struct {
	Changed    bool
	BackupPath string
	Profiles   []string
	Warnings   []string
	// AddedGuardrails: the workflow had no guardrails: block and one was
	// written with the defaults (#204).
	AddedGuardrails bool
	// Commands names each profile that had no command and the one it was
	// given ("name": "command"), so the migration can say so.
	Commands map[string]string
}

// migrateWorkflowToSchema2 runs the whole read-modify-write of WORKFLOW.md
// under workflow.WithEditLock (CORE-149): `itervox init --update` is a
// separate process from a running daemon, so without the inter-process lock
// a dashboard settings save landing between this function's read and its
// final write would be silently overwritten.
func migrateWorkflowToSchema2(workflowPath string, force bool, now time.Time) (workflowMigrationResult, error) {
	var result workflowMigrationResult
	err := workflow.WithEditLock(workflowPath, func() error {
		var err error
		result, err = migrateWorkflowToSchema2Locked(workflowPath, force, now)
		return err
	})
	return result, err
}

func migrateWorkflowToSchema2Locked(workflowPath string, force bool, now time.Time) (workflowMigrationResult, error) {
	var result workflowMigrationResult
	original, err := os.ReadFile(workflowPath)
	if err != nil {
		return result, fmt.Errorf("read %s: %w", workflowPath, err)
	}
	front, body, ok := splitWorkflowFrontMatter(string(original))
	if !ok {
		return result, fmt.Errorf("%s has no YAML front matter", workflowPath)
	}
	// #71 — parse the front matter once into a yaml.v3 Node tree. The
	// analysis below reads a decoded map (cheap and already proven), but
	// every mutation is applied to the tree and the tree is re-encoded, so
	// comments, key order and scalar styles survive the rewrite.
	docNode, rootNode, err := parseFrontMatterNode(front)
	if err != nil {
		return result, fmt.Errorf("parse %s: %w", workflowPath, err)
	}
	var doc map[string]any
	if err := rootNode.Decode(&doc); err != nil {
		return result, fmt.Errorf("parse %s: %w", workflowPath, err)
	}
	if doc == nil {
		doc = make(map[string]any)
	}
	version := yamlInt(doc["itervox_schema_version"])
	if version > config.LatestWorkflowSchemaVersion {
		return result, fmt.Errorf("unsupported itervox_schema_version %d", version)
	}

	if workspace := yamlMap(doc["workspace"]); workspace != nil {
		if v, ok := workspace["auto_clear"]; ok {
			if b, isBool := v.(bool); isBool && b {
				result.Warnings = append(result.Warnings,
					"workspace.auto_clear: true semantics changed in v0.2.0 — workspace is now cleared only when the issue reaches a terminal tracker state (success or final failure after retries), not after every successful run. See CHANGELOG v0.2.0.")
			}
		}
	}

	agent := yamlMap(doc["agent"])
	profiles := yamlMap(agent["profiles"])
	names := sortedProfileNames(profiles)
	inlinePromptSeen := false
	for _, name := range names {
		profile := yamlMap(profiles[name])
		if _, ok := profile["prompt"]; ok {
			inlinePromptSeen = true
			break
		}
	}
	// v0.2.0 todolist5 — `agent.reviewer_prompt` is the legacy top-level
	// reviewer template that pre-dates file-backed profiles. When the
	// schema marker is already 2, the previous idempotency check missed it
	// and reported "already uses schema 2" while leaving the legacy block
	// in place. Now we detect it and (with --force) move its content into
	// the reviewer profile's INSTRUCTIONS.md.
	reviewerProfileName := yamlString(agent["reviewer_profile"])
	legacyReviewerPrompt := strings.TrimSpace(yamlString(agent["reviewer_prompt"]))
	legacyReviewerPromptSeen := legacyReviewerPrompt != "" &&
		legacyReviewerPrompt != strings.TrimSpace(config.DefaultReviewerPrompt)

	// Detect the dependency-analyzer scaffold gap: workflows generated before
	// the deps-analyzer profile + agent.deps_analyzer_profile field landed
	// need both written. Setting the field alone (without the profile) would
	// fail validation, so we always pair the two.
	// agent.deps_analyzer_profile and agent.command are layered keys (#239):
	// after a first migration they live in .itervox/settings.jsonc, not the
	// front matter, so they are read from the merged layers. Reading the
	// front matter alone made every re-run see the deps-analyzer field as
	// unset and rewrite the workflow (and refuse over the first run's .bak).
	// A settings file that does not read stops the migration: deciding
	// from WORKFLOW.md alone would take a deps-analyzer profile kept in a
	// settings file for a missing one and scaffold over it.
	merged, mergeErr := config.MergedSettings(workflowPath)
	if mergeErr != nil {
		return result, fmt.Errorf("read the settings layers: %w", mergeErr)
	}
	effectiveAgent := yamlMap(merged["agent"])
	depsAnalyzerFieldUnset := strings.TrimSpace(yamlString(effectiveAgent["deps_analyzer_profile"])) == ""
	// The profiles are a settings key too: a first migration or a profile
	// save puts them in the settings file, so the merged layers say whether
	// the deps-analyzer profile exists.
	mergedProfiles := yamlMap(effectiveAgent["profiles"])
	depsAnalyzerProfileMissing := yamlMap(mergedProfiles[initDepsAnalyzerProfileName]) == nil
	needsDepsAnalyzerScaffold := depsAnalyzerFieldUnset || depsAnalyzerProfileMissing
	// Schema 2 requires a command on every profile that is not built in; a
	// legacy profile with only a prompt has none (see legacyProfileCommand).
	missingCommands := profilesMissingCommand(profiles, names)

	// We only rewrite WORKFLOW.md when there is migratable content:
	//   - inline `prompt:` inside any profile (always migratable), or
	//   - legacy `reviewer_prompt` AND the user passed --force, or
	//   - the deps-analyzer scaffold is missing (field unset or profile entry missing).
	// Without --force the legacy reviewer_prompt yields a warning only, so
	// the caller can decide whether to re-run with --force after reading the
	// reviewer profile's INSTRUCTIONS.md.
	// #204: workflows from before guardrails get the block written out with
	// its defaults, so the operator sees (and can edit) what applies. Since
	// guardrails is a settings section, a project settings file that sets it
	// counts too (the settings move takes an added block there).
	_, hasGuardrails := doc["guardrails"]
	hasGuardrails = hasGuardrails || projectSettingsSet(workflowPath, "guardrails")
	needsRewrite := inlinePromptSeen || (legacyReviewerPromptSeen && force) || needsDepsAnalyzerScaffold || len(missingCommands) > 0
	if version == config.LatestWorkflowSchemaVersion && !needsRewrite {
		if legacyReviewerPromptSeen {
			result.Warnings = append(result.Warnings,
				"agent.reviewer_prompt is a legacy field still consumed by worker.go (base Liquid template for reviewer runs). Re-run with --force to append it to the reviewer profile's INSTRUCTIONS.md and delete the inline field. NOTE: with --force the migrated content becomes an appended profile block instead of the base template — placeholders still resolve identically, but the prompt ordering changes (base falls back to DefaultReviewerPrompt). Review the appended section before the next reviewer run.")
		}
		if !hasGuardrails {
			// Text append, not a re-encode: an up-to-date workflow keeps
			// its formatting byte for byte apart from the new block.
			if err := appendGuardrailsText(workflowPath, front, body); err != nil {
				return result, err
			}
			result.AddedGuardrails = true
		}
		if err := patchRootGitignoreForAgents(filepath.Dir(workflowPath)); err != nil {
			return result, err
		}
		return result, nil
	}

	if !force {
		for _, name := range names {
			profile := yamlMap(profiles[name])
			if profile == nil {
				continue
			}
			if _, hasPrompt := profile["prompt"]; !hasPrompt {
				continue
			}
			for _, path := range migratedAgentFilePaths(workflowPath, name) {
				if !fileMissing(path) {
					return result, fmt.Errorf("%s already exists; rerun with --force to overwrite generated agent files or move the file before migrating", path)
				}
			}
		}
	}

	backupPath := workflowPath + ".bak"
	// todolist4 A.3: refuse to silently overwrite a stale .bak without --force.
	if !force && !fileMissing(backupPath) {
		return result, fmt.Errorf("%s already exists; rerun with --force to overwrite or move/delete the existing backup first", backupPath)
	}
	if err := atomicfs.WriteFile(backupPath, original, 0o644); err != nil {
		return result, fmt.Errorf("write %s: %w", backupPath, err)
	}
	result.BackupPath = backupPath

	// The schema marker goes at the top of the front matter (or stays where
	// it already is), never in alphabetical position.
	yamlNodeInsertFirst(rootNode, "itervox_schema_version", yamlIntNode(config.LatestWorkflowSchemaVersion))
	agentNode := yamlNodeEnsureMap(rootNode, "agent")
	if agent == nil {
		agent = make(map[string]any)
		doc["agent"] = agent
	}
	if profiles != nil {
		profilesNode := yamlNodeEnsureMap(agentNode, "profiles")
		for _, name := range names {
			profile := yamlMap(profiles[name])
			if profile == nil {
				continue
			}
			profileNode := yamlNodeEnsureMap(profilesNode, name)
			if slices.Contains(missingCommands, name) {
				command := legacyProfileCommand(effectiveAgent, profile)
				profile["command"] = command
				yamlNodeSet(profileNode, "command", yamlStringNode(command))
				if result.Commands == nil {
					result.Commands = make(map[string]string)
				}
				result.Commands[name] = command
			}
			promptText := yamlString(profile["prompt"])
			delete(profile, "prompt")
			soulRel := filepath.ToSlash(filepath.Join(".itervox", "agents", name, "SOUL.md"))
			instructionsRel := filepath.ToSlash(filepath.Join(".itervox", "agents", name, "INSTRUCTIONS.md"))
			profile["soul_file"] = soulRel
			profile["instructions_file"] = instructionsRel
			yamlNodeDelete(profileNode, "prompt")
			yamlNodeSet(profileNode, "soul_file", yamlStringNode(soulRel))
			yamlNodeSet(profileNode, "instructions_file", yamlStringNode(instructionsRel))
			if err := writeMigratedAgentFiles(workflowPath, name, profile, promptText, force, now); err != nil {
				return result, err
			}
			result.Profiles = append(result.Profiles, name)
		}
	}
	if needsDepsAnalyzerScaffold {
		if profiles == nil {
			profiles = make(map[string]any)
			agent["profiles"] = profiles
		}
		runner := detectMigrationRunner(mergedProfiles)
		if depsAnalyzerProfileMissing {
			command, backend := initProfileCommand(runner)
			soulRel := filepath.ToSlash(filepath.Join(".itervox", "agents", initDepsAnalyzerProfileName, "SOUL.md"))
			instructionsRel := filepath.ToSlash(filepath.Join(".itervox", "agents", initDepsAnalyzerProfileName, "INSTRUCTIONS.md"))
			depsEntry := map[string]any{
				"command":           command,
				"soul_file":         soulRel,
				"instructions_file": instructionsRel,
			}
			if backend != "" {
				depsEntry["backend"] = backend
			}
			if projectSettingsSet(workflowPath, "agent.profiles") {
				// The profiles live in a settings file: the scaffold joins
				// them in the project file — never the gitignored local one,
				// since the committed agent.deps_analyzer_profile names it —
				// and one in WORKFLOW.md would conflict with them.
				if err := config.SetSetting(config.ProjectSettingsPath(workflowPath), "agent.profiles."+initDepsAnalyzerProfileName, depsEntry); err != nil {
					return result, err
				}
			} else {
				profilesNode := yamlNodeEnsureMap(agentNode, "profiles")
				depsNode := yamlNodeEnsureMap(profilesNode, initDepsAnalyzerProfileName)
				yamlNodeSet(depsNode, "command", yamlStringNode(command))
				if backend != "" {
					yamlNodeSet(depsNode, "backend", yamlStringNode(backend))
				}
				yamlNodeSet(depsNode, "soul_file", yamlStringNode(soulRel))
				yamlNodeSet(depsNode, "instructions_file", yamlStringNode(instructionsRel))
				profiles[initDepsAnalyzerProfileName] = depsEntry
			}
			if err := writeDepsAnalyzerProfileFiles(workflowPath, runner); err != nil {
				return result, err
			}
			result.Profiles = append(result.Profiles, initDepsAnalyzerProfileName)
		}
		if depsAnalyzerFieldUnset {
			agent["deps_analyzer_profile"] = initDepsAnalyzerProfileName
			yamlNodeSet(agentNode, "deps_analyzer_profile", yamlStringNode(initDepsAnalyzerProfileName))
		}
	}
	if !hasGuardrails {
		appendGuardrailsBlock(rootNode)
		result.AddedGuardrails = true
	}
	// v0.2.0 todolist5 — legacy `agent.reviewer_prompt` migration. Append the
	// template into the reviewer profile's INSTRUCTIONS.md under a clearly
	// labelled section, then drop the inline field. Only runs with --force
	// because the appended content changes the reviewer profile's effective
	// prompt envelope (existing INSTRUCTIONS.md content is preserved).
	if legacyReviewerPromptSeen && force {
		if err := appendLegacyReviewerPrompt(workflowPath, reviewerProfileName, legacyReviewerPrompt, now); err != nil {
			return result, err
		}
		delete(agent, "reviewer_prompt")
		yamlNodeDelete(agentNode, "reviewer_prompt")
		result.Warnings = append(result.Warnings,
			"agent.reviewer_prompt migrated into the reviewer profile's INSTRUCTIONS.md and removed from WORKFLOW.md. Review the appended section before the next reviewer run.")
	}
	if err := ensureItervoxGitignore(filepath.Join(filepath.Dir(workflowPath), ".itervox")); err != nil {
		return result, err
	}
	if err := patchRootGitignoreForAgents(filepath.Dir(workflowPath)); err != nil {
		return result, err
	}
	// P0-A — scaffold built-in profile files for any built-in name that the
	// WORKFLOW.md profile map references. Idempotent (writeFileIfMissing).
	// IsBuiltin pre-filters the iteration so non-built-in profile names
	// (operator-authored or migrated-from-legacy) skip the built-in scaffold
	// path entirely.
	if profiles != nil {
		referenced := make([]string, 0, len(profiles))
		for name := range profiles {
			if builtinprofiles.IsBuiltin(name) {
				referenced = append(referenced, name)
			}
		}
		if len(referenced) > 0 {
			if err := writeBuiltinProfileFilesIfMissing(workflowPath, referenced); err != nil {
				return result, err
			}
		}
	}

	encoded, err := encodeFrontMatterNode(docNode, detectFrontMatterIndent(front))
	if err != nil {
		return result, fmt.Errorf("marshal %s: %w", workflowPath, err)
	}
	// The edits went to two copies, the node tree (written) and the decoded
	// map (what the migration meant). Refuse to replace the workflow when
	// the written profiles would not read back as meant, rather than leave a
	// workflow that no longer loads.
	if err := checkMigratedProfiles(encoded, profiles, result.Profiles); err != nil {
		return result, fmt.Errorf("%s left unchanged: %w", workflowPath, err)
	}
	var out bytes.Buffer
	out.WriteString("---\n")
	out.WriteString(restoreTopLevelBlankLines(front, string(encoded)))
	out.WriteString("---\n")
	out.WriteString(body)
	if body != "" && !strings.HasSuffix(body, "\n") {
		out.WriteByte('\n')
	}
	if err := atomicfs.WriteFile(workflowPath, out.Bytes(), 0o644); err != nil {
		return result, fmt.Errorf("write %s: %w", workflowPath, err)
	}
	result.Changed = true
	return result, nil
}

// profilesMissingCommand lists the profiles (in names order) that have no
// command and are not built in. Schema 2 refuses to load them
// ("agent.profiles.<name>.command is required"); a built-in profile falls
// back to its own default command.
func profilesMissingCommand(profiles map[string]any, names []string) []string {
	var out []string
	for _, name := range names {
		profile := yamlMap(profiles[name])
		if profile == nil || builtinprofiles.IsBuiltin(name) {
			continue
		}
		if strings.TrimSpace(yamlString(profile["command"])) == "" {
			out = append(out, name)
		}
	}
	return out
}

// legacyProfileCommand is the command a profile without one gets. A daemon
// before schema 2 dropped such a profile (parseAgentProfiles skipped every
// entry without a command), so its issues ran on agent.command; that is the
// command it gets, defaulting as the loader does (agent.backend's CLI, else
// claude). A profile whose own backend is not the one agent.command runs
// gets its backend's CLI instead ("codex" for backend: codex), since
// agent.command would start the wrong agent. agent is the effective agent
// section (front matter merged with the settings layers).
func legacyProfileCommand(agent, profile map[string]any) string {
	command := strings.TrimSpace(yamlString(agent["command"]))
	if command == "" {
		command = cmp.Or(config.BackendBinary(strings.TrimSpace(yamlString(agent["backend"]))), "claude")
	}
	backend := strings.TrimSpace(yamlString(profile["backend"]))
	if backend != "" && config.BackendFromCommand(command) != backend {
		if bin := config.BackendBinary(backend); bin != "" {
			return bin
		}
	}
	return command
}

// checkMigratedProfiles decodes the migrated front matter and checks that
// each migrated profile reads back with exactly the fields the migration
// meant it to have (aliases and merge keys resolved as YAML resolves them).
func checkMigratedProfiles(encoded []byte, want map[string]any, names []string) error {
	var got map[string]any
	if err := yaml.Unmarshal(encoded, &got); err != nil {
		return fmt.Errorf("the migrated front matter does not parse: %w", err)
	}
	gotProfiles := yamlMap(yamlMap(got["agent"])["profiles"])
	for _, name := range names {
		if !reflect.DeepEqual(yamlMap(gotProfiles[name]), yamlMap(want[name])) {
			return fmt.Errorf("profile %q would not read back as migrated (got %v, want %v)", name, gotProfiles[name], want[name])
		}
	}
	return nil
}

func splitWorkflowFrontMatter(content string) (front string, body string, ok bool) {
	normalized := strings.ReplaceAll(content, "\r\n", "\n")
	if !strings.HasPrefix(normalized, "---\n") {
		return "", normalized, false
	}
	rest := normalized[len("---\n"):]
	idx := strings.Index(rest, "\n---")
	if idx < 0 {
		return rest, "", true
	}
	front = rest[:idx]
	body = strings.TrimPrefix(rest[idx+len("\n---"):], "\n")
	return front, body, true
}

func sortedProfileNames(profiles map[string]any) []string {
	names := make([]string, 0, len(profiles))
	for name := range profiles {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func yamlMap(v any) map[string]any {
	if v == nil {
		return nil
	}
	if m, ok := v.(map[string]any); ok {
		return m
	}
	return nil
}

func yamlString(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}

func yamlInt(v any) int {
	switch typed := v.(type) {
	case int:
		return typed
	case int64:
		return int(typed)
	case float64:
		return int(typed)
	}
	return 0
}

func fileMissing(path string) bool {
	_, err := os.Stat(path)
	return os.IsNotExist(err)
}

func migratedAgentFilePaths(workflowPath, name string) []string {
	dir := filepath.Join(filepath.Dir(workflowPath), ".itervox", "agents", name)
	return []string{
		filepath.Join(dir, "SOUL.md"),
		filepath.Join(dir, "INSTRUCTIONS.md"),
	}
}

func writeMigratedAgentFiles(workflowPath, name string, profile map[string]any, promptText string, force bool, now time.Time) error {
	dir := filepath.Join(filepath.Dir(workflowPath), ".itervox", "agents", name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create %s: %w", dir, err)
	}
	soulPath := filepath.Join(dir, "SOUL.md")
	instructionsPath := filepath.Join(dir, "INSTRUCTIONS.md")
	// v0.2.0 todolist5 — when the profile carries no inline `prompt:` (the
	// already-migrated case), the SOUL/INSTRUCTIONS files are operator-owned
	// and must not be overwritten — even with --force. --force is reserved
	// for replacing the boilerplate scaffolds, not user-authored content.
	hasInlinePrompt := strings.TrimSpace(promptText) != ""
	if shouldWriteAgentFile(soulPath, hasInlinePrompt, force) {
		if err := atomicfs.WriteFile(soulPath, []byte(migratedSoulContent(name, profile, promptText, now)), 0o644); err != nil {
			return fmt.Errorf("write %s: %w", soulPath, err)
		}
	}
	if shouldWriteAgentFile(instructionsPath, hasInlinePrompt, force) {
		if err := atomicfs.WriteFile(instructionsPath, []byte(migratedInstructionsContent(name, promptText, now)), 0o644); err != nil {
			return fmt.Errorf("write %s: %w", instructionsPath, err)
		}
	}
	return nil
}

// shouldWriteAgentFile returns true when the SOUL/INSTRUCTIONS file at `path`
// should be (over)written by the profile-migration step. Rules:
//   - File missing: always write — scaffolds need to exist for schema 2.
//   - Profile has an inline `prompt:` to migrate: write (overwrite when --force).
//   - Profile has no inline prompt AND the file already exists: leave alone.
//     This is the "already migrated, operator-edited" case — destroying that
//     content was the pre-fix bug.
func shouldWriteAgentFile(path string, hasInlinePrompt, force bool) bool {
	if fileMissing(path) {
		return true
	}
	return hasInlinePrompt && force
}

func migratedSoulContent(name string, profile map[string]any, promptText string, now time.Time) string {
	if bp := builtinprofiles.Lookup(name); bp != nil && strings.TrimSpace(promptText) == "" {
		return bp.Soul + "\n"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "<!-- Generated by itervox init --update from agent.profiles.%s on %s. -->\n\n", name, now.Format(time.RFC3339))
	fmt.Fprintf(&b, "# %s SOUL\n\n", name)
	b.WriteString("## Identity\n")
	if sentence := firstYouAreSentence(promptText); sentence != "" {
		b.WriteString(sentence)
		b.WriteString("\n\n")
	} else {
		fmt.Fprintf(&b, "You are the %s agent for this repository.\n\n", name)
	}
	b.WriteString("## Purpose\n")
	b.WriteString("Support the tracker issue using this profile's configured runner.\n\n")
	b.WriteString("## Boundaries\n")
	b.WriteString("Do not change unrelated files. Do not commit secrets.\n\n")
	b.WriteString("## Profile\n")
	if command := yamlString(profile["command"]); command != "" {
		fmt.Fprintf(&b, "- Command: `%s`\n", command)
	}
	if backend := yamlString(profile["backend"]); backend != "" {
		fmt.Fprintf(&b, "- Backend: `%s`\n", backend)
	}
	return b.String()
}

func migratedInstructionsContent(name string, promptText string, now time.Time) string {
	if bp := builtinprofiles.Lookup(name); bp != nil && strings.TrimSpace(promptText) == "" {
		return bp.Instructions + "\n"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "<!-- Generated by itervox init --update from agent.profiles.%s.prompt on %s. -->\n\n", name, now.Format(time.RFC3339))
	fmt.Fprintf(&b, "# %s INSTRUCTIONS\n\n", name)
	b.WriteString("## Migrated Instructions\n\n")
	if strings.TrimSpace(promptText) == "" {
		b.WriteString("TODO: replace this starter section with operational instructions for this profile.\n")
		return b.String()
	}
	b.WriteString(promptText)
	if !strings.HasSuffix(promptText, "\n") {
		b.WriteString("\n")
	}
	return b.String()
}

// appendLegacyReviewerPrompt writes the legacy `agent.reviewer_prompt`
// content into the reviewer profile's INSTRUCTIONS.md. If INSTRUCTIONS.md
// already exists it is APPENDED with a labelled section so existing content
// is preserved; if absent, a fresh file is created. v0.2.0 todolist5.
//
// `reviewerProfile` is the value of `agent.reviewer_profile` from the
// workflow front matter. Empty falls back to "reviewer" — the conventional
// scaffold name.
func appendLegacyReviewerPrompt(workflowPath, reviewerProfile, prompt string, now time.Time) error {
	if reviewerProfile == "" {
		reviewerProfile = "reviewer"
	}
	dir := filepath.Join(filepath.Dir(workflowPath), ".itervox", "agents", reviewerProfile)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create %s: %w", dir, err)
	}
	path := filepath.Join(dir, "INSTRUCTIONS.md")
	existing, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("read %s: %w", path, err)
	}
	var b strings.Builder
	if len(existing) > 0 {
		b.Write(existing)
		if !bytes.HasSuffix(existing, []byte("\n")) {
			b.WriteByte('\n')
		}
		b.WriteByte('\n')
	} else {
		fmt.Fprintf(&b, "<!-- Created by itervox init --update on %s. -->\n\n# %s INSTRUCTIONS\n\n",
			now.Format(time.RFC3339), reviewerProfile)
	}
	fmt.Fprintf(&b, "## Reviewer Template (migrated from agent.reviewer_prompt on %s)\n\n",
		now.Format(time.RFC3339))
	b.WriteString(strings.TrimSpace(prompt))
	b.WriteString("\n")
	if err := atomicfs.WriteFile(path, []byte(b.String()), 0o644); err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	return nil
}

var youAreSentenceRE = regexp.MustCompile(`(?is)\bYou are\b[^.!?\n]*(?:[.!?]|$)`)

func firstYouAreSentence(text string) string {
	match := youAreSentenceRE.FindString(text)
	return strings.TrimSpace(match)
}

// workflowLockGitignoreEntry is the root .gitignore line for the sidecar
// lock file workflow.WithEditLock and every WORKFLOW.md patcher take
// (".<base>.lock" next to WORKFLOW.md; see internal/workflow/filelock.go).
// Derived from workflow.LockFilePath so the two can never disagree (CORE-110:
// LockFilePath had no production caller).
var workflowLockGitignoreEntry = filepath.Base(workflow.LockFilePath("WORKFLOW.md"))

// rulesLocalGitignoreEntry is the root .gitignore line that keeps the
// project-local rules layer (#157) out of git.
const rulesLocalGitignoreEntry = ".itervox/rules.local.json"

// settingsLocalGitignoreEntry is the root .gitignore line that keeps the
// project-local settings layer (#158) out of git.
const settingsLocalGitignoreEntry = ".itervox/settings.local.jsonc"

func patchRootGitignoreForAgents(projectDir string) error {
	if projectDir == "" {
		projectDir = "."
	}
	path := filepath.Join(projectDir, ".gitignore")
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		// No root .gitignore: the entries below still matter, since the
		// edit lock (.WORKFLOW.md.lock) and the .bak sit next to
		// WORKFLOW.md, outside .itervox/ and its own .gitignore, where `git
		// add .` would pick them up. Create one — but only in a git work
		// tree, where it means something.
		if !insideGitWorkTree(projectDir) {
			return nil
		}
		data, err = nil, nil
	}
	if err != nil {
		return fmt.Errorf("read %s: %w", path, err)
	}
	text := strings.ReplaceAll(string(data), "\r\n", "\n")
	var lines []string
	if trimmed := strings.TrimRight(text, "\n"); trimmed != "" {
		lines = strings.Split(trimmed, "\n")
	}
	changed := false
	if rootGitignoreHidesAgents(text) {
		// The agents/handoff carve-outs are shared with the #200 readiness
		// check, which reports a .gitignore missing any of them.
		needed := append(slices.Clone(agentsGitignoreCarveOuts),
			// #85: local tracker issues are committed with the code by
			// default; add .itervox/issues/ after these lines to keep them
			// private.
			"!.itervox/issues/",
			"!.itervox/issues/**",
			// #251: saved task templates are committed with the code.
			"!.itervox/tasks/",
			"!.itervox/tasks/**",
			// #157: the project rules layer is committed with the code.
			"!.itervox/rules.json",
			// Packs (docs/design/packs.md §7): installed packs and their
			// lock are committed, so the whole team gets the same packs.
			"!.itervox/packs/",
			"!.itervox/packs/**",
			"!.itervox/packs.lock.json",
		)
		for _, line := range needed {
			if !containsLine(lines, line) {
				lines = append(lines, line)
				changed = true
			}
		}
	}
	// #157 — the project-local rules layer is the operator's own and is
	// never committed (idempotent). After any carve-out above, so it wins.
	for _, entry := range []string{rulesLocalGitignoreEntry, settingsLocalGitignoreEntry} {
		if !containsLine(lines, entry) {
			lines = append(lines, entry)
			changed = true
		}
	}
	// gaps_11 G-19 — migration backups written by `itervox init --update`
	// must never be committed; ensure the ignore entry exists (idempotent).
	if !containsLine(lines, "WORKFLOW.md.bak") {
		lines = append(lines, "WORKFLOW.md.bak")
		changed = true
	}
	// CORE-149 — the inter-process WORKFLOW.md edit lock's sidecar file is
	// transient runtime state; never commit it (idempotent).
	if !containsLine(lines, workflowLockGitignoreEntry) {
		lines = append(lines, workflowLockGitignoreEntry)
		changed = true
	}
	if !changed {
		return nil
	}
	if err := atomicfs.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	return nil
}

// insideGitWorkTree reports whether dir or one of its parents holds a .git
// entry (a directory, or the file a worktree or submodule has). No git run.
func insideGitWorkTree(dir string) bool {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return false
	}
	for {
		if _, err := os.Lstat(filepath.Join(abs, ".git")); err == nil {
			return true
		}
		parent := filepath.Dir(abs)
		if parent == abs {
			return false
		}
		abs = parent
	}
}

func rootGitignoreHidesAgents(text string) bool {
	for _, raw := range strings.Split(text, "\n") {
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		line = strings.TrimPrefix(line, "/")
		if line == ".itervox" ||
			line == ".itervox/" ||
			line == ".itervox/*" ||
			line == ".itervox/**" ||
			line == ".itervox/agents" ||
			line == ".itervox/agents/" ||
			line == ".itervox/agents/*" ||
			line == ".itervox/agents/**" {
			return true
		}
	}
	return false
}

func containsLine(lines []string, want string) bool {
	for _, line := range lines {
		if strings.TrimSpace(line) == want {
			return true
		}
	}
	return false
}

// projectSettingsSet reports whether the project or local settings file of
// workflowPath sets key.
func projectSettingsSet(workflowPath, key string) bool {
	return projectSettingsLayerSetting(workflowPath, key) != ""
}

// projectSettingsLayerSetting is the path of the highest of the local and
// project settings files of workflowPath that sets key, "" when neither does
// (a file that does not parse counts as not setting it; the load reports
// it).
func projectSettingsLayerSetting(workflowPath, key string) string {
	for _, path := range []string{config.LocalSettingsPath(workflowPath), config.ProjectSettingsPath(workflowPath)} {
		if data, err := config.ReadSettingsFile(path); err == nil && config.SettingsDataSets(data, key) {
			return path
		}
	}
	return ""
}
