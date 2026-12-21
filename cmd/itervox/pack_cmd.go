package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/vnovick/itervox/internal/config"
	"github.com/vnovick/itervox/internal/packs"
)

// `itervox pack` (docs/design/packs.md §11): make, check, install and enable
// packs. Install never runs anything from the pack; it prints what the pack
// asks for (the permissions envelope, the exact verify commands, the MCP
// servers and the tools it needs) and asks before it writes anything.
//
//	itervox pack new DIR --name publisher/name
//	itervox pack validate DIR|ZIP
//	itervox pack install DIR|ZIP [--yes] [--workflow WORKFLOW.md]
//	itervox pack list [--json] [--workflow WORKFLOW.md]
//	itervox pack enable NAME[@RANGE] [--profiles a,b] [--local] [--workflow WORKFLOW.md]
//	itervox pack disable NAME [--local] [--workflow WORKFLOW.md]
//	itervox pack remove NAME@VERSION [--workflow WORKFLOW.md]
//	itervox pack update NAME [--yes] [--workflow WORKFLOW.md]
//	itervox pack import DIR|ZIP --out DIR [--name publisher/name] [--version X.Y.Z] [--agents-md instructions|rules] [--dry-run]
//	itervox pack schema
//
// `pack schema` prints the manifest JSON Schema; `make settings-schema`
// publishes it.
//
//go:generate sh -c "go run . pack schema > ../../site/public/schema/pack.schema.json"

const packUsage = `usage: itervox pack new DIR --name publisher/name
       itervox pack validate DIR|ZIP
       itervox pack install DIR|ZIP [--yes] [--workflow WORKFLOW.md]
       itervox pack list [--json] [--workflow WORKFLOW.md]
       itervox pack enable NAME[@RANGE] [--profiles a,b] [--local] [--workflow WORKFLOW.md]
       itervox pack disable NAME [--local] [--workflow WORKFLOW.md]
       itervox pack remove NAME@VERSION [--workflow WORKFLOW.md]
       itervox pack update NAME [--yes] [--workflow WORKFLOW.md]
       itervox pack import DIR|ZIP --out DIR [--name publisher/name] [--version X.Y.Z] [--agents-md instructions|rules] [--dry-run]
       itervox pack schema`

func init() {
	// The daemon version a pack's itervox range is checked against.
	packs.SetDaemonVersion(version)
}

func runPack(args []string) {
	fatalExit(packCmd(args, os.Stdin, os.Stdout, os.Stderr))
}

// packStdinIsTerminal reports whether install can ask for confirmation; a
// variable for tests.
var packStdinIsTerminal = func() bool { return stdinIsTerminal() }

// packLookPath finds required tools; a variable for tests.
var packLookPath = exec.LookPath

// packCmd runs `itervox pack` and returns the exit code.
func packCmd(args []string, in io.Reader, out, errOut io.Writer) int {
	if len(args) == 0 {
		_, _ = fmt.Fprintln(errOut, packUsage)
		return 2
	}
	sub := args[0]
	fs := flag.NewFlagSet("pack "+sub, flag.ContinueOnError)
	fs.SetOutput(errOut)
	workflow := fs.String("workflow", "WORKFLOW.md", "path to WORKFLOW.md")
	name := fs.String("name", "", "(new, import) the pack's publisher/name")
	yes := fs.Bool("yes", false, "(install, update) install without asking; required without a terminal")
	outDir := fs.String("out", "", "(import) the directory to write the pack into (new or empty)")
	packVersion := fs.String("version", "", "(import) the pack's version (default: the source's, else 0.1.0)")
	agentsMD := fs.String("agents-md", packs.AgentsMDInstructions, "(import) where AGENTS.md goes: instructions or rules")
	dryRun := fs.Bool("dry-run", false, "(import) print the report and validate; write nothing")
	asJSON := fs.Bool("json", false, "(list) print JSON")
	local := fs.Bool("local", false, "(enable, disable) edit .itervox/settings.local.jsonc instead of .itervox/settings.jsonc")
	profilesFlag := fs.String("profiles", "", "(enable) the pack profiles to enable, comma-separated (default: all)")
	var positional []string
	rest := args[1:]
	for len(rest) > 0 {
		if err := fs.Parse(rest); err != nil {
			return 2
		}
		rest = fs.Args()
		if len(rest) > 0 {
			positional = append(positional, rest[0])
			rest = rest[1:]
		}
	}
	need := func(n int) bool {
		if len(positional) != n {
			_, _ = fmt.Fprintln(errOut, packUsage)
			return false
		}
		return true
	}
	switch sub {
	case "schema":
		if !need(0) {
			return 2
		}
		data, err := packs.SchemaJSON()
		if err != nil {
			_, _ = fmt.Fprintf(errOut, "itervox pack schema: %v\n", err)
			return 1
		}
		_, _ = out.Write(data)
		return 0
	case "new":
		if !need(1) {
			return 2
		}
		if err := packs.New(positional[0], *name); err != nil {
			_, _ = fmt.Fprintf(errOut, "itervox pack new: %v\n", err)
			return 1
		}
		_, _ = fmt.Fprintf(out, "Wrote a starter pack %s in %s. Check it with `itervox pack validate %s`.\n", *name, positional[0], positional[0])
		return 0
	case "validate":
		if !need(1) {
			return 2
		}
		return packValidate(positional[0], out, errOut)
	case "install":
		if !need(1) {
			return 2
		}
		return packInstall(*workflow, positional[0], *yes, in, out, errOut)
	case "list":
		if !need(0) {
			return 2
		}
		return packList(*workflow, *asJSON, out, errOut)
	case "enable":
		if !need(1) {
			return 2
		}
		var profiles []string
		for p := range strings.SplitSeq(*profilesFlag, ",") {
			if p = strings.TrimSpace(p); p != "" && !slices.Contains(profiles, p) {
				profiles = append(profiles, p)
			}
		}
		return packEnable(*workflow, positional[0], profiles, *local, out, errOut)
	case "disable":
		if !need(1) {
			return 2
		}
		return packDisable(*workflow, positional[0], *local, out, errOut)
	case "remove":
		if !need(1) {
			return 2
		}
		return packRemove(*workflow, positional[0], out, errOut)
	case "update":
		if !need(1) {
			return 2
		}
		return packUpdate(*workflow, positional[0], *yes, in, out, errOut)
	case "import":
		if !need(1) {
			return 2
		}
		return packImport(positional[0], *outDir, packs.ImportOptions{
			Name: *name, Version: *packVersion, AgentsMD: *agentsMD, DaemonVersion: packs.DaemonVersion(),
		}, *dryRun, out, errOut)
	}
	_, _ = fmt.Fprintln(errOut, packUsage)
	return 2
}

func packValidate(src string, out, errOut io.Writer) int {
	base, err := os.MkdirTemp("", "itervox-pack-validate-")
	if err != nil {
		_, _ = fmt.Fprintf(errOut, "itervox pack validate: %v\n", err)
		return 1
	}
	defer func() { _ = os.RemoveAll(base) }()
	s, err := packs.StageIn(base, src, packs.DaemonVersion())
	if err != nil {
		_, _ = fmt.Fprintf(errOut, "itervox pack validate: %v\n", err)
		return 1
	}
	defer s.Cleanup()
	m := s.Pack.Manifest
	_, _ = fmt.Fprintf(out, "%s is valid: %d files, %s\n", m.Ref(), len(s.Pack.Files), s.Pack.Hash)
	for _, n := range s.Pack.Notes {
		_, _ = fmt.Fprintf(out, "note: %s\n", n)
	}
	return 0
}

// renderPackReview is what install shows before it asks: the envelope, the
// exact verify commands (they run code in the worktree), the MCP servers and
// the tools and variables the pack needs.
func renderPackReview(p packs.Pack, lookPath func(string) (string, error)) string {
	m := p.Manifest
	var b strings.Builder
	fmt.Fprintf(&b, "Pack %s", m.Ref())
	if m.Title != "" {
		fmt.Fprintf(&b, " — %s", m.Title)
	}
	fmt.Fprintf(&b, "\n  license: %s; itervox %s; %d files (%s)\n", m.License, m.Itervox, len(p.Files), p.Hash)
	var backends []string
	for _, k := range packs.PackBackends {
		if v, ok := m.Backends[k]; ok {
			backends = append(backends, k+" ("+v+")")
		}
	}
	fmt.Fprintf(&b, "  backends: %s\n", strings.Join(backends, ", "))
	b.WriteString("\nPermissions envelope (a ceiling for the pack's profiles):\n")
	pm := m.Permissions
	row := func(k, v string) {
		if v != "" {
			fmt.Fprintf(&b, "  %s: %s\n", k, v)
		}
	}
	row("isolation", pm.Isolation)
	row("egress", pm.Egress)
	row("egress_allow", strings.Join(pm.EgressAllow, ", "))
	if pm.EgressDefaults != nil {
		row("egress_defaults", fmt.Sprint(*pm.EgressDefaults))
	}
	row("push", pm.Push)
	row("permission_mode", pm.PermissionMode)
	row("lanes.human", strings.Join(pm.Lanes.Human, ", "))
	row("lanes.second_opinion", strings.Join(pm.Lanes.SecondOpinion, ", "))
	row("allowed_actions", strings.Join(pm.AllowedActions, ", "))
	if pm.IsZero() {
		b.WriteString("  (none: the pack sets no ceiling)\n")
	}
	b.WriteString("\nProfiles and the commands their verify checks run in the worktree:\n")
	names := slices.Sorted(func(yield func(string) bool) {
		for k := range m.Provides.Profiles {
			if !yield(k) {
				return
			}
		}
	})
	for _, n := range names {
		fmt.Fprintf(&b, "  %s.%s\n", m.Short(), n)
		for _, c := range m.VerifyChecks(n) {
			fmt.Fprintf(&b, "    verify %s: %s (timeout %d ms)\n", c.Name, c.Run, c.TimeoutMs)
		}
	}
	if len(p.MCPServers) > 0 {
		b.WriteString("\nMCP servers:\n")
		for _, s := range p.MCPServers {
			fmt.Fprintf(&b, "  %s: %s", s.Name, strings.Join(append([]string{s.Command}, s.Args...), " "))
			if len(s.Env) > 0 {
				fmt.Fprintf(&b, " (env: %s)", strings.Join(s.Env, ", "))
			}
			b.WriteString("\n")
		}
	}
	if len(m.Requires.Tools)+len(m.Requires.Env) > 0 {
		b.WriteString("\nRequires:\n")
		for _, t := range m.Requires.Tools {
			state := "found"
			if _, err := lookPath(t); err != nil {
				state = "NOT on PATH"
			}
			fmt.Fprintf(&b, "  tool %s (%s)\n", t, state)
		}
		for _, e := range m.Requires.Env {
			fmt.Fprintf(&b, "  env %s\n", e)
		}
	}
	for _, n := range p.Notes {
		fmt.Fprintf(&b, "note: %s\n", n)
	}
	return b.String()
}

func packInstall(workflow, src string, yes bool, in io.Reader, out, errOut io.Writer) int {
	s, err := packs.Stage(workflow, src, packs.DaemonVersion())
	if err != nil {
		_, _ = fmt.Fprintf(errOut, "itervox pack install: %v\n", err)
		return 1
	}
	defer s.Cleanup()
	if code, ok := confirmPackInstall("install", workflow, s, yes, in, out, errOut); !ok {
		return code
	}
	e, err := s.Commit(workflow)
	switch {
	case errors.Is(err, packs.ErrAlreadyInstalled):
		_, _ = fmt.Fprintf(out, "%s@%s is already installed with these files.\n", e.Name, e.Version)
		return 0
	case err != nil:
		_, _ = fmt.Fprintf(errOut, "itervox pack install: %v\n", err)
		return 1
	}
	if err := ensureItervoxGitignore(packs.ItervoxDir(workflow)); err != nil {
		_, _ = fmt.Fprintf(errOut, "warning: could not update .itervox/.gitignore: %v\n", err)
	}
	_, _ = fmt.Fprintf(out, "Installed %s@%s (%s), recorded in %s.\nEnable it with `itervox pack enable %s`.\n",
		e.Name, e.Version, e.Hash, packs.LockPath(workflow), e.Name)
	return 0
}

// confirmPackInstall prints the pack review and asks before an install or
// update writes anything; --yes skips the question and is required without
// a terminal. ok is false when nothing may be written (code is then the
// exit code).
func confirmPackInstall(verb, workflow string, s *packs.Staged, yes bool, in io.Reader, out, errOut io.Writer) (int, bool) {
	_, _ = fmt.Fprint(out, renderPackReview(s.Pack, packLookPath))
	if yes {
		return 0, true
	}
	if !packStdinIsTerminal() {
		_, _ = fmt.Fprintf(errOut, "itervox pack %s: --yes is required without a terminal (review the pack above first)\n", verb)
		return 2, false
	}
	target, err := packs.InstallDir(workflow, s.Pack.Manifest.Name, s.Pack.Manifest.Version)
	if err != nil {
		_, _ = fmt.Fprintf(errOut, "itervox pack %s: %v\n", verb, err)
		return 1, false
	}
	_, _ = fmt.Fprintf(out, "\nInstall %s into %s? [y/N] ", s.Pack.Manifest.Ref(), target)
	line, _ := bufio.NewReader(in).ReadString('\n')
	if a := strings.ToLower(strings.TrimSpace(line)); a != "y" && a != "yes" {
		_, _ = fmt.Fprintln(out, "Not installed.")
		return 1, false
	}
	return 0, true
}

// packListRow is one installed pack version as `pack list` shows it.
type packListRow struct {
	Name    string `json:"name"`
	Version string `json:"version"`
	Source  string `json:"source"`
	Hash    string `json:"hash"`
	// Enabled is the range of the packs entry that names this pack, ""
	// when none does; Selected is set on the version that range picks.
	Enabled  string `json:"enabled,omitempty"`
	Selected bool   `json:"selected,omitempty"`
}

func packList(workflow string, asJSON bool, out, errOut io.Writer) int {
	installed, err := packs.Installed(workflow)
	if err != nil {
		_, _ = fmt.Fprintf(errOut, "itervox pack list: %v\n", err)
		return 1
	}
	// Without the packs entries no row can say what is enabled: say so,
	// and fail, rather than list every version as merely installed.
	entries, _, entriesErr := config.ReadPackEntries(workflow)
	if entriesErr != nil {
		_, _ = fmt.Fprintf(errOut, "itervox pack list: cannot tell which packs are enabled: %v\n", entriesErr)
	}
	rows := make([]packListRow, 0, len(installed))
	for _, e := range installed {
		r := packListRow{Name: e.Name, Version: e.Version, Source: e.Source, Hash: e.Hash}
		for _, pe := range entries {
			if pe.Name == e.Name {
				r.Enabled = pe.Version
				sel, err := selectedVersion(installed, pe)
				if err != nil {
					_, _ = fmt.Fprintf(errOut, "itervox pack list: the packs entry for %s: %v\n", pe.Name, err)
					entriesErr = err
				}
				r.Selected = sel == e.Version
			}
		}
		rows = append(rows, r)
	}
	code := 0
	if entriesErr != nil {
		code = 1
	}
	if asJSON {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		if err := enc.Encode(rows); err != nil {
			return 1
		}
		return code
	}
	if len(rows) == 0 {
		_, _ = fmt.Fprintln(out, "No packs installed. Install one with `itervox pack install DIR|ZIP`.")
		return code
	}
	for _, r := range rows {
		state := "installed"
		switch {
		case r.Selected:
			state = "enabled (" + r.Enabled + ")"
		case r.Enabled != "":
			state = "installed; " + r.Enabled + " selects another version"
		}
		if entriesErr != nil {
			state = "installed? (the packs settings did not read)"
		}
		_, _ = fmt.Fprintf(out, "%s@%s\t%s\t%s\n", r.Name, r.Version, state, r.Source)
	}
	return code
}

// selectedVersion is the installed version an entry's range picks
// (packs.SelectVersion, the choice the config load makes); an error when
// the entry's range does not parse, so a caller cannot take "selects
// nothing" for "cannot tell".
func selectedVersion(installed []packs.LockEntry, e config.PackEntry) (string, error) {
	rng, err := packs.ParseRange(e.Version)
	if err != nil {
		return "", err
	}
	return packs.SelectVersion(packs.Lock{Packs: installed}.Versions(e.Name), &rng), nil
}

func packLayer(local bool) string {
	if local {
		return config.LayerLocal
	}
	return config.LayerProject
}

// readLayerPacks reads the packs list a settings layer file sets.
func readLayerPacks(path string) ([]any, error) {
	data, err := config.ReadSettingsFile(path)
	if err != nil {
		return nil, err
	}
	l, _ := data["packs"].([]any)
	return l, nil
}

// layerPacksForEdit is the packs list enable/disable start from. packs is a
// list section: a local file that sets it replaces the project's list whole,
// so a local list started from nothing would silently disable every pack the
// project enables. When the local file sets no list yet, it starts from the
// project's.
func layerPacksForEdit(workflow, layer, path string, out io.Writer) ([]any, error) {
	list, err := readLayerPacks(path)
	if err != nil || layer != config.LayerLocal || list != nil {
		return list, err
	}
	project, err := readLayerPacks(config.ProjectSettingsPath(workflow))
	if err != nil {
		return nil, err
	}
	if len(project) > 0 {
		_, _ = fmt.Fprintf(out, "%s sets no packs list yet; starting from the project's (a local list replaces it whole).\n", path)
	}
	return slices.Clone(project), nil
}

// packRestoreSettings undoes a settings change enable/disable refused; a
// variable so a test can make the restore fail.
var packRestoreSettings = restoreSettingsFile

// writeLayerPacks sets the packs list of a settings layer and loads the
// workflow with it; a change the workflow does not load with is undone (a
// failed undo is reported as one, never as "not made").
func writeLayerPacks(workflow, layer string, list []any, errOut io.Writer, verb string) bool {
	path := config.SettingsLayerPath(workflow, layer)
	// The change is checked by loading the workflow with it; one that
	// cannot be checked is not made (a wrong --workflow path would
	// otherwise write a settings file nothing loads, and report success).
	if _, err := os.Stat(workflow); err != nil {
		_, _ = fmt.Fprintf(errOut, "itervox pack %s: cannot check the change against %s, so it was not made: %v\n", verb, workflow, err)
		return false
	}
	before, readErr := os.ReadFile(path)
	if readErr != nil && !errors.Is(readErr, os.ErrNotExist) {
		_, _ = fmt.Fprintf(errOut, "itervox pack %s: %v\n", verb, readErr)
		return false
	}
	alreadyRefused := isolationAlreadyRefused(workflow)
	// An empty list is written as [], never removed: packs is a list
	// section, so a layer without the key lets a lower layer's list (the
	// project's under a local edit, WORKFLOW.md's under a project edit)
	// apply again, and the pack just disabled would stay enabled.
	value := list
	if value == nil {
		value = []any{}
	}
	if err := config.SetSettings(path, config.SettingAssignment{Key: "packs", Value: value}); err != nil {
		_, _ = fmt.Fprintf(errOut, "itervox pack %s: %v\n", verb, err)
		return false
	}
	if _, err := loadAfterChange(workflow, alreadyRefused); err != nil {
		if rerr := packRestoreSettings(path, before, readErr == nil); rerr != nil {
			_, _ = fmt.Fprintf(errOut, "itervox pack %s: %s does not load with this change (%v), and restoring %s failed: %v; the file still holds the change\n", verb, workflow, err, path, rerr)
			return false
		}
		_, _ = fmt.Fprintf(errOut, "itervox pack %s: %s does not load with this change, so it was not made: %v\n", verb, workflow, err)
		return false
	}
	if layer == config.LayerLocal {
		if err := ensureItervoxGitignore(filepath.Dir(path)); err != nil {
			_, _ = fmt.Fprintf(errOut, "warning: could not make sure %s is gitignored: %v\n", path, err)
		}
	}
	return true
}

func packEnable(workflow, ref string, profiles []string, local bool, out, errOut io.Writer) int {
	name, rng, err := packs.SplitRef(ref)
	if err != nil {
		_, _ = fmt.Fprintf(errOut, "itervox pack enable: %v\n", err)
		return 2
	}
	if rng == "" {
		installed, err := packs.Installed(workflow)
		if err != nil {
			_, _ = fmt.Fprintf(errOut, "itervox pack enable: %v\n", err)
			return 1
		}
		// The newest installed version, a pre-release too ("*" matches no
		// pre-release); "^" + a pre-release still selects it.
		if v := packs.SelectVersion(packs.Lock{Packs: installed}.Versions(name), nil); v != "" {
			rng = "^" + v
		} else {
			_, _ = fmt.Fprintf(errOut, "itervox pack enable: %s is not installed; run `itervox pack install DIR|ZIP` first\n", name)
			return 1
		}
	}
	if _, err := packs.ParseRange(rng); err != nil {
		_, _ = fmt.Fprintf(errOut, "itervox pack enable: %v\n", err)
		return 2
	}
	layer := packLayer(local)
	path := config.SettingsLayerPath(workflow, layer)
	list, err := layerPacksForEdit(workflow, layer, path, out)
	if err != nil {
		_, _ = fmt.Fprintf(errOut, "itervox pack enable: %v\n", err)
		return 1
	}
	entry := map[string]any{"name": name, "version": rng}
	if len(profiles) > 0 {
		ps := make([]any, len(profiles))
		for i, p := range profiles {
			ps[i] = p
		}
		entry["profiles"] = ps
	}
	replaced := false
	for i, e := range list {
		if config.PackEntryName(e) == name {
			// Keep the entry's other keys (override_permissions in the local
			// layer) and change only what enable sets.
			if old, ok := e.(map[string]any); ok {
				for k, v := range old {
					if _, set := entry[k]; !set && k != "profiles" {
						entry[k] = v
					}
				}
			}
			list[i], replaced = entry, true
		}
	}
	if !replaced {
		list = append(list, entry)
	}
	if !writeLayerPacks(workflow, layer, list, errOut, "enable") {
		return 1
	}
	_, _ = fmt.Fprintf(out, "Enabled %s (%s) in %s.\n", name, rng, path)
	if !local {
		if localList, err := readLayerPacks(config.LocalSettingsPath(workflow)); err == nil && localList != nil {
			_, _ = fmt.Fprintf(errOut, "warning: %s also sets packs, and it wins over this file\n", config.LocalSettingsPath(workflow))
		}
	}
	_, _ = fmt.Fprintln(out, "A running daemon reloads it within a few seconds (it watches the settings files).")
	return 0
}

func packDisable(workflow, name string, local bool, out, errOut io.Writer) int {
	layer := packLayer(local)
	path := config.SettingsLayerPath(workflow, layer)
	list, err := layerPacksForEdit(workflow, layer, path, out)
	if err != nil {
		_, _ = fmt.Fprintf(errOut, "itervox pack disable: %v\n", err)
		return 1
	}
	kept := slices.DeleteFunc(slices.Clone(list), func(e any) bool { return config.PackEntryName(e) == strings.TrimSpace(name) })
	if len(kept) == len(list) {
		_, _ = fmt.Fprintf(errOut, "itervox pack disable: %s does not enable %s\n", path, name)
		return 1
	}
	if !writeLayerPacks(workflow, layer, kept, errOut, "disable") {
		return 1
	}
	_, _ = fmt.Fprintf(out, "Disabled %s in %s.\n", name, path)
	return 0
}

func packRemove(workflow, ref string, out, errOut io.Writer) int {
	name, ver, err := packs.SplitRef(ref)
	if err != nil || ver == "" {
		_, _ = fmt.Fprintln(errOut, "itervox pack remove: name the version: NAME@VERSION")
		return 2
	}
	// Fail closed: without the packs entries and the lock, remove cannot
	// tell whether ver is the version a range enables.
	entries, _, err := config.ReadPackEntries(workflow)
	if err != nil {
		_, _ = fmt.Fprintf(errOut, "itervox pack remove: cannot tell whether %s@%s is enabled, so nothing was removed: %v\n", name, ver, err)
		return 1
	}
	installed, err := packs.Installed(workflow)
	if err != nil {
		_, _ = fmt.Fprintf(errOut, "itervox pack remove: cannot tell whether %s@%s is enabled, so nothing was removed: %v\n", name, ver, err)
		return 1
	}
	for _, e := range entries {
		if e.Name != name {
			continue
		}
		sel, err := selectedVersion(installed, e)
		if err != nil {
			_, _ = fmt.Fprintf(errOut, "itervox pack remove: cannot tell whether %s@%s is enabled, so nothing was removed: the packs entry's version %q does not parse: %v\n", name, ver, e.Version, err)
			return 1
		}
		if sel == ver {
			_, _ = fmt.Fprintf(errOut, "itervox pack remove: %s@%s is enabled (%s); `itervox pack disable %s` first\n", name, ver, e.Version, name)
			return 1
		}
	}
	if err := packs.Remove(workflow, name, ver); err != nil {
		_, _ = fmt.Fprintf(errOut, "itervox pack remove: %v\n", err)
		return 1
	}
	_, _ = fmt.Fprintf(out, "Removed %s@%s.\n", name, ver)
	return 0
}
