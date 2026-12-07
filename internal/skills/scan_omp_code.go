package skills

import (
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/vnovick/itervox/internal/config"
)

// The omp files that are code or metadata rather than prompt text: custom
// tools, extension modules, rule files, prompt templates and the installed
// plugin registries. Only names, paths and frontmatter are read; no module
// is imported, executed or parsed beyond its file name (a `.json` / `.md`
// tool's `name`, a package.json's `omp.extensions` list, a registry's ids
// and versions). References are to omp's packages/coding-agent/src.

// ompToolExtensions are the custom tool file types omp loads from tools/
// (discovery/helpers.ts CUSTOM_TOOL_EXTENSIONS).
var ompToolExtensions = map[string]bool{
	".json": true, ".md": true, ".ts": true, ".js": true, ".sh": true, ".bash": true, ".py": true,
}

// readOmpTools lists the custom tools in one tools/ directory, one level
// deep (builtin.ts loadTools): a file of a known type, named after the file
// (a `.json` tool's `name`, a `.md` tool's frontmatter `name`), or a
// subdirectory with an index.ts, named after the directory. Dot files are
// skipped (the glob runs with hidden: false).
func readOmpTools(dir, source string) ([]CustomTool, error) {
	entries, err := readDirIfExists(dir)
	if err != nil {
		return nil, err
	}
	var out []CustomTool
	for _, e := range entries {
		name := e.Name()
		if strings.HasPrefix(name, ".") {
			continue
		}
		path := filepath.Join(dir, name)
		fi, statErr := os.Stat(path) // follows a linked tool or package
		if statErr != nil {
			continue
		}
		if fi.IsDir() {
			index := filepath.Join(path, "index.ts")
			if ifi, err := os.Stat(index); err == nil && ifi.Mode().IsRegular() {
				out = append(out, CustomTool{Name: name, Provider: providerOmp, Source: source, FilePath: index})
			}
			continue
		}
		ext := filepath.Ext(name)
		if !fi.Mode().IsRegular() || !ompToolExtensions[ext] {
			continue
		}
		out = append(out, CustomTool{
			Name:     ompToolName(path, name, ext),
			Provider: providerOmp,
			Source:   source,
			FilePath: path,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// ompToolName is customToolFromFile's name: a declarative tool's own
// `name` (JSON field or Markdown frontmatter), else the file name without
// its extension. Executable tools are never opened.
func ompToolName(path, file, ext string) string {
	stem := strings.TrimSuffix(file, ext)
	switch ext {
	case ".json":
		var data struct {
			Name string `json:"name"`
		}
		if body, err := os.ReadFile(path); err == nil && json.Unmarshal(body, &data) == nil && data.Name != "" {
			return data.Name
		}
	case ".md":
		if body, err := os.ReadFile(path); err == nil {
			if front, _, ok := config.SplitMarkdownFrontMatter(body); ok {
				var fm struct {
					Name string `yaml:"name"`
				}
				if yaml.Unmarshal(front, &fm) == nil && strings.TrimSpace(fm.Name) != "" {
					return strings.TrimSpace(fm.Name)
				}
			}
		}
	}
	return stem
}

// readOmpExtensions lists the extension modules of one config directory
// (builtin.ts loadExtensionModules): the modules discovered in
// <configDir>/extensions plus the entries of <configDir>/settings.json's
// `extensions` array, resolved against projectDir (`~` against homeDir).
// Only the `extensions` key of settings.json is read.
func readOmpExtensions(configDir, scope, source, projectDir, homeDir string) ([]Extension, []string, error) {
	var out []Extension
	add := func(path string) {
		out = append(out, Extension{
			Name:        ompExtensionName(path),
			Provider:    providerOmp,
			Source:      source,
			Scope:       scope,
			FilePath:    path,
			NoTrustStep: scope == "project",
		})
	}
	extDir := filepath.Join(configDir, "extensions")
	settings := filepath.Join(configDir, "settings.json")
	watch := []string{extDir, settings}
	paths, err := ompExtensionModulePaths(extDir)
	for _, p := range paths {
		add(p)
	}

	body, readErr := os.ReadFile(settings)
	if readErr != nil && !errors.Is(readErr, fs.ErrNotExist) {
		err = errors.Join(err, readErr)
	}
	if readErr == nil {
		var data struct {
			Extensions []json.RawMessage `json:"extensions"`
		}
		if jsonErr := json.Unmarshal(body, &data); jsonErr != nil {
			slog.Warn("skills: malformed omp settings.json", "path", settings, "err", jsonErr)
		}
		for _, raw := range data.Extensions {
			var entry string
			if json.Unmarshal(raw, &entry) != nil || entry == "" {
				continue // omp warns and skips a non-string entry
			}
			resolved := ompResolveExtensionPath(entry, projectDir, homeDir)
			if fi, statErr := os.Stat(resolved); statErr == nil {
				if fi.IsDir() {
					sub, subErr := ompExtensionModulePaths(resolved)
					if subErr != nil {
						err = errors.Join(err, subErr)
					}
					for _, p := range sub {
						add(p)
					}
				} else {
					add(resolved)
				}
			}
		}
	}
	return out, watch, err
}

// ompResolveExtensionPath expands a leading `~` against homeDir and resolves
// a relative path against projectDir (omp's resolveExtensionPath uses the
// working directory for both scopes).
func ompResolveExtensionPath(raw, projectDir, homeDir string) string {
	switch {
	case raw == "~" && homeDir != "":
		raw = homeDir
	case strings.HasPrefix(raw, "~/") && homeDir != "":
		raw = filepath.Join(homeDir, raw[2:])
	}
	if filepath.IsAbs(raw) {
		return filepath.Clean(raw)
	}
	return filepath.Join(projectDir, raw)
}

// ompExtensionModulePaths is discoverExtensionModulePaths
// (discovery/helpers.ts), one level deep: `*.ts` / `*.js` files, a
// subdirectory's package.json `omp.extensions` (or `pi.extensions`)
// entries, else its index.ts (preferred) or index.js.
func ompExtensionModulePaths(dir string) ([]string, error) {
	entries, err := readDirIfExists(dir)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range entries {
		name := e.Name()
		path := filepath.Join(dir, name)
		fi, statErr := os.Stat(path)
		if statErr != nil {
			continue
		}
		if !fi.IsDir() {
			if ext := filepath.Ext(name); fi.Mode().IsRegular() && (ext == ".ts" || ext == ".js") {
				out = append(out, path)
			}
			continue
		}
		if declared := ompDeclaredExtensions(path); len(declared) > 0 {
			out = append(out, declared...)
			continue
		}
		for _, index := range []string{"index.ts", "index.js"} {
			if ifi, err := os.Stat(filepath.Join(path, index)); err == nil && ifi.Mode().IsRegular() {
				out = append(out, filepath.Join(path, index))
				break
			}
		}
	}
	sort.Strings(out)
	return out, nil
}

// ompDeclaredExtensions reads <dir>/package.json's `omp` (else `pi`)
// manifest `extensions` list and returns the entries that exist; a
// directory entry resolves to its index.ts or index.js.
func ompDeclaredExtensions(dir string) []string {
	body, err := os.ReadFile(filepath.Join(dir, "package.json"))
	if err != nil {
		return nil
	}
	type manifest struct {
		Extensions []json.RawMessage `json:"extensions"`
	}
	var pkg struct {
		Omp *manifest `json:"omp"`
		Pi  *manifest `json:"pi"`
	}
	if json.Unmarshal(body, &pkg) != nil {
		return nil
	}
	m := pkg.Omp
	if m == nil {
		m = pkg.Pi
	}
	if m == nil {
		return nil
	}
	var out []string
	for _, raw := range m.Extensions {
		var rel string
		if json.Unmarshal(raw, &rel) != nil || rel == "" {
			continue
		}
		p := filepath.Join(dir, rel)
		if filepath.IsAbs(rel) {
			p = filepath.Clean(rel)
		}
		fi, err := os.Stat(p)
		if err != nil {
			continue
		}
		if fi.IsDir() {
			found := ""
			for _, index := range []string{"index.ts", "index.js"} {
				if ifi, err := os.Stat(filepath.Join(p, index)); err == nil && ifi.Mode().IsRegular() {
					found = filepath.Join(p, index)
					break
				}
			}
			if found == "" {
				continue
			}
			p = found
		}
		out = append(out, p)
	}
	return out
}

// ompExtensionName is getExtensionNameFromPath: an index file is named
// after its directory, any other file after its base name without the
// extension.
func ompExtensionName(path string) string {
	base := filepath.Base(path)
	if base == "index.ts" || base == "index.js" {
		return filepath.Base(filepath.Dir(path))
	}
	if i := strings.LastIndex(base, "."); i > 0 {
		return base[:i]
	}
	return base
}

// readOmpRules lists rules/*.md and rules/*.mdc (builtin.ts loadRules →
// discoverRuleFromMarkdown): named after the file, `enabled: false` skips
// it, the description is the frontmatter `description`.
func readOmpRules(dir, source string) ([]RuleFile, error) {
	entries, err := readDirIfExists(dir)
	if err != nil {
		return nil, err
	}
	var out []RuleFile
	for _, e := range entries {
		name := e.Name()
		ext := filepath.Ext(name)
		if e.IsDir() || strings.HasPrefix(name, ".") || (ext != ".md" && ext != ".mdc") {
			continue
		}
		path := filepath.Join(dir, name)
		body, err := os.ReadFile(path)
		if err != nil {
			slog.Warn("skills: cannot read omp rule", "path", path, "err", err)
			continue
		}
		rule := RuleFile{
			Name:         strings.TrimSuffix(name, ext),
			Provider:     providerOmp,
			Source:       source,
			FilePath:     path,
			ApproxTokens: len(body) / 4,
		}
		if front, _, ok := config.SplitMarkdownFrontMatter(body); ok {
			var fm struct {
				Description string `yaml:"description"`
				Enabled     *bool  `yaml:"enabled"`
			}
			if err := yaml.Unmarshal(front, &fm); err != nil {
				slog.Warn("skills: malformed omp rule frontmatter", "path", path, "err", err)
			} else {
				if fm.Enabled != nil && !*fm.Enabled {
					continue
				}
				rule.Description = ompDescription(fm.Description)
			}
		}
		out = append(out, rule)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// readOmpPrompts lists prompts/*.md, omp's Codex-format prompt templates
// run from the /prompts: menu (builtin.ts loadPrompts,
// capability/prompt.ts), named after the file.
func readOmpPrompts(dir, source string) ([]Prompt, error) {
	entries, err := readDirIfExists(dir)
	if err != nil {
		return nil, err
	}
	var out []Prompt
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || strings.HasPrefix(name, ".") || filepath.Ext(name) != ".md" {
			continue
		}
		path := filepath.Join(dir, name)
		body, err := os.ReadFile(path)
		if err != nil {
			slog.Warn("skills: cannot read omp prompt", "path", path, "err", err)
			continue
		}
		p := Prompt{
			Name:         strings.TrimSuffix(name, ".md"),
			Provider:     providerOmp,
			Source:       source,
			FilePath:     path,
			ApproxTokens: len(body) / 4,
		}
		if front, _, ok := config.SplitMarkdownFrontMatter(body); ok {
			var fm codexPromptFrontmatter
			if yaml.Unmarshal(front, &fm) == nil {
				p.Description = ompDescription(fm.Description)
			}
		}
		out = append(out, p)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// readOmpPluginRegistry lists the plugins in one installed_plugins.json
// (discovery/helpers.ts parseClaudePluginsRegistry, pushRegistryRoots):
// `{"version": N, "plugins": {"name@marketplace": [{"version", "enabled",
// ...}]}}`. Only ids and versions are read; an id without `@`, an entry
// without installPath and a disabled entry are skipped as omp skips them.
// A missing file is empty.
func readOmpPluginRegistry(path, source string) ([]Plugin, error) {
	body, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	var reg struct {
		Version *float64 `json:"version"`
		Plugins map[string][]struct {
			InstallPath string `json:"installPath"`
			Version     string `json:"version"`
			Enabled     *bool  `json:"enabled"`
		} `json:"plugins"`
	}
	if err := json.Unmarshal(body, &reg); err != nil {
		slog.Warn("skills: unreadable omp plugin registry", "path", path, "err", err)
		return nil, nil
	}
	if reg.Version == nil || reg.Plugins == nil {
		slog.Warn("skills: unreadable omp plugin registry", "path", path,
			"err", "missing version or plugins")
		return nil, nil
	}
	var out []Plugin
	for id, entries := range reg.Plugins {
		if !strings.Contains(id, "@") {
			continue
		}
		for _, entry := range entries {
			if entry.InstallPath == "" || (entry.Enabled != nil && !*entry.Enabled) {
				continue
			}
			version := entry.Version
			if version == "" {
				version = "unknown"
			}
			out = append(out, Plugin{
				Name:     id,
				Version:  version,
				Provider: providerOmp,
				Source:   source,
				FilePath: path,
			})
			break // one row per plugin id
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}
