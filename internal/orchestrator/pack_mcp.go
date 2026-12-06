package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/vnovick/itervox/internal/agent"
	"github.com/vnovick/itervox/internal/config"
	"github.com/vnovick/itervox/internal/gitexec"
	"github.com/vnovick/itervox/internal/workspace"
)

// Pack MCP delivery (docs/design/packs.md §5.3). Worker-side, off the event
// loop: the pack's servers, namespaced "<pack>_<server>", reach the run's
// CLI by the backend's route (agent.MCPRouteFor). Values of the servers'
// environment variables are never written: every route names them for the
// CLI to read from its environment, which it inherits from the daemon. A
// run whose backend has no route, or that lacks a required variable, is
// refused before the agent starts.

// packMCPDelivery is what one run's command and environment gain.
type packMCPDelivery struct {
	// args are appended to the agent command for every turn of the run
	// (never to the command an input-required entry records).
	args []string
	// env are NAME=value entries for the agent's environment.
	env []string
}

// packMCPServers namespaces rp's servers for a run and keeps, of each
// server's variables, those the agent will have. A required variable the
// daemon's environment lacks, or the run strips (push: daemon), is an
// error naming every one.
func packMCPServers(rp config.ResolvedPack, unset []string) ([]agent.MCPServer, error) {
	var missing []string
	out := make([]agent.MCPServer, 0, len(rp.MCPServers))
	for _, s := range rp.MCPServers {
		srv := agent.MCPServer{Name: rp.Short + "_" + s.Name, Command: s.Command, Args: slices.Clone(s.Args)}
		have, lacking := config.PackEnvAvailability(s.Env, os.LookupEnv, unset)
		srv.Env = have
		for _, name := range lacking {
			missing = append(missing, s.Name+": "+name)
		}
		out = append(out, srv)
	}
	if len(missing) > 0 {
		return nil, fmt.Errorf("packs: %s: MCP servers need environment variables the agent would not have (%s); set them in the daemon's environment (push: daemon removes forge and tracker credentials)",
			rp.Ref(), strings.Join(missing, ", "))
	}
	return out, nil
}

// preparePackMCP delivers rp's MCP servers to a run on backend in the
// worktree wsPath (workerHost "" for a local run). The returned cleanup
// undoes what it wrote (a temp file, a worktree file it created or
// restores) and is non-nil even on error; report receives what the cleanup
// could not undo.
func preparePackMCP(ctx context.Context, rp config.ResolvedPack, backend, wsPath, workerHost string, report func(string)) (packMCPDelivery, func(), error) {
	var undo []func()
	cleanup := func() {
		for i := len(undo) - 1; i >= 0; i-- {
			undo[i]()
		}
	}
	if len(rp.MCPServers) == 0 {
		return packMCPDelivery{}, cleanup, nil
	}
	if backend == "" {
		backend = config.BackendClaude
	}
	if workerHost != "" {
		return packMCPDelivery{}, cleanup, fmt.Errorf("%w on SSH worker hosts: the pack %s's MCP servers are delivered to local runs only (host %s)", agent.ErrNoMCPRoute, rp.Ref(), workerHost)
	}
	servers, err := packMCPServers(rp, agent.RunEnvFrom(ctx).Unset)
	if err != nil {
		return packMCPDelivery{}, cleanup, err
	}
	route := agent.MCPRouteFor(backend)
	switch route.Kind {
	case agent.MCPRouteConfigFile:
		data, err := agent.ClaudeMCPConfig(servers)
		if err != nil {
			return packMCPDelivery{}, cleanup, err
		}
		// Outside the worktree (nothing for the agent to commit) and private;
		// the system temp dir is writable, so readable, in the sandbox.
		dir, err := os.MkdirTemp("", "itervox-mcp-")
		if err != nil {
			return packMCPDelivery{}, cleanup, fmt.Errorf("packs: MCP config: %w", err)
		}
		undo = append(undo, func() { _ = os.RemoveAll(dir) })
		path := filepath.Join(dir, "mcp.json")
		if err := os.WriteFile(path, data, 0o600); err != nil {
			return packMCPDelivery{}, cleanup, fmt.Errorf("packs: MCP config: %w", err)
		}
		return packMCPDelivery{args: agent.ClaudeMCPArgs(path)}, cleanup, nil
	case agent.MCPRouteFlags:
		args, err := agent.CodexMCPArgs(servers)
		return packMCPDelivery{args: args}, cleanup, err
	case agent.MCPRouteEnv:
		val, err := agent.OpenCodeMCPConfig(servers, os.Getenv(agent.OpenCodeConfigEnv))
		if err != nil {
			return packMCPDelivery{}, cleanup, err
		}
		return packMCPDelivery{env: []string{agent.OpenCodeConfigEnv + "=" + val}}, cleanup, nil
	case agent.MCPRouteWorktreeFile:
		restore, err := writeCursorMCP(ctx, rp, servers, wsPath, report)
		undo = append(undo, restore)
		if err != nil {
			return packMCPDelivery{}, cleanup, err
		}
		return packMCPDelivery{args: []string{agent.CursorApproveMCPsFlag}}, cleanup, nil
	}
	return packMCPDelivery{}, cleanup, fmt.Errorf("%w on %s: the pack %s's profiles need MCP servers, and %s", agent.ErrNoMCPRoute, backend, rp.Ref(), route.Note)
}

// errCursorRepoMCP marks a Cursor run refused because the repository has
// its own .cursor/mcp.json and the local layer did not opt in.
var errCursorRepoMCP = errors.New("the repository has its own " + agent.CursorMCPFile)

// cursorRepoMCP inspects the .cursor/mcp.json of the checkout at dir the
// way a Cursor run of rp's profiles does: exists is false when there is
// none; err is the refusal when there is something a run may not use (not
// a regular file, or the repository's own file without the local layer's
// cursor_approve_repo_mcps).
func cursorRepoMCP(dir string, rp config.ResolvedPack) (info os.FileInfo, exists bool, err error) {
	target := filepath.Join(dir, filepath.FromSlash(agent.CursorMCPFile))
	info, err = os.Lstat(target)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return nil, false, nil
	case err != nil:
		return nil, true, err
	case !info.Mode().IsRegular():
		return info, true, fmt.Errorf("%w: %s in the worktree is not a regular file", agent.ErrNoMCPRoute, agent.CursorMCPFile)
	case !rp.CursorApproveRepoMCPs:
		return info, true, fmt.Errorf("%w on cursor: %w, and --approve-mcps would start its servers too in an unattended run; run the pack's profile on another backend, or set packs[].cursor_approve_repo_mcps: true for %s in .itervox/settings.local.jsonc",
			agent.ErrNoMCPRoute, errCursorRepoMCP, rp.Name)
	}
	return info, true, nil
}

// CursorRepoMCPRefusal is the refusal a Cursor run of rp's profiles meets
// in a checkout at dir because of its .cursor/mcp.json, nil when none:
// doctor reports the run's own rule.
func CursorRepoMCPRefusal(dir string, rp config.ResolvedPack) error {
	_, _, err := cursorRepoMCP(dir, rp)
	return err
}

// writeCursorMCP writes the run's servers into the worktree's
// .cursor/mcp.json (design §5.3). Without a repository file: a new file, in
// info/exclude, removed after the run. With one: refused unless the local
// layer set cursor_approve_repo_mcps (--approve-mcps would approve the
// repository's servers too); then merged into a copy, hidden from `git add`
// with --skip-worktree (a failure to hide it refuses the run before
// anything is written), and restored after the run. The returned restore
// is non-nil even on error; what it cannot undo goes to report.
func writeCursorMCP(ctx context.Context, rp config.ResolvedPack, servers []agent.MCPServer, wsPath string, report func(string)) (func(), error) {
	var undo []func()
	restore := func() {
		for i := len(undo) - 1; i >= 0; i-- {
			undo[i]()
		}
	}
	if wsPath == "" {
		return restore, fmt.Errorf("%w: a Cursor run without a worktree has nowhere to put %s", agent.ErrNoMCPRoute, agent.CursorMCPFile)
	}
	target := filepath.Join(wsPath, filepath.FromSlash(agent.CursorMCPFile))
	info, exists, err := cursorRepoMCP(wsPath, rp)
	if err != nil {
		return restore, err
	}
	if !exists {
		created, err := ensureWorktreeDirs(wsPath, ".cursor")
		undo = append(undo, func() {
			for i := len(created) - 1; i >= 0; i-- {
				_ = os.Remove(created[i])
			}
		})
		if err != nil {
			return restore, err
		}
		if err := workspace.ExcludePaths(ctx, wsPath, []string{"/" + agent.CursorMCPFile}); err != nil {
			return restore, fmt.Errorf("packs: keep %s out of commits: %w", agent.CursorMCPFile, err)
		}
		data, err := agent.CursorMCPConfig(servers, nil)
		if err != nil {
			return restore, err
		}
		undo = append(undo, func() { _ = os.Remove(target) })
		if err := os.WriteFile(target, data, 0o644); err != nil {
			return restore, err
		}
		return restore, nil
	}
	orig, err := os.ReadFile(target)
	if err != nil {
		return restore, err
	}
	merged, err := agent.CursorMCPConfig(servers, orig)
	if err != nil {
		return restore, err
	}
	// A tracked file changed for the run must not be committed by it: a
	// failure to hide it refuses the run before the merged copy exists.
	if out, err := gitexec.Command(ctx, wsPath, "update-index", "--skip-worktree", "--", agent.CursorMCPFile).CombinedOutput(); err != nil {
		return restore, fmt.Errorf("packs: hide the merged %s from commits (git update-index --skip-worktree): %w: %s", agent.CursorMCPFile, err, strings.TrimSpace(string(out)))
	}
	undo = append(undo, func() {
		if err := retryRestore(func() error { return os.WriteFile(target, orig, info.Mode().Perm()) }); err != nil {
			// Keep skip-worktree: the merged copy stays out of commits.
			report(fmt.Sprintf("packs: could not restore the repository's %s in %s after the run (%v): it still holds the pack's servers and is hidden from git (skip-worktree); restore it with `git checkout -- %s` and `git update-index --no-skip-worktree -- %s`",
				agent.CursorMCPFile, wsPath, err, agent.CursorMCPFile, agent.CursorMCPFile))
			return
		}
		err := retryRestore(func() error {
			gctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			if out, err := gitexec.Command(gctx, wsPath, "update-index", "--no-skip-worktree", "--", agent.CursorMCPFile).CombinedOutput(); err != nil {
				return fmt.Errorf("%w: %s", err, strings.TrimSpace(string(out)))
			}
			return nil
		})
		if err != nil {
			report(fmt.Sprintf("packs: restored %s in %s but could not clear its skip-worktree bit (%v): later changes to it stay hidden from git until `git update-index --no-skip-worktree -- %s`",
				agent.CursorMCPFile, wsPath, err, agent.CursorMCPFile))
		}
	})
	if err := os.WriteFile(target, merged, info.Mode().Perm()); err != nil {
		return restore, err
	}
	return restore, nil
}

// restoreAttempts / restoreBackoff bound how a run's cleanup retries a
// restore that failed (a held index.lock, a transient I/O error).
var (
	restoreAttempts = 3
	restoreBackoff  = 200 * time.Millisecond
)

// retryRestore runs fn until it succeeds or restoreAttempts have failed,
// and returns the last error.
func retryRestore(fn func() error) error {
	var err error
	for i := range restoreAttempts {
		if err = fn(); err == nil {
			return nil
		}
		if i < restoreAttempts-1 {
			time.Sleep(restoreBackoff)
		}
	}
	return err
}
