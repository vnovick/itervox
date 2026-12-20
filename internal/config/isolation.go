package config

import (
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
)

// Isolation modes (#258). A profile's agent runs either as today (none) or
// inside an operating-system sandbox that confines what it may write and
// read (process). The sandbox itself lives in internal/agent/isolation.go.
const (
	// IsolationNone is the default: the agent runs with the daemon user's
	// full filesystem access, exactly as before #258.
	IsolationNone = "none"
	// IsolationProcess runs the agent subprocess (and every child it
	// starts) inside bubblewrap or Landlock on Linux, or sandbox-exec on
	// macOS. When none of those works the run does not start.
	IsolationProcess = "process"
)

// ErrIsolationOnSSHHost is the load error for process isolation combined
// with SSH workers: the sandbox wraps a local subprocess, and an SSH turn's
// local subprocess is ssh itself, so the remote agent would run unconfined.
var ErrIsolationOnSSHHost = errors.New(`config: isolation "process" is not supported on SSH workers yet`)

// ValidateIsolationMode rejects an unknown isolation value. allowEmpty is
// true for a profile, where empty means "inherit agent.isolation".
//
// Unlike permission_mode, an unknown value is a hard error: the only
// fallback would be "none", which is less confined than what the operator
// asked for.
func ValidateIsolationMode(field, mode string, allowEmpty bool) error {
	switch mode {
	case IsolationNone, IsolationProcess:
		return nil
	case "":
		if allowEmpty {
			return nil
		}
	}
	return fmt.Errorf("config: %s must be %q or %q, got %q", field, IsolationNone, IsolationProcess, mode)
}

// ResolveIsolation returns the isolation a profile runs with: its own
// value, or agent.isolation when it sets none, or "none".
func ResolveIsolation(profileMode, defaultMode string) string {
	if m := strings.TrimSpace(profileMode); m != "" {
		return m
	}
	if m := strings.TrimSpace(defaultMode); m != "" {
		return m
	}
	return IsolationNone
}

// IsolatedProfiles returns the enabled profiles that run with process
// isolation, sorted; "(default)" stands for agent.command when
// agent.isolation is process.
func IsolatedProfiles(a AgentConfig) []string {
	var out []string
	for name, p := range a.Profiles {
		if ProfileEnabled(p) && ResolveIsolation(p.Isolation, a.Isolation) == IsolationProcess {
			out = append(out, name)
		}
	}
	sort.Strings(out)
	if a.Isolation == IsolationProcess {
		out = append([]string{"(default)"}, out...)
	}
	return out
}

// ValidateIsolationHosts refuses process isolation when agent.ssh_hosts is
// set (#258): with SSH hosts every dispatch goes to a remote host, where
// the sandbox cannot reach. Sandboxing SSH workers is out of scope for now.
func ValidateIsolationHosts(a AgentConfig) error {
	if len(a.SSHHosts) == 0 {
		return nil
	}
	if names := IsolatedProfiles(a); len(names) > 0 {
		return fmt.Errorf("%w: %s set isolation: process while agent.ssh_hosts is set; "+
			"remove agent.ssh_hosts or set isolation: none for them", ErrIsolationOnSSHHost, strings.Join(names, ", "))
	}
	return nil
}

// ErrIsolationInDirectoryMode is the load error for process isolation in
// directory mode (workspace.worktree: false) without
// agent.isolation_allow_directory_mode.
var ErrIsolationInDirectoryMode = errors.New(`config: isolation "process" needs workspace.worktree: true`)

// ValidateIsolationWorkspace refuses process isolation in directory mode
// (workspace.worktree: false). There each workspace's repository is the
// agent's own, and Itervox's own git in it (the Changes tab, related
// work's diffs of live runs, patches only) runs with that repository's
// settings, which can run programs: a sandboxed agent could have Itervox
// run one outside the sandbox. In worktree mode Itervox names each
// worktree's repository itself (gitexec.TrustWorktrees).
// agent.isolation_allow_directory_mode, honoured only in the local
// settings layer, accepts the risk.
func ValidateIsolationWorkspace(cfg *Config) error {
	if cfg == nil || cfg.Workspace.Worktree || cfg.Agent.IsolationAllowDirectoryMode {
		return nil
	}
	if names := IsolatedProfiles(cfg.Agent); len(names) > 0 {
		return fmt.Errorf("%w: %s set isolation: process while workspace.worktree is false, and in directory mode the agent controls the repository settings Itervox's own git uses there; "+
			"set workspace.worktree: true (with a git repository at workspace.root, or workspace.clone_url), or accept the risk with agent.isolation_allow_directory_mode: true in .itervox/settings.local.jsonc",
			ErrIsolationInDirectoryMode, strings.Join(names, ", "))
	}
	return nil
}

// IsolationDirectoryModeWarning is what the startup log and itervox doctor
// say while agent.isolation_allow_directory_mode lets process isolation run
// in directory mode, "" when it does not (worktree mode, no profile with
// isolation: process, or the setting is off).
func IsolationDirectoryModeWarning(cfg *Config) string {
	if cfg == nil || cfg.Workspace.Worktree || !cfg.Agent.IsolationAllowDirectoryMode {
		return ""
	}
	names := IsolatedProfiles(cfg.Agent)
	if len(names) == 0 {
		return ""
	}
	return fmt.Sprintf("agent.isolation_allow_directory_mode lets %s run with isolation: process in directory mode, where each workspace's repository is the agent's own: "+
		"Itervox's own git there (the Changes tab, related work, patches only) uses settings the sandboxed agent can change, and those can run a program outside the sandbox; "+
		"set workspace.worktree: true to close this", strings.Join(names, ", "))
}

// localOnlyAgentKeys are agent settings honoured only in the local
// settings layer (.itervox/settings.local.jsonc), never committed: a
// committed file must not loosen what the sandbox promises for everyone.
var localOnlyAgentKeys = []string{"isolation_allow_directory_mode"}

// checkLocalOnlyAgentKeys refuses a local-only agent key set to true in
// any layer but the local one, the WORKFLOW.md front matter included, and
// a value that is not true or false in any layer.
func checkLocalOnlyAgentKeys(front map[string]any, layers []settingsLayer) error {
	check := func(data map[string]any, layer string) error {
		agent, _ := asStringMap(data["agent"])
		for _, k := range localOnlyAgentKeys {
			raw, has := agent[k]
			if !has || raw == nil {
				continue
			}
			b, ok := raw.(bool)
			if !ok {
				return fmt.Errorf("config: agent.%s must be true or false", k)
			}
			if b && layer != LayerLocal {
				return fmt.Errorf("config: agent.%s is honoured only in the local settings layer (.itervox/settings.local.jsonc), not the %s layer", k, layerLabel(layer))
			}
		}
		return nil
	}
	if err := check(front, LayerWorkflow); err != nil {
		return err
	}
	for _, l := range layers {
		if err := check(l.data, l.name); err != nil {
			return err
		}
	}
	return nil
}

// profileIsolation is the isolation part of one parsed profile.
type profileIsolation struct {
	Isolation           string
	IsolationExtraWrite []string
	IsolationExtraDeny  []string
}

// profileIsolationFields parses a profile's isolation keys: the mode and
// the two path lists, each entry absolute or starting with ~/.
func profileIsolationFields(m map[string]any, name string) (profileIsolation, error) {
	out := profileIsolation{Isolation: strings.TrimSpace(strField(m, "isolation", ""))}
	if err := ValidateIsolationMode("agent.profiles."+name+".isolation", out.Isolation, true); err != nil {
		return profileIsolation{}, err
	}
	var err error
	if out.IsolationExtraWrite, err = isolationPathsField(m, name, "isolation_extra_write"); err != nil {
		return profileIsolation{}, err
	}
	if out.IsolationExtraDeny, err = isolationPathsField(m, name, "isolation_extra_deny"); err != nil {
		return profileIsolation{}, err
	}
	return out, nil
}

// isolationPathsField reads one path list, expanding ~ and refusing
// relative paths: a sandbox rule must not depend on the daemon's working
// directory.
func isolationPathsField(m map[string]any, name, key string) ([]string, error) {
	raw := strSliceField(m, key, nil)
	if len(raw) == 0 {
		return nil, nil
	}
	out := make([]string, 0, len(raw))
	for _, p := range raw {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		expanded := expandTilde(p)
		if !filepath.IsAbs(expanded) {
			return nil, fmt.Errorf("config: agent.profiles.%s.%s entry %q must be an absolute path or start with ~/", name, key, p)
		}
		out = append(out, filepath.Clean(expanded))
	}
	return out, nil
}
