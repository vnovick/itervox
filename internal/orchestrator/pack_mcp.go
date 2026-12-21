package orchestrator

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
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
		// The dir holds a lock for the run, so a dir a killed daemon left
		// behind is told from a live run's and swept (pack_mcp_tempdir.go).
		sweepStalePackMCPDirsOnce()
		dir, release, err := makePackMCPTempDir("")
		if err != nil {
			return packMCPDelivery{}, cleanup, fmt.Errorf("packs: MCP config: %w", err)
		}
		undo = append(undo, func() {
			if err := release(); err != nil {
				report(err.Error())
			}
		})
		path := filepath.Join(dir, packMCPConfigName)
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
		spec, ok := worktreeMCPFiles[backend]
		if !ok {
			return packMCPDelivery{}, cleanup, fmt.Errorf("%w on %s: no project MCP file is known for it", agent.ErrNoMCPRoute, backend)
		}
		restore, err := writeWorktreeMCP(ctx, spec, rp, servers, wsPath, report)
		undo = append(undo, restore)
		if err != nil {
			return packMCPDelivery{}, cleanup, err
		}
		return packMCPDelivery{args: slices.Clone(spec.args)}, cleanup, nil
	}
	return packMCPDelivery{}, cleanup, fmt.Errorf("%w on %s: the pack %s's profiles need MCP servers, and %s", agent.ErrNoMCPRoute, backend, rp.Ref(), route.Note)
}

// worktreeMCPFile is a backend whose MCP route is its CLI's project file
// in the worktree (agent.MCPRouteWorktreeFile).
type worktreeMCPFile struct {
	// name is the CLI as messages name it.
	name string
	// file is the project MCP file relative to the worktree, dir its
	// directory and marker the file next to it that records what a run
	// generated (worktreeMCPLeftover).
	file, dir, marker string
	// build merges the servers into the repository's file (nil for none).
	build func([]agent.MCPServer, []byte) ([]byte, error)
	// args are added to the agent command when the file is written.
	args []string
	// repoFileRefusal is the refusal of a run in a checkout that has its
	// own file, nil when the run may merge into a copy of it.
	repoFileRefusal func(rp config.ResolvedPack) error
}

// worktreeMCPFiles are the backends with a worktree-file MCP route.
var worktreeMCPFiles = map[string]worktreeMCPFile{
	config.BackendCursor: {
		name: "Cursor CLI", file: agent.CursorMCPFile, dir: ".cursor", marker: cursorMCPMarker,
		build: agent.CursorMCPConfig, args: []string{agent.CursorApproveMCPsFlag},
		repoFileRefusal: func(rp config.ResolvedPack) error {
			if rp.CursorApproveRepoMCPs {
				return nil
			}
			return fmt.Errorf("%w on cursor: %w, and --approve-mcps would start its servers too in an unattended run; run the pack's profile on another backend, or set packs[].cursor_approve_repo_mcps: true for %s in .itervox/settings.local.jsonc",
				agent.ErrNoMCPRoute, errCursorRepoMCP, rp.Name)
		},
	},
	// omp loads the repository's own .omp/mcp.json without asking and
	// has no approval flag (agent.OmpMCPFile), so a run merges the pack's
	// servers into a copy of it (design §5.3): that starts no server omp
	// would not start anyway.
	config.BackendOMP: {
		name: "omp", file: agent.OmpMCPFile, dir: ".omp", marker: ompMCPMarker,
		build: agent.OmpMCPConfig,
	},
}

// errCursorRepoMCP marks a Cursor run refused because the repository has
// its own .cursor/mcp.json and the local layer did not opt in.
var errCursorRepoMCP = errors.New("the repository has its own " + agent.CursorMCPFile)

// repoWorktreeMCP inspects the spec's MCP file in the checkout at dir the
// way a run of rp's profiles does: exists is false when there is none (or
// only a file an earlier run left behind); err is the refusal when there
// is something a run may not use (not a regular file, a folder on the way
// that leads outside the checkout, or the repository's own file where spec
// refuses one).
func repoWorktreeMCP(spec worktreeMCPFile, dir string, rp config.ResolvedPack) (os.FileInfo, bool, error) {
	root, err := os.OpenRoot(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, true, err
	}
	defer func() { _ = root.Close() }()
	return repoMCPIn(root, spec, rp)
}

// repoMCPIn is repoWorktreeMCP through root, the checkout: nothing outside
// it is looked at.
func repoMCPIn(root *os.Root, spec worktreeMCPFile, rp config.ResolvedPack) (info os.FileInfo, exists bool, err error) {
	info, err = root.Lstat(spec.file)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil, false, nil
	case err != nil:
		return nil, true, fmt.Errorf("packs: %s in the worktree: %w", spec.file, err)
	case !info.Mode().IsRegular():
		return info, true, fmt.Errorf("%w: %s in the worktree is not a regular file", agent.ErrNoMCPRoute, spec.file)
	case worktreeMCPLeftover(root, spec):
		// Generated by an earlier run whose cleanup could not remove it:
		// not the repository's; the next run replaces it.
		return nil, false, nil
	}
	if spec.repoFileRefusal != nil {
		if err := spec.repoFileRefusal(rp); err != nil {
			return info, true, err
		}
	}
	return info, true, nil
}

// cursorRepoMCP is repoWorktreeMCP for Cursor CLI.
func cursorRepoMCP(dir string, rp config.ResolvedPack) (os.FileInfo, bool, error) {
	return repoWorktreeMCP(worktreeMCPFiles[config.BackendCursor], dir, rp)
}

// CursorRepoMCPRefusal is the refusal a Cursor run of rp's profiles meets
// in a checkout at dir because of its .cursor/mcp.json, nil when none:
// doctor reports the run's own rule.
func CursorRepoMCPRefusal(dir string, rp config.ResolvedPack) error {
	_, _, err := cursorRepoMCP(dir, rp)
	return err
}

// writeWorktreeMCP writes the run's servers into the worktree's project
// MCP file of spec's CLI (design §5.3). Without a repository file: a new
// file, in info/exclude, removed after the run. With one (where spec
// allows it: Cursor only with the local layer's cursor_approve_repo_mcps,
// since --approve-mcps would approve the repository's servers too):
// merged into a copy, hidden from `git add` with --skip-worktree (a
// failure to hide it refuses the run before anything is written), and
// restored after the run. Every read, write and removal goes through an
// os.Root of the worktree, the undo after the run through one opened
// then: the agent may have put a symlink anywhere on the way, and nothing
// outside the worktree is ever written or removed. A write replaces what
// is at the path (writeInRoot), never writes through it. The returned
// restore is non-nil even on error; what it cannot undo goes to report.
func writeWorktreeMCP(ctx context.Context, spec worktreeMCPFile, rp config.ResolvedPack, servers []agent.MCPServer, wsPath string, report func(string)) (func(), error) {
	var undo []func(*os.Root)
	restore := func() {
		if len(undo) == 0 {
			return
		}
		root, err := os.OpenRoot(wsPath)
		if err != nil {
			report(fmt.Sprintf("packs: could not open the worktree %s to undo %s after the run: %v", wsPath, spec.file, err))
			return
		}
		defer func() { _ = root.Close() }()
		for i := len(undo) - 1; i >= 0; i-- {
			undo[i](root)
		}
	}
	if wsPath == "" {
		return restore, fmt.Errorf("%w: a %s run without a worktree has nowhere to put %s", agent.ErrNoMCPRoute, spec.name, spec.file)
	}
	root, err := os.OpenRoot(wsPath)
	if err != nil {
		return restore, fmt.Errorf("packs: open the worktree for %s: %w", spec.file, err)
	}
	defer func() { _ = root.Close() }()
	info, exists, err := repoMCPIn(root, spec, rp)
	if err != nil {
		return restore, err
	}
	if !exists {
		created, err := ensureWorktreeDirs(root, spec.dir)
		undo = append(undo, func(r *os.Root) { removeCreatedDirs(r, created, report) })
		if err != nil {
			return restore, err
		}
		if err := workspace.ExcludePaths(ctx, wsPath, []string{"/" + spec.file, "/" + spec.marker}); err != nil {
			return restore, fmt.Errorf("packs: keep %s out of commits: %w", spec.file, err)
		}
		data, err := spec.build(servers, nil)
		if err != nil {
			return restore, err
		}
		if existsInRoot(root, spec.file) {
			slog.Info("packs: replacing the MCP file an earlier run left behind", "file", spec.file, "worktree", wsPath)
		}
		undo = append(undo, func(r *os.Root) {
			// The file first; the marker goes only once the file is gone, so
			// a file that stays is still recognised as ours by the next run.
			if err := r.Remove(spec.file); err != nil && !errors.Is(err, fs.ErrNotExist) {
				report(fmt.Sprintf("packs: could not remove the generated %s in %s after the run (%v); the next pack run on this worktree replaces it", spec.file, wsPath, err))
				return
			}
			if err := r.Remove(spec.marker); err != nil && !errors.Is(err, fs.ErrNotExist) {
				report(fmt.Sprintf("packs: could not remove %s in %s after the run: %v", spec.marker, wsPath, err))
			}
		})
		sum := sha256.Sum256(data)
		if err := writeInRoot(root, spec.marker, []byte(hex.EncodeToString(sum[:])+"\n"), 0o644); err != nil {
			return restore, err
		}
		if err := writeInRoot(root, spec.file, data, 0o644); err != nil {
			return restore, err
		}
		return restore, nil
	}
	orig, truncated, err := readInRoot(root, spec.file, maxWorktreeMCPBytes)
	if err != nil {
		return restore, err
	}
	if truncated {
		return restore, fmt.Errorf("%w: the repository's %s is over %d bytes; a run does not merge into it", agent.ErrNoMCPRoute, spec.file, maxWorktreeMCPBytes)
	}
	merged, err := spec.build(servers, orig)
	if err != nil {
		return restore, err
	}
	// A tracked file changed for the run must not be committed by it: a
	// failure to hide it refuses the run before the merged copy exists.
	if out, err := gitexec.Command(ctx, wsPath, "update-index", "--skip-worktree", "--", spec.file).CombinedOutput(); err != nil {
		return restore, fmt.Errorf("packs: hide the merged %s from commits (git update-index --skip-worktree): %w: %s", spec.file, err, strings.TrimSpace(string(out)))
	}
	undo = append(undo, func(r *os.Root) {
		if err := retryRestore(func() error { return writeInRoot(r, spec.file, orig, info.Mode().Perm()) }); err != nil {
			// Keep skip-worktree: the merged copy stays out of commits.
			report(fmt.Sprintf("packs: could not restore the repository's %s in %s after the run (%v): it still holds the pack's servers and is hidden from git (skip-worktree); restore it with `git checkout -- %s` and `git update-index --no-skip-worktree -- %s`",
				spec.file, wsPath, err, spec.file, spec.file))
			return
		}
		err := retryRestore(func() error {
			gctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			if out, err := gitexec.Command(gctx, wsPath, "update-index", "--no-skip-worktree", "--", spec.file).CombinedOutput(); err != nil {
				return fmt.Errorf("%w: %s", err, strings.TrimSpace(string(out)))
			}
			return nil
		})
		if err != nil {
			report(fmt.Sprintf("packs: restored %s in %s but could not clear its skip-worktree bit (%v): later changes to it stay hidden from git until `git update-index --no-skip-worktree -- %s`",
				spec.file, wsPath, err, spec.file))
		}
	})
	if err := writeInRoot(root, spec.file, merged, info.Mode().Perm()); err != nil {
		return restore, err
	}
	return restore, nil
}

// maxWorktreeMCPBytes bounds the project MCP file a run reads (to merge
// into it, or to tell a leftover of ours): far above any real one.
const maxWorktreeMCPBytes = 1 << 20

// cursorMCPMarker / ompMCPMarker record, next to a project MCP file a run
// generated, the SHA-256 of what it wrote. A run whose cleanup could not
// remove the file leaves both; the next run recognises the file as a
// daemon leftover (worktreeMCPLeftover) instead of taking it for the
// repository's own.
const (
	cursorMCPMarker = ".cursor/.itervox-pack-mcp"
	ompMCPMarker    = ".omp/.itervox-pack-mcp"
)

// worktreeMCPLeftover reports whether the checkout (root) holds a spec MCP
// file a run generated and left behind: untouched since (its SHA-256 is
// the one the marker recorded). Both are read as regular files only,
// never through a symlink and never blocking (a FIFO is no marker).
func worktreeMCPLeftover(root *os.Root, spec worktreeMCPFile) bool {
	want, _, err := readInRoot(root, spec.marker, 256)
	if err != nil {
		return false
	}
	data, truncated, err := readInRoot(root, spec.file, maxWorktreeMCPBytes)
	if err != nil || truncated {
		return false
	}
	sum := sha256.Sum256(data)
	return strings.TrimSpace(string(want)) == hex.EncodeToString(sum[:])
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
