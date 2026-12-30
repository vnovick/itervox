package agent

import (
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/vnovick/itervox/internal/config"
	"github.com/vnovick/itervox/internal/gitexec"
)

// The sandbox lists (#258), in one place. `itervox doctor` prints them and
// docs/guides/isolation describes them; change all three together.
//
// Paths are relative to the directory named in each list's comment and may
// contain filepath.Match patterns. A path that does not exist when a run
// starts is left out (a write path is not created, a deny path cannot be
// created afterwards because its parent is read-only unless writable by
// another rule).
var (
	// IsolationHomeWrite is the agent CLIs' own state, relative to $HOME:
	// sessions, settings, credentials refresh, caches.
	IsolationHomeWrite = []string{".claude", ".claude.json", ".codex", ".cache",
		".local/share/opencode", ".local/state/opencode", ".config/opencode", ".cursor", ".config/cursor",
		".omp", ".local/share/omp", ".local/state/omp"}

	// IsolationHomeDeny is never readable, relative to $HOME: credentials
	// and the daemon's own per-user token stores and dashboard tokens.
	IsolationHomeDeny = []string{
		".ssh", ".aws", ".gnupg", ".config/gh", ".netrc", ".docker/config.json", ".kube",
		".itervox/hub", ".itervox/logs/*/*/api-token",
	}

	// IsolationProjectDeny is never readable, relative to the directory
	// holding WORKFLOW.md: the daemon's .env, its token files and the
	// signed-checks private key (internal/attest.KeyFileName), which the
	// daemon creates at startup so it exists before any run's policy is
	// built.
	IsolationProjectDeny = []string{".itervox/.env", ".itervox/*token*", ".itervox/attest.key"}

	// IsolationPatchOutHomeDeny is also never readable, relative to $HOME,
	// for a profile with push: daemon (patches only): the stored
	// credentials of git's credential-store helper, glab and hub, on top of
	// IsolationHomeDeny (which already holds ~/.ssh, ~/.config/gh and
	// ~/.netrc). Other runs keep reading them, as before.
	IsolationPatchOutHomeDeny = []string{".git-credentials", ".config/git/credentials", ".config/glab-cli", ".config/hub"}

	// IsolationProjectProtect is the daemon's live policy, relative to the
	// directory holding WORKFLOW.md: readable, never writable, even when a
	// writable path of the run (the workspace, the temp directory,
	// isolation_extra_write) contains it. The workflow file itself is
	// IsolationInputs.WorkflowFile. An agent's own worktree copies of these
	// files are other paths and stay writable; only the files the daemon
	// loads are protected. The token files are already in
	// IsolationProjectDeny and the hub directory in IsolationHomeDeny.
	IsolationProjectProtect = []string{".itervox/settings.jsonc", ".itervox/settings.local.jsonc",
		".itervox/rules.json", ".itervox/rules.local.json", ".referee.yml"}

	// IsolationHomeProtect is the same for the user layers, relative to
	// $HOME.
	IsolationHomeProtect = []string{".itervox/settings.jsonc", ".itervox/rules.json"}
)

// IsolationInputs is what one run's sandbox policy is built from.
type IsolationInputs struct {
	// Workspace is the issue's workspace: writable.
	Workspace string
	// WorkspaceRoot holds every workspace; all of it but Workspace is
	// hidden, so a run cannot read or change another issue's worktree.
	WorkspaceRoot string
	// ProjectDir is the directory holding WORKFLOW.md (IsolationProjectDeny).
	ProjectDir string
	// Home is $HOME (IsolationHomeWrite, IsolationHomeDeny).
	Home string
	// TempDir is the system temp directory: writable.
	TempDir string
	// ExtraWrite / ExtraDeny are the profile's isolation_extra_write and
	// isolation_extra_deny (absolute paths).
	ExtraWrite []string
	ExtraDeny  []string
	// PatchOut is push: daemon: IsolationPatchOutHomeDeny is denied too.
	PatchOut bool
	// AllowWritableRepository is agent.isolation_allow_directory_mode: the
	// sandbox may start in a workspace that holds a git repository
	// Itervox's own git may use (gitexec.RepositoryInReach), the risk that
	// opt-out accepts. Without it PrepareIsolation refuses there.
	AllowWritableRepository bool
	// WorkflowFile is the daemon's WORKFLOW.md (protected like
	// IsolationProjectProtect); empty means ProjectDir/WORKFLOW.md.
	WorkflowFile string
	// PromptFile is agent.prompt_file, the prompt in place of WORKFLOW.md's
	// body (protected like it); empty when unset.
	PromptFile string
	// Egress, when set, closes the network but for its allowlist
	// (agent.egress: allowlist); PrepareIsolation starts the proxy.
	Egress *EgressInputs
}

// IsolationPolicy is what a sandbox enforces. Every path is absolute,
// symlink-resolved and exists. Everything not listed is readable and not
// writable. Where a path is in more than one list, or one list's path lies
// inside another's, the more specific (deeper) rule wins, and on the same
// path Deny wins over Protect over Read over Write.
type IsolationPolicy struct {
	// Write is readable and writable.
	Write []string
	// Read is readable even though it lies inside a denied path (the git
	// directory a worktree shares, under a hidden workspace root).
	Read []string
	// Deny is neither readable nor writable.
	Deny []string
	// Protect is readable and never writable although it lies inside a
	// writable path: the daemon's live policy files (WORKFLOW.md, the
	// settings and rules layers, the referee policy) when a writable path
	// of the run reaches them, and for one that does not exist yet its
	// nearest existing directory, whose existing entries are in Write
	// again (protectAbsent). Only such paths are listed: everything
	// outside Write is read-only already.
	Protect []string `json:",omitempty"`
	// Egress, when set, is the network policy: no network but the proxy
	// (and the bridged local ports). Nil leaves the network open.
	Egress *EgressPolicy
}

// RunIsolationInputs fills IsolationInputs for a run of profile in
// workspace, with this process's $HOME and temp directory. workspaceRoot
// and projectDir are config.Workspace.Root and the WORKFLOW.md directory.
func RunIsolationInputs(workspace, workspaceRoot, projectDir string, profile config.AgentProfile) IsolationInputs {
	home, _ := os.UserHomeDir()
	return IsolationInputs{
		Workspace:     absOrEmpty(workspace),
		WorkspaceRoot: absOrEmpty(workspaceRoot),
		ProjectDir:    absOrEmpty(projectDir),
		Home:          home,
		TempDir:       os.TempDir(),
		ExtraWrite:    profile.IsolationExtraWrite,
		ExtraDeny:     profile.IsolationExtraDeny,
	}
}

// absOrEmpty makes p absolute against the daemon's working directory (a
// relative --workflow path), keeping "" as "".
func absOrEmpty(p string) string {
	if p == "" {
		return ""
	}
	if abs, err := filepath.Abs(p); err == nil {
		return abs
	}
	return p
}

// BuildIsolationPolicy builds a run's policy from in. The workspace's git
// directories are read from its .git file (no git subprocess).
func BuildIsolationPolicy(in IsolationInputs) IsolationPolicy {
	var write, read, deny []string
	if in.Workspace != "" {
		write = append(write, in.Workspace)
		gw, gr := worktreeGitDirs(in.Workspace)
		write = append(write, gw...)
		read = append(read, gr...)
	}
	if in.TempDir != "" {
		write = append(write, in.TempDir)
	}
	write = append(write, joinAll(in.Home, IsolationHomeWrite)...)
	write = append(write, in.ExtraWrite...)

	deny = append(deny, joinAll(in.Home, IsolationHomeDeny)...)
	if in.PatchOut {
		deny = append(deny, joinAll(in.Home, IsolationPatchOutHomeDeny)...)
	}
	deny = append(deny, joinAll(in.ProjectDir, IsolationProjectDeny)...)
	if in.WorkspaceRoot != "" && in.WorkspaceRoot != in.Workspace {
		deny = append(deny, in.WorkspaceRoot)
	}
	deny = append(deny, in.ExtraDeny...)

	p := IsolationPolicy{
		Write: resolveExisting(write),
		Read:  resolveExisting(read),
		Deny:  resolveExisting(expandGlobs(deny)),
	}
	live := livePolicyFiles(in)
	p.Protect = reachableProtect(p, resolveExisting(live))
	p.protectAbsent(live, absOrEmpty(in.Workspace))
	return p
}

// protectAbsent keeps a live policy file that does not exist yet from being
// created: a writable path that reaches it would let the agent write a
// policy layer the daemon then loads (.itervox/rules.local.json,
// .itervox/settings.local.jsonc). The file's nearest existing directory is
// protected (it takes no new entries) and each existing entry in it is put
// back as writable, so only creating something new there is refused —
// what Landlock already does next to any carved-out file. A symlinked entry
// is not put back (a rule on it would grant its target). A directory in the
// run's own workspace is left alone, so the agent can always create files
// in its worktree.
func (p *IsolationPolicy) protectAbsent(live []string, workspace string) {
	if ws, err := filepath.EvalSymlinks(workspace); err == nil {
		workspace = ws
	}
	for _, f := range live {
		if f == "" || !filepath.IsAbs(f) {
			continue
		}
		if _, err := filepath.EvalSymlinks(f); err == nil {
			continue
		}
		dir := nearestExistingDir(filepath.Dir(f))
		if dir == "" || slices.Contains(p.Protect, dir) || (workspace != "" && within(dir, workspace)) {
			continue
		}
		if len(reachableProtect(*p, []string{dir})) == 0 {
			continue // read-only already, or hidden
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		p.Protect = append(p.Protect, dir)
		for _, e := range entries {
			c := filepath.Join(dir, e.Name())
			if e.Type()&os.ModeSymlink != 0 || slices.Contains(p.Protect, c) || slices.Contains(p.Deny, c) || slices.Contains(p.Write, c) {
				continue
			}
			p.Write = append(p.Write, c)
		}
	}
}

// nearestExistingDir is dir, or its nearest existing ancestor,
// symlink-resolved ("" when none resolves).
func nearestExistingDir(dir string) string {
	for {
		if r, err := filepath.EvalSymlinks(dir); err == nil {
			if fi, err := os.Stat(r); err == nil && fi.IsDir() {
				return filepath.Clean(r)
			}
			return ""
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return ""
		}
		dir = parent
	}
}

// livePolicyFiles are the daemon's live policy files for in (they may not
// exist): the workflow file, the prompt file, IsolationProjectProtect and
// IsolationHomeProtect.
func livePolicyFiles(in IsolationInputs) []string {
	var out []string
	wf := in.WorkflowFile
	if wf == "" && in.ProjectDir != "" {
		wf = filepath.Join(in.ProjectDir, "WORKFLOW.md")
	}
	if wf != "" {
		out = append(out, absOrEmpty(wf))
	}
	if in.PromptFile != "" {
		out = append(out, absOrEmpty(in.PromptFile))
	}
	out = append(out, joinAll(in.ProjectDir, IsolationProjectProtect)...)
	return append(out, joinAll(in.Home, IsolationHomeProtect)...)
}

// reachableProtect keeps the files a writable path of p reaches and no
// denied path already hides.
func reachableProtect(p IsolationPolicy, files []string) []string {
	var out []string
	for _, f := range files {
		if slices.ContainsFunc(p.Deny, func(d string) bool { return within(f, d) }) {
			continue
		}
		if slices.ContainsFunc(p.Write, func(w string) bool { return within(f, w) }) {
			out = append(out, f)
		}
	}
	return out
}

// joinAll joins each rel onto base; nothing when base is empty.
func joinAll(base string, rels []string) []string {
	if base == "" {
		return nil
	}
	out := make([]string, 0, len(rels))
	for _, r := range rels {
		out = append(out, filepath.Join(base, r))
	}
	return out
}

// expandGlobs replaces each pattern with its matches (a plain path stays).
func expandGlobs(paths []string) []string {
	var out []string
	for _, p := range paths {
		if !strings.ContainsAny(p, "*?[") {
			out = append(out, p)
			continue
		}
		matches, _ := filepath.Glob(p)
		out = append(out, matches...)
	}
	return out
}

// resolveExisting returns the existing paths, absolute and
// symlink-resolved, without duplicates. A sandbox matches the real path, so
// a symlinked ~/.ssh must be denied where it points.
func resolveExisting(paths []string) []string {
	var out []string
	for _, p := range paths {
		if p == "" || !filepath.IsAbs(p) {
			continue
		}
		r, err := filepath.EvalSymlinks(p)
		if err != nil {
			continue
		}
		out = append(out, filepath.Clean(r))
	}
	return dedupe(out)
}

// dedupe drops repeated entries, keeping the first.
func dedupe(paths []string) []string {
	var out []string
	for _, p := range paths {
		if !slices.Contains(out, p) {
			out = append(out, p)
		}
	}
	return out
}

// worktreeGitDirs returns what a git worktree at ws needs outside itself:
// its private git dir (.git/worktrees/<name>) and the shared objects, refs
// and reflogs as writable, and the shared git dir (config, hooks,
// packed-refs) as readable. A workspace whose .git is a directory (a full
// clone) needs nothing extra. The worktree's .git file is the agent's to
// write, so the dirs it names are granted only once gitexec.LinkedWorktree
// has checked them: the worktree's own private git dir in its repository,
// which names the worktree back. Anything else gets nothing (the agent's
// git then cannot commit) and a warning.
func worktreeGitDirs(ws string) (write, read []string) {
	gitDir, common, err := gitexec.LinkedWorktree(ws)
	if err != nil {
		slog.Warn("isolation: the worktree's .git does not name its own git directory; the sandbox grants no git directory outside the worktree",
			"workspace", ws, "error", err)
		return nil, nil
	}
	if gitDir == "" {
		return nil, nil
	}
	return []string{gitDir, filepath.Join(common, "objects"), filepath.Join(common, "refs"), filepath.Join(common, "logs")},
		[]string{common}
}

// isolationRuleKind is what a rule grants. The order is the tie-break on
// the same path: later kinds are applied later and win.
type isolationRuleKind int

const (
	ruleWrite isolationRuleKind = iota
	ruleRead
	ruleProtect
	ruleDeny
)

// isolationRule is one path of a policy, for the mechanisms that apply
// rules in order (bubblewrap mounts, sandbox-exec's last-match-wins).
type isolationRule struct {
	kind isolationRuleKind
	path string
	dir  bool
}

// orderedRules returns p's paths shallowest first (then write, read, deny
// on the same depth), so applying them in order lets the more specific
// rule win: a workspace re-exposed under the hidden workspace root, a
// ~/.ssh hidden inside a writable home.
func (p IsolationPolicy) orderedRules() []isolationRule {
	var rules []isolationRule
	add := func(kind isolationRuleKind, paths []string) {
		for _, path := range paths {
			fi, err := os.Stat(path)
			if err != nil {
				continue
			}
			rules = append(rules, isolationRule{kind: kind, path: path, dir: fi.IsDir()})
		}
	}
	add(ruleWrite, p.Write)
	add(ruleRead, p.Read)
	add(ruleProtect, p.Protect)
	add(ruleDeny, p.Deny)
	sort.SliceStable(rules, func(i, j int) bool {
		di, dj := pathDepth(rules[i].path), pathDepth(rules[j].path)
		if di != dj {
			return di < dj
		}
		return rules[i].kind < rules[j].kind
	})
	return rules
}

// pathDepth is the number of components in a clean absolute path.
func pathDepth(p string) int {
	if p == "/" {
		return 0
	}
	return strings.Count(p, string(filepath.Separator))
}

// within reports whether p is root or lies under it.
func within(p, root string) bool {
	if root == "/" {
		return true
	}
	return p == root || strings.HasPrefix(p, root+string(filepath.Separator))
}
