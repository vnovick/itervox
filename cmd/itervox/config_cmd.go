package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"text/tabwriter"

	"github.com/vnovick/itervox/internal/atomicfs"
	"github.com/vnovick/itervox/internal/config"
)

// `itervox config` (#129) shows the effective settings with the layer each
// came from, and edits the JSONC settings files with their comments kept.
//
//	itervox config show [--workflow WORKFLOW.md] [--json]
//	itervox config set KEY VALUE [--user|--local] [--workflow WORKFLOW.md]
//	itervox config unset KEY [--user|--local] [--workflow WORKFLOW.md]
//	itervox config schema
//
// `config schema` (#158) prints the settings JSON Schema generated from the
// config registry; `make settings-schema` publishes it.
//
//go:generate sh -c "go run . config schema > ../../site/public/schema/settings.schema.json"

const configUsage = `usage: itervox config show [--workflow WORKFLOW.md] [--json]
       itervox config set KEY VALUE [--user|--local] [--workflow WORKFLOW.md]
       itervox config unset KEY [--user|--local] [--workflow WORKFLOW.md]
       itervox config schema`

func runConfig(args []string) {
	fatalExit(configCmd(args, os.Stdout, os.Stderr))
}

// configCmd runs `itervox config` and returns the exit code.
func configCmd(args []string, out, errOut io.Writer) int {
	if len(args) == 1 && args[0] == "schema" {
		return configSchema(out, errOut)
	}
	if len(args) == 0 || (args[0] != "show" && args[0] != "set" && args[0] != "unset") {
		_, _ = fmt.Fprintln(errOut, configUsage)
		return 2
	}
	fs := flag.NewFlagSet("config "+args[0], flag.ContinueOnError)
	fs.SetOutput(errOut)
	workflow := fs.String("workflow", "WORKFLOW.md", "path to WORKFLOW.md")
	asJSON := fs.Bool("json", false, "(show) print JSON")
	user := fs.Bool("user", false, "(set, unset) edit the user file instead of the project's .itervox/settings.jsonc")
	local := fs.Bool("local", false, "(set, unset) edit the gitignored .itervox/settings.local.jsonc instead of the project's .itervox/settings.jsonc")
	// Flags may come before or after the positional arguments.
	var positional []string
	rest := args[1:]
	for len(rest) > 0 {
		if err := fs.Parse(rest); err != nil {
			return 2
		}
		if fs.NArg() == 0 {
			break
		}
		positional = append(positional, fs.Arg(0))
		rest = fs.Args()[1:]
	}

	if *user && *local {
		_, _ = fmt.Fprintln(errOut, "itervox config: --user and --local name different files; pass one")
		return 2
	}

	switch args[0] {
	case "show":
		if len(positional) > 0 {
			_, _ = fmt.Fprintln(errOut, configUsage)
			return 2
		}
		return configShow(*workflow, *asJSON, out, errOut)
	case "set":
		if len(positional) != 2 {
			_, _ = fmt.Fprintln(errOut, configUsage)
			return 2
		}
		return configSet(*workflow, layerFlag(*user, *local), positional[0], parseSettingValue(positional[1]), out, errOut)
	default:
		if len(positional) != 1 {
			_, _ = fmt.Fprintln(errOut, configUsage)
			return 2
		}
		return configSet(*workflow, layerFlag(*user, *local), positional[0], nil, out, errOut)
	}
}

// layerFlag maps the --user/--local flags to the settings layer they edit.
func layerFlag(user, local bool) string {
	switch {
	case user:
		return config.LayerUser
	case local:
		return config.LayerLocal
	}
	return config.LayerProject
}

// configSchema prints the settings JSON Schema (#158).
func configSchema(out, errOut io.Writer) int {
	b, err := config.SettingsSchemaJSON()
	if err != nil {
		_, _ = fmt.Fprintf(errOut, "itervox config schema: %v\n", err)
		return 1
	}
	_, _ = out.Write(b)
	return 0
}

func configShow(workflow string, asJSON bool, out, errOut io.Writer) int {
	settings, err := config.Explain(workflow)
	if err != nil {
		_, _ = fmt.Fprintf(errOut, "itervox config show: %v\n", err)
		return 1
	}
	if asJSON {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		if err := enc.Encode(settings); err != nil {
			_, _ = fmt.Fprintf(errOut, "itervox config show: %v\n", err)
			return 1
		}
		return 0
	}
	tw := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
	_, _ = fmt.Fprintln(tw, "KEY\tVALUE\tLAYER")
	for _, s := range settings {
		layer := s.Layer
		if s.Path != "" {
			layer += " (" + s.Path + ")"
		}
		if s.Note != "" {
			layer += " — " + s.Note
		}
		_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\n", s.Key, truncateSettingValue(formatSettingValue(s.Value)), layer)
	}
	if err := tw.Flush(); err != nil {
		return 1
	}
	// How each agent runs, resolved the way dispatch resolves it: the
	// settings above say what was configured, this says what it adds up to.
	if cfg, err := config.Load(workflow); err == nil {
		_, _ = fmt.Fprint(out, renderRunModes(runModes(cfg.Agent)))
		// The lanes in effect, with doctor's warnings about them.
		var lanes strings.Builder
		renderLanesCheck(&lanes, checkLanes(cfg))
		_, _ = fmt.Fprint(out, lanes.String())
	}
	return 0
}

// renderRunModes is `config show`'s "How agents run" section.
func renderRunModes(modes []profileRunMode) string {
	var b strings.Builder
	b.WriteString("\nHow agents run\n")
	for _, m := range modes {
		fmt.Fprintf(&b, "  %s: %s\n", m.Name, describeRunMode(m))
	}
	if full := fullPermissionNames(modes); len(full) > 0 {
		fmt.Fprintf(&b, "  %s run with full permissions; see %s\n", strings.Join(full, ", "), safetyGuideURL)
	}
	return b.String()
}

// isolationAlreadyRefused reports whether workflow, as it is now, is refused
// for process isolation in directory mode (config.ErrIsolationInDirectoryMode).
func isolationAlreadyRefused(workflow string) bool {
	_, err := config.Load(workflow)
	return errors.Is(err, config.ErrIsolationInDirectoryMode)
}

// loadAfterChange loads workflow as the daemon does, after a settings
// change. A refusal of process isolation in directory mode the workflow
// already had before the change (alreadyRefused) is not the change's
// doing, so the rest of the load decides: a project only itervox run uses
// may work that way, and the daemon refuses it at its own start.
func loadAfterChange(workflow string, alreadyRefused bool) (*config.Config, error) {
	cfg, err := config.Load(workflow)
	if alreadyRefused && errors.Is(err, config.ErrIsolationInDirectoryMode) {
		return config.LoadWith(workflow, config.LoadOptions{OwnWorkspaces: true})
	}
	return cfg, err
}

// configSet sets (value != nil) or removes a key in a settings file, then
// loads the workflow with it; a change the workflow does not load with is
// undone.
func configSet(workflow, layer string, key string, value any, out, errOut io.Writer) int {
	verb := "set"
	if value == nil {
		verb = "unset"
	}
	path := config.SettingsLayerPath(workflow, layer)
	if path == "" {
		_, _ = fmt.Fprintf(errOut, "itervox config %s: the user settings file is off (%s=off) or there is no home directory\n", verb, config.UserSettingsEnv)
		return 1
	}
	before, readErr := os.ReadFile(path)
	if readErr != nil && !errors.Is(readErr, os.ErrNotExist) {
		_, _ = fmt.Fprintf(errOut, "itervox config %s: %v\n", verb, readErr)
		return 1
	}
	alreadyRefused := isolationAlreadyRefused(workflow)
	// An unset only takes a key away: in a workflow that already does not
	// load (a user file holding two project-only keys, say), it is kept even
	// if the workflow still does not load afterwards, so a broken file can be
	// repaired one key at a time.
	_, statErr := os.Stat(workflow)
	brokenBefore := false
	if value == nil && statErr == nil {
		_, loadErr := loadAfterChange(workflow, alreadyRefused)
		brokenBefore = loadErr != nil
	}
	if err := config.SetSetting(path, key, value); err != nil {
		_, _ = fmt.Fprintf(errOut, "itervox config %s: %v\n", verb, err)
		return 1
	}
	// The user file reaches every project, and outside a project there is
	// no load below to refuse a project-only key in it: check it here.
	if layer == config.LayerUser && value != nil { // an unset adds nothing
		data, err := config.ReadSettingsFile(path)
		if err == nil {
			err = config.CheckUserSettings(path, data)
		}
		if err != nil {
			if rerr := restoreSettingsFile(path, before, readErr == nil); rerr != nil {
				_, _ = fmt.Fprintf(errOut, "itervox config %s: %v, and restoring %s failed: %v; the file still holds the change\n", verb, err, path, rerr)
				return 1
			}
			_, _ = fmt.Fprintf(errOut, "itervox config %s: %v; nothing was changed\n", verb, err)
			return 1
		}
	}
	var effective *config.Setting
	var shadowsFront bool
	if statErr == nil {
		cfg, err := loadAfterChange(workflow, alreadyRefused)
		if err != nil && brokenBefore {
			_, _ = fmt.Fprintf(out, "Removed %s from %s.\n", key, path)
			_, _ = fmt.Fprintf(errOut, "itervox config unset: %s still does not load: %v\n", workflow, err)
			return 0
		}
		if err != nil {
			if rerr := restoreSettingsFile(path, before, readErr == nil); rerr != nil {
				_, _ = fmt.Fprintf(errOut, "itervox config %s: %s does not load with this change (%v), and restoring %s failed: %v; the file still holds the change\n", verb, workflow, err, path, rerr)
				return 1
			}
			_, _ = fmt.Fprintf(errOut, "itervox config %s: %s does not load with this change, so it was not made: %v\n", verb, workflow, err)
			return 1
		}
		for _, c := range cfg.FrontMatter.Conflicts {
			shadowsFront = shadowsFront || c.Key == key || strings.HasPrefix(c.Key, key+".")
		}
		settings, err := config.Explain(workflow)
		if err == nil {
			for i := range settings {
				if settings[i].Key == key {
					effective = &settings[i]
				}
			}
		}
		if effective != nil && !effective.Unread && value != nil && config.ValueKind(value) != config.ValueKind(effective.Value) {
			if rerr := restoreSettingsFile(path, before, readErr == nil); rerr != nil {
				_, _ = fmt.Fprintf(errOut, "itervox config set: %s takes a %s, not %s, and restoring %s failed: %v; the file still holds the change\n",
					key, config.ValueKind(effective.Value), formatSettingValue(value), path, rerr)
				return 1
			}
			_, _ = fmt.Fprintf(errOut, "itervox config set: %s takes a %s, not %s; nothing was changed\n",
				key, config.ValueKind(effective.Value), formatSettingValue(value))
			return 1
		}
	}
	if layer == config.LayerLocal {
		if err := ensureItervoxGitignore(filepath.Dir(path)); err != nil {
			_, _ = fmt.Fprintf(errOut, "warning: could not make sure %s is gitignored: %v\n", path, err)
		}
	}
	if value == nil {
		_, _ = fmt.Fprintf(out, "Removed %s from %s.\n", key, path)
	} else {
		_, _ = fmt.Fprintf(out, "Set %s = %s in %s.\n", key, formatSettingValue(value), path)
	}
	switch {
	case value != nil && (effective == nil || effective.Unread):
		_, _ = fmt.Fprintf(errOut, "warning: Itervox does not read %s; check the name (itervox config show lists the settings it reads)\n", key)
	case effective == nil:
	case value == nil:
		_, _ = fmt.Fprintf(out, "%s is now %s (%s layer).\n", key, formatSettingValue(effective.Value), effective.Layer)
	case config.SettingsLayerRank(effective.Layer) > config.SettingsLayerRank(layer):
		_, _ = fmt.Fprintf(errOut, "warning: the %s layer also sets %s (%s), and it wins over this file\n",
			effective.Layer, key, formatSettingValue(effective.Value))
	}
	if shadowsFront && value != nil {
		// #239: the settings file wins over WORKFLOW.md's front matter.
		_, _ = fmt.Fprintf(errOut, "note: WORKFLOW.md's front matter also sets %s; this file wins over it — remove it from WORKFLOW.md (or run `itervox init --update`)\n", key)
	}
	// #245: the daemon watches the settings files, so it reloads once for
	// this write (another process's write is never one of its own).
	_, _ = fmt.Fprintln(out, "A running daemon reloads it within a few seconds (it watches the settings files).")
	return 0
}

// truncateSettingValue keeps the table readable; --json prints values whole.
func truncateSettingValue(s string) string {
	const maxRunes = 60
	if r := []rune(s); len(r) > maxRunes {
		return string(r[:maxRunes-1]) + "…"
	}
	return s
}

// restoreSettingsFile puts a settings file back as it was before a change
// (removes it when it did not exist) and returns why it could not.
func restoreSettingsFile(path string, before []byte, existed bool) error {
	if !existed {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	return atomicfs.WriteFile(path, before, 0o644)
}

// parseSettingValue reads a command-line value as JSON (numbers, true/false,
// lists, objects, quoted strings) and anything else as a plain string.
func parseSettingValue(s string) any {
	dec := json.NewDecoder(strings.NewReader(s))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil || dec.More() {
		return s
	}
	if n, ok := v.(json.Number); ok {
		if i, err := n.Int64(); err == nil {
			return i
		}
		f, _ := n.Float64()
		return f
	}
	if v == nil {
		return s // "null" is not a way to remove a key; use unset
	}
	return v
}

func formatSettingValue(v any) string {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return fmt.Sprint(v)
	}
	return strings.TrimSpace(buf.String())
}
