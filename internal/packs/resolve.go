package packs

import (
	"errors"
	"fmt"
	"log/slog"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"

	"github.com/vnovick/itervox/internal/agent"
	"github.com/vnovick/itervox/internal/config"
)

// The resolver config.Load calls for a configuration that enables packs.
// Registering it here means every binary that links this package resolves
// packs, and one that does not fails closed (config.ErrNoPackSupport).
func init() {
	config.RegisterPackResolver(func(cfg *config.Config) error { return Resolve(cfg, DaemonVersion()) })
}

var daemonVersion atomic.Value

// SetDaemonVersion records the running daemon's version, against which a
// pack's itervox range is checked. cmd/itervox sets it from its build
// version before anything loads a configuration.
func SetDaemonVersion(v string) { daemonVersion.Store(v) }

// DaemonVersion is the version SetDaemonVersion recorded, "dev" before.
func DaemonVersion() string {
	if v, ok := daemonVersion.Load().(string); ok && v != "" {
		return v
	}
	return "dev"
}

// Resolve resolves cfg.PackEntries: for each enabled pack it picks the
// highest locked version in the entry's range, checks the installed files
// against the lock and validates them, adds the pack's profiles under
// "<packname>.<profile>" (a project profile of the same name wins), records
// its playbooks and rules for the loaders, applies the permissions envelope
// as the defaults of its profiles and refuses project settings that loosen
// it (unless the local layer sets override_permissions).
func Resolve(cfg *config.Config, daemonVersion string) error {
	if len(cfg.PackEntries) == 0 {
		return nil
	}
	lock, err := ReadLock(cfg.WorkflowPath)
	if err != nil {
		return err
	}
	shorts := map[string]string{}
	for _, e := range cfg.PackEntries {
		p, le, err := selectInstalled(cfg.WorkflowPath, lock, e, daemonVersion)
		if err != nil {
			return err
		}
		m := p.Manifest
		if other, dup := shorts[m.Short()]; dup {
			return fmt.Errorf("packs: %s and %s share the namespace %q; enable only one of them", other, m.Name, m.Short())
		}
		shorts[m.Short()] = m.Name
		rp, err := addPack(cfg, p, e, le.Source)
		if err != nil {
			return err
		}
		cfg.Packs = append(cfg.Packs, rp)
	}
	return nil
}

// selectInstalled picks and verifies the installed version of an entry.
func selectInstalled(workflowPath string, lock Lock, e config.PackEntry, daemonVersion string) (Pack, LockEntry, error) {
	rng, err := ParseRange(e.Version)
	if err != nil {
		return Pack{}, LockEntry{}, fmt.Errorf("packs: packs entry %s: %w", e.Name, err)
	}
	installed := lock.Versions(e.Name)
	bestRaw := SelectVersion(installed, &rng)
	if bestRaw == "" {
		have := "none installed"
		if len(installed) > 0 {
			have = "installed: " + strings.Join(installed, ", ")
		}
		return Pack{}, LockEntry{}, fmt.Errorf("packs: pack %s: no installed version matches %q (%s); run `itervox pack install <dir|zip>`", e.Name, e.Version, have)
	}
	entry, _ := lock.Find(e.Name, bestRaw)
	dir, err := InstallDir(workflowPath, e.Name, bestRaw)
	if err != nil {
		return Pack{}, LockEntry{}, err
	}
	p, err := ValidateDir(dir, daemonVersion)
	if err != nil {
		var mm *LockMismatchError
		if _, verr := VerifyInstalled(dir, entry); errors.As(verr, &mm) {
			return Pack{}, LockEntry{}, mm
		}
		return Pack{}, LockEntry{}, err
	}
	if err := compareLock(p.Files, entry); err != nil {
		return Pack{}, LockEntry{}, err
	}
	if p.Manifest.Name != e.Name || p.Manifest.Version != bestRaw {
		return Pack{}, LockEntry{}, fmt.Errorf("packs: %s holds %s, not %s@%s", dir, p.Manifest.Ref(), e.Name, bestRaw)
	}
	return p, entry, nil
}

// addPack adds one validated pack to cfg and returns its resolved record.
func addPack(cfg *config.Config, p Pack, e config.PackEntry, source string) (config.ResolvedPack, error) {
	m := p.Manifest
	short := m.Short()
	rp := config.ResolvedPack{
		Name: m.Name, Short: short, Version: m.Version, Dir: p.Dir, LockHash: p.Hash, Source: source,
		Permissions:           m.envelope(),
		OverridePermissions:   e.OverridePermissions,
		CursorApproveRepoMCPs: e.CursorApproveRepoMCPs,
		Backends:              m.Backends,
		RequiredTools:         m.Requires.Tools,
		RequiredEnv:           m.Requires.Env,
	}
	for _, s := range m.Provides.Skills {
		rp.Skills = append(rp.Skills, path.Clean(s))
	}
	skills, err := p.skillFiles()
	if err != nil {
		return rp, fmt.Errorf("packs: %s: provides.skills: %w", m.Ref(), err)
	}
	rp.SkillFiles = skills
	for _, srv := range p.MCPServers {
		rp.MCPServers = append(rp.MCPServers, config.PackMCPServer{
			Name: srv.Name, Command: srv.Command, Args: slices.Clone(srv.Args), Env: slices.Clone(srv.Env),
		})
	}
	// Runs read the rules and playbooks from these bytes, checked against
	// the lock now, never from the pack directory again.
	if m.Provides.Rules != "" {
		data, err := p.readVerified(m.Provides.Rules)
		if err != nil {
			return rp, fmt.Errorf("packs: %s: provides.rules: %w", m.Ref(), err)
		}
		rp.RulesFile, rp.RulesData = filepath.Join(p.Dir, filepath.FromSlash(path.Clean(m.Provides.Rules))), data
	}
	for _, rel := range m.Provides.Playbooks {
		data, err := p.readVerified(rel)
		if err != nil {
			return rp, fmt.Errorf("packs: %s: provides.playbooks: %w", m.Ref(), err)
		}
		base := strings.TrimSuffix(path.Base(rel), ".md")
		rp.Playbooks = append(rp.Playbooks, config.PackPlaybook{Name: short + "." + base, Path: filepath.Join(p.Dir, filepath.FromSlash(path.Clean(rel))), Data: data})
	}
	if m.Provides.MCP != "" {
		rp.MCPFile = filepath.Join(p.Dir, filepath.FromSlash(path.Clean(m.Provides.MCP)))
	}
	if m.Provides.Automations != "" {
		rp.AutomationsFile = filepath.Join(p.Dir, filepath.FromSlash(path.Clean(m.Provides.Automations)))
	}
	if m.Provides.Evals != "" {
		rp.EvalsDir = filepath.Join(p.Dir, filepath.FromSlash(path.Clean(m.Provides.Evals)))
	}

	enabled := sortedKeys(m.Provides.Profiles)
	if len(e.Profiles) > 0 {
		for _, name := range e.Profiles {
			if _, ok := m.Provides.Profiles[name]; !ok {
				return rp, fmt.Errorf("packs: packs entry %s: profiles: %q is not a profile of %s (it has %s)", e.Name, name, m.Ref(), strings.Join(enabled, ", "))
			}
		}
		enabled = slices.Clone(e.Profiles)
		slices.Sort(enabled)
		enabled = slices.Compact(enabled) // a name listed twice is one profile
	}
	if cfg.Agent.Profiles == nil {
		cfg.Agent.Profiles = map[string]config.AgentProfile{}
	}
	for _, name := range enabled {
		ns := short + "." + name
		if proj, ok := cfg.Agent.Profiles[ns]; ok {
			// A project profile with the full name replaces the pack's; the
			// envelope still bounds it and fills what it leaves unset.
			cfg.Agent.Profiles[ns] = withEnvelopeDefaults(proj, rp.Permissions)
			rp.ShadowedProfiles = append(rp.ShadowedProfiles, ns)
			continue
		}
		prof, err := packProfile(p, name, rp)
		if err != nil {
			return rp, err
		}
		cfg.Agent.Profiles[ns] = prof
		rp.Profiles = append(rp.Profiles, ns)
		if sk := m.Provides.Profiles[name].Skills; len(sk) > 0 {
			if rp.ProfileSkills == nil {
				rp.ProfileSkills = map[string][]string{}
			}
			rp.ProfileSkills[ns] = slices.Clone(sk)
		}
	}
	for _, r := range m.Provides.ReviewerChain {
		if slices.Contains(enabled, r) {
			rp.ReviewerChain = append(rp.ReviewerChain, short+"."+r)
		}
	}
	// The pack's reviewer chain is the project's only when it names none.
	if len(rp.ReviewerChain) > 0 && cfg.Agent.ReviewerProfile == "" && len(cfg.Agent.ReviewerProfiles) == 0 {
		cfg.Agent.ReviewerProfiles = slices.Clone(rp.ReviewerChain)
		cfg.Agent.ReviewerProfile = rp.ReviewerChain[0]
	}
	if err := applyEnvelope(cfg, &rp); err != nil {
		return rp, err
	}
	return rp, nil
}

// packProfile builds the AgentProfile of one pack profile.
func packProfile(p Pack, name string, rp config.ResolvedPack) (config.AgentProfile, error) {
	m := p.Manifest
	def := m.Provides.Profiles[name]
	backend, err := profileBackend(m, def)
	if err != nil {
		return config.AgentProfile{}, fmt.Errorf("packs: %s: profile %s: %w", m.Ref(), name, err)
	}
	soulPath := filepath.Join(p.Dir, filepath.FromSlash(path.Clean(def.SoulFile)))
	instrPath := filepath.Join(p.Dir, filepath.FromSlash(path.Clean(def.InstructionsFile)))
	soul, err := p.readVerified(def.SoulFile)
	if err != nil {
		return config.AgentProfile{}, fmt.Errorf("packs: %s: profile %s: soul_file: %w", m.Ref(), name, err)
	}
	instr, err := p.readVerified(def.InstructionsFile)
	if err != nil {
		return config.AgentProfile{}, fmt.Errorf("packs: %s: profile %s: instructions_file: %w", m.Ref(), name, err)
	}
	command, err := ComposeCommand(backend, def.Models[backend], def.Args[backend])
	if err != nil {
		return config.AgentProfile{}, fmt.Errorf("packs: %s: profile %s: %w", m.Ref(), name, err)
	}
	others, err := backendCommands(m, def, backend)
	if err != nil {
		return config.AgentProfile{}, fmt.Errorf("packs: %s: profile %s: %w", m.Ref(), name, err)
	}
	enabled := true
	return withEnvelopeDefaults(config.AgentProfile{
		Command:          command,
		BackendCommands:  others,
		SoulFile:         soulPath,
		InstructionsFile: instrPath,
		Soul:             strings.TrimSpace(string(soul)),
		Instructions:     strings.TrimSpace(string(instr)),
		Backend:          backend,
		Enabled:          &enabled,
		RequireEvidence:  config.NormalizeEvidenceChecks(def.RequireEvidence),
		Verify:           m.VerifyChecks(name),
		Pack:             rp.Ref(),
	}, rp.Permissions), nil
}

// profileBackend is the backend a pack profile runs on: its own, else the
// first backend the pack lists that this daemon can run. A listed backend
// the daemon cannot run (omp, until it has a runner) falls back to the next
// one it can.
func profileBackend(m Manifest, def Profile) (string, error) {
	if def.Backend != "" && config.IsSupportedBackend(def.Backend) {
		return def.Backend, nil
	}
	for _, b := range PackBackends {
		if _, listed := m.Backends[b]; listed && config.IsSupportedBackend(b) && config.BackendBinary(b) != "" {
			if def.Backend != "" {
				slog.Warn("packs: profile backend is not one this daemon runs; using another the pack supports",
					"pack", m.Ref(), "backend", def.Backend, "using", b)
			}
			return b, nil
		}
	}
	return "", fmt.Errorf("none of its backends (%s) is one this daemon runs (%s)", strings.Join(sortedKeys(m.Backends), ", "), config.SupportedBackendsText())
}

// backendCommands composes a pack profile's command on every other
// backend the pack lists that this daemon runs (design §5.4), so a switch
// of the issue's backend keeps the pack's model and args for the backend it
// moves to. nil when there is no other.
func backendCommands(m Manifest, def Profile, primary string) (map[string]string, error) {
	var out map[string]string
	for _, b := range PackBackends {
		if _, listed := m.Backends[b]; !listed || b == primary || !config.IsSupportedBackend(b) || config.BackendBinary(b) == "" {
			continue
		}
		cmd, err := ComposeCommand(b, def.Models[b], def.Args[b])
		if err != nil {
			return nil, fmt.Errorf("backend %s: %w", b, err)
		}
		if out == nil {
			out = map[string]string{}
		}
		out[b] = cmd
	}
	return out, nil
}

// ComposeCommand is the agent command of a pack profile on backend: the
// backend's CLI, its model flag and the pack's extra arguments (design
// §5.4). A project profile of the same name, with its own command, wins.
// The arguments are quoted the way the local runners start the command
// (agent.AppendCommandArgs, the one quoter): for the login shell, or — with
// no shell — as is, where an argument holding whitespace is an error.
func ComposeCommand(backend, model string, args []string) (string, error) {
	var extra []string
	if model != "" {
		flag := "--model"
		if backend == config.BackendCodex {
			flag = "-m"
		}
		extra = append(extra, flag, model)
	}
	return agent.AppendCommandArgs(config.BackendBinary(backend), append(extra, args...))
}
