package issueplan

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/vnovick/itervox/internal/gitexec"
	"github.com/vnovick/itervox/internal/logging"
)

// Checkout is the directory a planner reads.
type Checkout struct {
	Dir string
	// BaseCommit is the commit checked out; "" when not grounded.
	BaseCommit string
	// Grounded is false when projectDir is not in a git repository and Dir
	// is an empty directory.
	Grounded bool
}

// TempCheckout makes a throwaway detached worktree of the repository that
// holds projectDir, at its HEAD, so the planner reads the code without
// touching the operator's checkout or any issue's workspace. Outside a git
// repository it returns an empty temporary directory (Grounded false).
// cleanup removes either; it is never nil when err is nil.
func TempCheckout(ctx context.Context, projectDir string) (co Checkout, cleanup func(), err error) {
	tmp, err := os.MkdirTemp("", "itervox-plan-")
	if err != nil {
		return Checkout{}, nil, fmt.Errorf("issueplan: temp dir: %w", err)
	}
	removeTmp := func() { _ = os.RemoveAll(tmp) }
	root, rerr := gitOutput(ctx, projectDir, "rev-parse", "--show-toplevel")
	head, herr := gitOutput(ctx, projectDir, "rev-parse", "--verify", "HEAD^{commit}")
	if rerr != nil || herr != nil || root == "" || head == "" {
		return Checkout{Dir: tmp}, removeTmp, nil
	}
	wt := filepath.Join(tmp, "wt")
	// No repository hooks run for the daemon's own checkout.
	if out, err := gitexec.Command(ctx, root, "-c", "core.hooksPath="+os.DevNull,
		"worktree", "add", "--detach", "--quiet", wt, head).CombinedOutput(); err != nil {
		removeTmp()
		return Checkout{}, nil, fmt.Errorf("issueplan: git worktree add: %w: %s", err, logging.RedactString(strings.TrimSpace(string(out))))
	}
	cleanup = func() {
		// Not cancelled with the draft: the worktree must go either way.
		cctx := context.WithoutCancel(ctx)
		_ = gitexec.Command(cctx, root, "worktree", "remove", "--force", wt).Run()
		removeTmp()
		_ = gitexec.Command(cctx, root, "worktree", "prune").Run()
	}
	return Checkout{Dir: wt, BaseCommit: head, Grounded: true}, cleanup, nil
}

func gitOutput(ctx context.Context, dir string, args ...string) (string, error) {
	out, err := gitexec.Command(ctx, dir, args...).Output()
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}
