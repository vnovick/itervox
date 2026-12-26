package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/vnovick/itervox/internal/config"
	"github.com/vnovick/itervox/internal/workspace"
)

// runClear removes workspace directories for one or more issues, or all workspaces
// under workspace.root when no identifiers are given.
//
// Usage:
//
//	itervox clear [--workflow WORKFLOW.md] [identifier ...]
//
// With no identifiers, all subdirectories under workspace.root are removed.
// With identifiers, only those specific workspace directories are removed.
func runClear(args []string) {
	fs := flag.NewFlagSet("clear", flag.ExitOnError)
	workflowPath := fs.String("workflow", "WORKFLOW.md", "path to WORKFLOW.md (to read workspace.root)")
	_ = fs.Parse(args)
	identifiers := fs.Args()

	cfg, err := config.Load(*workflowPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "itervox clear: load config %s: %v\n", *workflowPath, err)
		fatalExit(1)
	}

	root := cfg.Workspace.Root

	// T-43 (05.G-12): refuse to delete from a workspace.root that resolves to
	// a system or user-home directory. A misconfigured WORKFLOW.md (e.g.
	// `workspace.root: /` or `workspace.root: ~`) would otherwise let
	// `itervox clear` recursively remove everything in the user's home dir.
	// Belt-and-suspenders: the WORKFLOW.md schema doesn't currently validate
	// this either.
	if reason := unsafeWorkspaceRoot(root); reason != "" {
		fmt.Fprintf(os.Stderr, "itervox clear: refusing to clear %q (%s) — set workspace.root to a project-specific path\n", root, reason)
		fatalExit(1)
	}

	if len(identifiers) == 0 {
		// Remove all entries under workspace.root.
		entries, err := os.ReadDir(root)
		if err != nil {
			if os.IsNotExist(err) {
				fmt.Printf("itervox clear: workspace root %s does not exist — nothing to clear\n", root)
				return
			}
			fmt.Fprintf(os.Stderr, "itervox clear: read dir %s: %v\n", root, err)
			fatalExit(1)
		}
		removed := 0
		for _, e := range entries {
			path := filepath.Join(root, e.Name())
			if err := os.RemoveAll(path); err != nil {
				fmt.Fprintf(os.Stderr, "itervox clear: remove %s: %v\n", path, err)
			} else {
				fmt.Printf("  removed %s\n", path)
				removed++
			}
		}
		fmt.Printf("itervox clear: removed %d workspace(s) from %s\n", removed, root)
		return
	}

	// Remove only the specified identifiers; any that could not be cleared
	// fail the command, so a script sees the workspace was left in place.
	if failed := clearIdentifiers(workspace.NewManager(cfg), identifiers, os.Stdout, os.Stderr); failed > 0 {
		fatalExit(1)
	}
}

// clearIdentifiers removes each identifier's workspace where the manager
// finds it: in worktree mode its worktree (an earlier version's folder
// named after the identifier included, #400), else its directory. It
// returns how many identifiers could not be cleared (a lookup or a removal
// that failed); one not found is not a failure.
func clearIdentifiers(wm *workspace.Manager, identifiers []string, stdout, stderr io.Writer) int {
	failed := 0
	for _, id := range identifiers {
		path, err := wm.WorkspaceDir(id)
		if err != nil {
			_, _ = fmt.Fprintf(stderr, "itervox clear: %s: %v\n", id, err)
			failed++
			continue
		}
		if _, err := os.Stat(path); os.IsNotExist(err) {
			_, _ = fmt.Fprintf(stdout, "  skip %s (not found)\n", path)
			continue
		}
		if err := wm.RemoveWorkspace(context.Background(), id, ""); err != nil {
			_, _ = fmt.Fprintf(stderr, "itervox clear: remove %s: %v\n", path, err)
			failed++
		} else {
			_, _ = fmt.Fprintf(stdout, "  removed %s\n", path)
		}
	}
	return failed
}
