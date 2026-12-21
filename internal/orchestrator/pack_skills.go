package orchestrator

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/vnovick/itervox/internal/config"
	"github.com/vnovick/itervox/internal/workspace"
)

// Pack skills delivery (docs/design/packs.md §5.2). Worker-side, off the
// event loop: before a pack profile's run the worker writes the profile's
// skills into the worktree under both directories the backends read, as
// "<pack>.<skill>", adds them to the repository's info/exclude so they never
// reach a commit, and removes them when the run ends, however it ends. A
// backend the pack lists as `inlined` gets no files: the prompt's `## Skills`
// block names each skill and its SKILL.md inside the installed pack.

// packSkillRoots are the worktree directories the delivered skills go in:
// .agents/skills (Codex, Cursor CLI, OpenCode, omp) and .claude/skills
// (Claude Code, Cursor CLI, OpenCode, omp).
var packSkillRoots = []string{".agents/skills", ".claude/skills"}

// packSkillMarker is written into every skill folder the daemon delivers. A
// folder with it is the daemon's (left behind by a run that did not get to
// clean up, e.g. a crash) and is replaced; one without it is the project's
// own and is never touched.
const packSkillMarker = ".itervox-pack-skill"

// errPackSkillCollision marks a run refused because the project already has
// a skill where a pack skill would go.
var errPackSkillCollision = errors.New("pack skill collides with a project skill")

// PackDeliveredTo is the resolved pack whose skills and MCP servers a run
// of prof gets, and whether there is one: the worker's rule, which doctor
// uses too. A project profile that shadows a pack profile is not the
// pack's (no Pack field): it gets no skills or MCP servers.
func PackDeliveredTo(packs []config.ResolvedPack, prof config.AgentProfile) (config.ResolvedPack, bool) {
	return runPack(packs, prof)
}

// runPack is the resolved pack a profile came from (its Pack field), and
// whether there is one. A project profile that shadows a pack profile is
// not the pack's: it gets no skills or MCP servers. cfg.Packs is load-time.
func runPack(packs []config.ResolvedPack, prof config.AgentProfile) (config.ResolvedPack, bool) {
	if prof.Pack == "" {
		return config.ResolvedPack{}, false
	}
	for _, p := range packs {
		if p.Ref() == prof.Pack {
			return p, true
		}
	}
	return config.ResolvedPack{}, false
}

// runPackSkills are the skills a run of profileName uses (the manifest's
// profiles.<name>.skills), in the order the profile lists them.
func runPackSkills(rp config.ResolvedPack, profileName string) []config.PackSkill {
	names := rp.ProfileSkills[profileName]
	out := make([]config.PackSkill, 0, len(names))
	for _, n := range names {
		for _, sk := range rp.SkillFiles {
			if sk.Name == n {
				out = append(out, sk)
				break
			}
		}
	}
	return out
}

// packSkillsInlined reports whether backend receives the pack's skills in
// the prompt instead of as files ("" is claude, the default runner).
func packSkillsInlined(rp config.ResolvedPack, backend string) bool {
	if backend == "" {
		backend = config.BackendClaude
	}
	return rp.Backends[backend] == "inlined"
}

// packSkillsBlock is the `## Skills` prompt block of a run of profileName
// on backend: "" unless the profile comes from a pack, uses skills, and the
// pack lists backend as `inlined`. Pure (load-time data only), so startRun's
// digest, ComposeEvalPrompt and the worker's prompt agree.
func packSkillsBlock(packs []config.ResolvedPack, profileName string, prof config.AgentProfile, backend string) string {
	rp, ok := runPack(packs, prof)
	if !ok || !packSkillsInlined(rp, backend) {
		return ""
	}
	skills := runPackSkills(rp, profileName)
	if len(skills) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("## Skills\n\nSkills from the pack " + rp.Ref() + ". When a skill's description fits the task, read its SKILL.md (and the files it points to) before you act.\n")
	for _, sk := range skills {
		b.WriteString("\n- `" + rp.Short + "." + sk.Name + "`")
		if sk.Description != "" {
			b.WriteString(" — " + sk.Description)
		}
		b.WriteString("\n  File: " + filepath.Join(rp.Dir, filepath.FromSlash(sk.Rel), "SKILL.md"))
	}
	return b.String()
}

// checkInlinedSkills refuses an inlined run whose skill files in the
// installed pack no longer hold the bytes the load checked against the
// lock: the agent reads those files itself.
func checkInlinedSkills(rp config.ResolvedPack, skills []config.PackSkill) error {
	for _, sk := range skills {
		for _, f := range sk.Files {
			p := filepath.Join(rp.Dir, filepath.FromSlash(sk.Rel), filepath.FromSlash(f.Rel))
			data, err := os.ReadFile(p)
			if err != nil {
				return fmt.Errorf("packs: %s: cannot read the skill file %s the prompt points the agent to: %w", rp.Ref(), p, err)
			}
			if !bytes.Equal(data, f.Data) {
				return fmt.Errorf("packs: %s: %s changed since the configuration was loaded (packs.lock.json no longer matches); reload or reinstall the pack", rp.Ref(), p)
			}
		}
	}
	return nil
}

// deliverPackSkills writes skills into the worktree at wsPath for a run
// (both roots, "<short>.<skill>", each with the marker), after adding them
// to info/exclude. It refuses, before writing anything, a project skill of
// the same name or a root that is a symlink. Every read, write and removal
// goes through an os.Root of the worktree, before the run and after it:
// the agent owns the worktree and may have put a symlink anywhere on the
// way (an earlier run's agent, or this run's during the run), and nothing
// outside the worktree is ever written or removed. The returned cleanup
// removes what it wrote (and the root directories it created, when
// empty); it is non-nil even on error and safe to call once; what it
// cannot remove, a folder that now leads outside the worktree included,
// goes to report (a folder left behind keeps its marker, so the next pack
// run replaces it).
func deliverPackSkills(ctx context.Context, wsPath, short string, skills []config.PackSkill, report func(string)) (func(), error) {
	// written and created are relative to the worktree, slash-separated.
	var written, created []string
	cleanup := func() {
		if len(written) == 0 && len(created) == 0 {
			return
		}
		root, err := os.OpenRoot(wsPath)
		if err != nil {
			report(fmt.Sprintf("packs: could not open the worktree %s to remove the delivered skills after the run: %v; later runs in this worktree may still see them", wsPath, err))
			return
		}
		defer func() { _ = root.Close() }()
		for _, rel := range written {
			if err := root.RemoveAll(rel); err != nil {
				report(fmt.Sprintf("packs: could not remove the delivered skill %s in %s after the run: %v; later runs in this worktree may still see it", rel, wsPath, err))
			}
		}
		removeCreatedDirs(root, created, report)
	}
	if len(skills) == 0 {
		return cleanup, nil
	}
	root, err := os.OpenRoot(wsPath)
	if err != nil {
		return cleanup, fmt.Errorf("packs: open the worktree for the pack's skills: %w", err)
	}
	defer func() { _ = root.Close() }()
	var targets, exclude []string
	for _, dir := range packSkillRoots {
		for _, sk := range skills {
			rel := dir + "/" + short + "." + sk.Name
			info, err := root.Lstat(rel)
			switch {
			case errors.Is(err, fs.ErrNotExist):
			case err != nil:
				return cleanup, fmt.Errorf("packs: %s: %w", rel, err)
			case info.IsDir() && existsInRoot(root, rel+"/"+packSkillMarker):
				// Left behind by an earlier run of ours: replaced below.
			default:
				return cleanup, fmt.Errorf("%w: the worktree already has %s (a pack never overwrites a project skill; rename one of them)", errPackSkillCollision, rel)
			}
			targets = append(targets, rel)
			exclude = append(exclude, "/"+rel+"/")
		}
	}
	if err := workspace.ExcludePaths(ctx, wsPath, exclude); err != nil {
		return cleanup, fmt.Errorf("packs: keep delivered skills out of commits: %w", err)
	}
	for _, dir := range packSkillRoots {
		dirs, err := ensureWorktreeDirs(root, dir)
		created = append(created, dirs...)
		if err != nil {
			return cleanup, err
		}
	}
	i := 0
	for range packSkillRoots {
		for _, sk := range skills {
			target := targets[i]
			i++
			if err := root.RemoveAll(target); err != nil {
				return cleanup, err
			}
			written = append(written, target)
			for _, f := range sk.Files {
				if !filepath.IsLocal(filepath.FromSlash(f.Rel)) {
					return cleanup, fmt.Errorf("packs: skill %s: %q is not a path inside the skill", sk.Name, f.Rel)
				}
				p := path.Join(target, f.Rel)
				if err := root.MkdirAll(path.Dir(p), 0o755); err != nil {
					return cleanup, err
				}
				if err := root.WriteFile(p, f.Data, 0o644); err != nil {
					return cleanup, err
				}
			}
			if err := root.WriteFile(target+"/"+packSkillMarker, []byte("delivered by itervox for this run; removed when it ends\n"), 0o644); err != nil {
				return cleanup, err
			}
		}
	}
	return cleanup, nil
}

// ensureWorktreeDirs creates, through root (the worktree), each component
// of rel (slash-separated) that does not exist yet and returns the ones it
// created (outermost first, relative to the worktree). A component that is
// a symlink or not a directory is refused, so nothing is written through
// it.
func ensureWorktreeDirs(root *os.Root, rel string) ([]string, error) {
	var created []string
	cur := ""
	for _, part := range strings.Split(rel, "/") {
		cur = path.Join(cur, part)
		info, err := root.Lstat(cur)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			if err := root.Mkdir(cur, 0o755); err != nil {
				return created, err
			}
			created = append(created, cur)
		case err != nil:
			return created, err
		case !info.IsDir():
			return created, fmt.Errorf("packs: %s in the worktree is not a directory (a symlink or a file); pack files are not written through it", cur)
		}
	}
	return created, nil
}

// removeCreatedDirs removes, through root (the worktree), the directories
// a delivery created (relative to it, innermost first) that are empty
// again. One that is not empty holds something the run or the agent put
// there and stays, as does one that is no longer a directory (the agent
// put a symlink or a file in its place); any other failure, a folder on
// the way that now leads outside the worktree included, goes to report.
func removeCreatedDirs(root *os.Root, created []string, report func(string)) {
	for i := len(created) - 1; i >= 0; i-- {
		rel := created[i]
		d, err := openInRoot(root, rel, true)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err == nil {
			var names []string
			names, err = d.Readdirnames(1)
			_ = d.Close()
			if len(names) > 0 {
				continue
			}
			if errors.Is(err, io.EOF) {
				err = root.Remove(rel)
			}
		}
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			report(fmt.Sprintf("packs: could not remove the directory %s the run created in %s: %v", rel, root.Name(), err))
		}
	}
}

// existsInRoot reports whether rel names anything in root, a symlink
// included (never followed).
func existsInRoot(root *os.Root, rel string) bool {
	_, err := root.Lstat(rel)
	return err == nil
}
