package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"

	"github.com/vnovick/itervox/internal/agent"
	"github.com/vnovick/itervox/internal/config"
	"gopkg.in/yaml.v3"
)

// runModels is the entrypoint for `itervox models <subcommand>`.
//
// Subcommands:
//
//	list                  print agent.available_models currently in WORKFLOW.md
//	refresh [--backend X] query the configured backend(s) for fresh model lists
//	                      and rewrite agent.available_models in WORKFLOW.md.
//
// The refresh path is the primary "new model just shipped" workflow: an
// operator can run `itervox models refresh` to discover newly-released
// models from Anthropic / OpenAI APIs and have the dashboard's model picker
// pick them up on the next poll. The same logic runs in init's
// generateWorkflow path, so a fresh project gets a current list too.
func runModels(args []string) {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "usage: itervox models <list|refresh> [flags]")
		fatalExit(2)
	}
	sub := args[0]
	rest := args[1:]
	switch sub {
	case "list":
		runModelsList(rest)
	case "refresh":
		runModelsRefresh(rest)
	case "-h", "--help":
		fmt.Println(`usage: itervox models <subcommand> [flags]

Subcommands:
  list                  Print agent.available_models from WORKFLOW.md.
  refresh               Query Anthropic / OpenAI APIs (and the opencode and
                        omp CLIs) for available models and rewrite
                        agent.available_models in WORKFLOW.md.

Refresh flags:
  --workflow PATH       Path to WORKFLOW.md (default: WORKFLOW.md)
  --backend STRING      claude | codex | opencode | omp | all (default: all)
  --dry-run             Print the discovered list; do not write WORKFLOW.md`)
	default:
		fmt.Fprintf(os.Stderr, "itervox models: unknown subcommand %q\n", sub)
		fatalExit(2)
	}
}

func runModelsList(args []string) {
	fs := flag.NewFlagSet("models list", flag.ExitOnError)
	workflowPath := fs.String("workflow", "WORKFLOW.md", "path to WORKFLOW.md")
	_ = fs.Parse(args)

	models, err := readAvailableModels(*workflowPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "itervox models list: %v\n", err)
		fatalExit(1)
	}
	out, _ := json.MarshalIndent(models, "", "  ")
	fmt.Println(string(out))
}

func runModelsRefresh(args []string) {
	fs := flag.NewFlagSet("models refresh", flag.ExitOnError)
	workflowPath := fs.String("workflow", "WORKFLOW.md", "path to WORKFLOW.md")
	backend := fs.String("backend", "all", "claude | codex | opencode | omp | all")
	dryRun := fs.Bool("dry-run", false, "print discovered models; do not write")
	_ = fs.Parse(args)

	if *backend == "" {
		*backend = "all"
	}
	if !IsAcceptedModelBackend(*backend) {
		fmt.Fprintf(os.Stderr, "itervox models refresh: invalid --backend %q (%s)\n", *backend, strings.Join(modelBackendsAccepted(), "|"))
		fatalExit(2)
	}
	discovered := discoverModels(*backend)

	for be, opts := range discovered {
		fmt.Printf("%s: %d model(s)\n", be, len(opts))
		for _, m := range opts {
			fmt.Printf("  - %s  %s\n", m.ID, m.Label)
		}
	}
	if *dryRun {
		return
	}

	merged, err := mergeAvailableModelsIntoWorkflow(*workflowPath, discovered)
	if err != nil {
		fmt.Fprintf(os.Stderr, "itervox models refresh: %v\n", err)
		fatalExit(1)
	}
	fmt.Printf("itervox models refresh: %s updated (claude=%d, codex=%d)\n",
		*workflowPath, len(merged["claude"]), len(merged["codex"]))
}

// readAvailableModels parses just the agent.available_models block from a
// WORKFLOW.md, with the settings layers merged over it (#239), without
// invoking the full config loader. Returns the empty map when the field is
// absent.
func readAvailableModels(workflowPath string) (map[string][]agent.ModelOption, error) {
	data, err := os.ReadFile(workflowPath)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", workflowPath, err)
	}
	front, _, ok := splitWorkflowFrontMatter(string(data))
	if !ok {
		return nil, fmt.Errorf("workflow %s: front matter not found", workflowPath)
	}
	var doc map[string]any
	if err := yaml.Unmarshal([]byte(front), &doc); err != nil {
		return nil, fmt.Errorf("parse front matter: %w", err)
	}
	// #239: a settings file may set agent.available_models, and wins.
	if merged, _, err := config.MergedFrontMatter(workflowPath); err == nil {
		doc = merged
	}
	out := map[string][]agent.ModelOption{}
	a, _ := doc["agent"].(map[string]any)
	if a == nil {
		return out, nil
	}
	am, _ := a["available_models"].(map[string]any)
	if am == nil {
		return out, nil
	}
	for backend, raw := range am {
		list, _ := raw.([]any)
		if list == nil {
			continue
		}
		opts := make([]agent.ModelOption, 0, len(list))
		for _, entry := range list {
			m, _ := entry.(map[string]any)
			if m == nil {
				continue
			}
			id, _ := m["id"].(string)
			label, _ := m["label"].(string)
			if id == "" {
				continue
			}
			opts = append(opts, agent.ModelOption{ID: id, Label: label})
		}
		if len(opts) > 0 {
			out[backend] = opts
		}
	}
	return out, nil
}

// mergeAvailableModelsIntoWorkflow writes the discovered models into
// agent.available_models. For each backend present in `discovered`, the new
// list replaces the old; other backends keep their previous entries. Atomic
// write.
//
// agent.available_models is a settings key: the refresh merges into the
// settings file that sets it, or else writes the project settings file,
// carrying over what WORKFLOW.md's front matter held and removing it there
// (persistSettings). The writes hold the same per-path lock as every
// settings patcher. It is a self-write (CORE-160): the dashboard refresh
// applies the merged list in memory through Orchestrator.SetAvailableModelsCfg,
// so it needs no reload. The CLI (`itervox models refresh`) runs in its own
// process, whose self-write registry the daemon never sees, so a running
// daemon still reloads for it.
func mergeAvailableModelsIntoWorkflow(workflowPath string, discovered map[string][]agent.ModelOption) (map[string][]agent.ModelOption, error) {
	if layer := availableModelsLayer(workflowPath); layer != "" {
		return mergeAvailableModelsIntoSettings(layer, discovered)
	}
	merged, err := readAvailableModels(workflowPath)
	if err != nil {
		return nil, fmt.Errorf("models: %w", err)
	}
	maps.Copy(merged, discovered)
	if err := persistSettings(workflowPath, []setting{{Key: "agent.available_models", Value: availableModelsValue(merged)}}); err != nil {
		return nil, fmt.Errorf("models: update %s: %w", config.ProjectSettingsPath(workflowPath), err)
	}
	return merged, nil
}

// availableModelsValue is merged as the value of agent.available_models in a
// settings file.
func availableModelsValue(merged map[string][]agent.ModelOption) map[string]any {
	value := map[string]any{}
	for backend, opts := range merged {
		entries := make([]any, 0, len(opts))
		for _, m := range opts {
			entry := map[string]any{"id": m.ID}
			if m.Label != "" {
				entry["label"] = m.Label
			}
			entries = append(entries, entry)
		}
		value[backend] = entries
	}
	return value
}

// modelBackendsAccepted returns the set of backends `itervox models refresh`
// understands. Kept narrow so the HTTP handler and the CLI share the same
// validation surface.
func modelBackendsAccepted() []string {
	return []string{"claude", "codex", "opencode", "omp", "all"}
}

// discoverModels lists the models of backend ("claude", "codex",
// "opencode", "omp" or "all"), shared by `itervox models refresh` and the
// dashboard's refresh. Claude and Codex fall back to built-in lists;
// OpenCode's comes from `opencode models` and omp's from
// `omp models --json`, and each is left out of "all" when that finds none
// (the CLI is not installed), so a refresh never blanks a hand-written
// list.
func discoverModels(backend string) map[string][]agent.ModelOption {
	discovered := map[string][]agent.ModelOption{}
	if backend == "claude" || backend == "all" {
		discovered["claude"] = agent.ListClaudeModels()
	}
	if backend == "codex" || backend == "all" {
		discovered["codex"] = agent.ListCodexModels()
	}
	if backend == "opencode" || backend == "all" {
		if list := listOpenCodeModels(); len(list) > 0 || backend == "opencode" {
			discovered["opencode"] = list
		}
	}
	if backend == "omp" || backend == "all" {
		if list := listOMPModels(); len(list) > 0 || backend == "omp" {
			discovered["omp"] = list
		}
	}
	return discovered
}

// listOpenCodeModels is agent.ListOpenCodeModels; a var for tests.
var listOpenCodeModels = agent.ListOpenCodeModels

// listOMPModels is agent.ListOMPModels; a var for tests.
var listOMPModels = agent.ListOMPModels

// IsAcceptedModelBackend reports whether s is one of the recognised
// --backend values. Exposed for the HTTP refresh handler.
func IsAcceptedModelBackend(s string) bool {
	for _, v := range modelBackendsAccepted() {
		if v == s {
			return true
		}
	}
	return false
}

// availableModelsLayer is the highest settings file that sets
// agent.available_models, "" when none does.
func availableModelsLayer(workflowPath string) string {
	names := slices.Clone(config.SettingsLayerNames)
	slices.Reverse(names)
	for _, name := range names {
		path := config.SettingsLayerPath(workflowPath, name)
		if path == "" {
			continue
		}
		if data, err := config.ReadSettingsFile(path); err == nil && config.SettingsDataSets(data, "agent.available_models") {
			return path
		}
	}
	return ""
}

// mergeAvailableModelsIntoSettings is mergeAvailableModelsIntoWorkflow for a
// settings file: refreshed backends replace their list, the others keep
// theirs, and the file keeps its comments (config.SetSetting).
func mergeAvailableModelsIntoSettings(path string, discovered map[string][]agent.ModelOption) (map[string][]agent.ModelOption, error) {
	data, err := config.ReadSettingsFile(path)
	if err != nil {
		return nil, fmt.Errorf("models: %w", err)
	}
	merged := map[string][]agent.ModelOption{}
	agentSection, _ := data["agent"].(map[string]any)
	existing, _ := agentSection["available_models"].(map[string]any)
	for backend, raw := range existing {
		list, _ := raw.([]any)
		for _, entry := range list {
			m, _ := entry.(map[string]any)
			id, _ := m["id"].(string)
			label, _ := m["label"].(string)
			if id != "" {
				merged[backend] = append(merged[backend], agent.ModelOption{ID: id, Label: label})
			}
		}
	}
	maps.Copy(merged, discovered)
	if err := config.SetSetting(path, "agent.available_models", availableModelsValue(merged)); err != nil {
		return nil, fmt.Errorf("models: update %s: %w", path, err)
	}
	return merged, nil
}
