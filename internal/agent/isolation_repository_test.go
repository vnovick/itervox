package agent

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/gitexec"
)

// checkoutT is a full checkout (its .git a directory) with one commit.
func checkoutT(t *testing.T) string {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	ws := filepath.Join(base, "project")
	for _, args := range [][]string{{"init", "-q", ws}, {"-C", ws, "-c", "user.email=t@t", "-c", "user.name=t", "commit", "-q", "--allow-empty", "-m", "init"}} {
		out, err := gitexec.Command(context.Background(), base, args...).CombinedOutput()
		require.NoError(t, err, "git %v: %s", args, out)
	}
	return ws
}

// TestSandboxRefusesAWorkspaceThatHoldsARepository: a sandbox does not
// start where the agent could change what a repository Itervox's own git
// uses runs: a full checkout (a New session in the project), or a folder
// that holds the repository of Itervox's worktrees. Protecting the
// repository's files cannot stop it (git reads files whose absence matters,
// such as a commondir file, and the agent can rename .git), so the refusal
// comes before any mechanism is asked, the same on every machine, and says
// how to go on. agent.isolation_allow_directory_mode accepts the risk. A
// registered worktree and a folder inside a checkout start as before, and
// without isolation nothing is checked.
func TestSandboxRefusesAWorkspaceThatHoldsARepository(t *testing.T) {
	asked := 0
	detect := func() (IsolationMechanism, error) {
		asked++
		return fakeMechanism{name: "bubblewrap"}, nil
	}
	ws := checkoutT(t)

	_, err := PrepareIsolation("process", IsolationInputs{Workspace: ws}, detect)
	require.ErrorIs(t, err, ErrIsolationUnavailable)
	for _, want := range []string{ws, "it is a git checkout", "start it in an Itervox worktree or a folder that holds no repository", "agent.isolation_allow_directory_mode"} {
		assert.Contains(t, err.Error(), want)
	}
	assert.Zero(t, asked, "refused before any mechanism is asked, so on every machine alike")

	iso, err := PrepareIsolation("process", IsolationInputs{Workspace: ws, AllowWritableRepository: true}, detect)
	require.NoError(t, err, "the opt-out accepts the risk")
	assert.NotContains(t, iso.Policy.Protect, filepath.Join(ws, ".git", "config"), "and protects no single file instead")
	iso, err = PrepareIsolation("none", IsolationInputs{Workspace: ws}, detect)
	require.NoError(t, err)
	assert.Nil(t, iso, "no isolation, no check")

	sub := filepath.Join(ws, "web")
	require.NoError(t, os.MkdirAll(sub, 0o755))
	_, err = PrepareIsolation("process", IsolationInputs{Workspace: sub}, detect)
	require.NoError(t, err, "a folder inside the checkout: the agent cannot reach its .git")

	// The workspace manager's layout: a bare clone and its worktrees.
	root := filepath.Join(filepath.Dir(ws), "root")
	bare, container := filepath.Join(root, ".bare"), filepath.Join(root, "worktrees")
	wt := filepath.Join(container, "ENG-1")
	for _, args := range [][]string{{"clone", "-q", "--bare", ws, bare}, {"-C", bare, "worktree", "add", "-q", "--detach", wt}} {
		out, err := gitexec.Command(context.Background(), filepath.Dir(ws), args...).CombinedOutput()
		require.NoError(t, err, "git %v: %s", args, out)
	}
	gitexec.TrustWorktrees(container, func() (string, error) { return bare, nil })
	_, err = PrepareIsolation("process", IsolationInputs{Workspace: wt}, detect)
	require.NoError(t, err, "a registered worktree: Itervox's git there names its repository itself")
	_, err = PrepareIsolation("process", IsolationInputs{Workspace: root}, detect)
	require.ErrorIs(t, err, ErrIsolationUnavailable)
	assert.Contains(t, err.Error(), "it holds "+bare+", the repository of Itervox's worktrees")

	broken := filepath.Join(t.TempDir(), "ws")
	gitexec.TrustWorktrees(filepath.Join(broken, "worktrees"), func() (string, error) { return "", errors.New("not a git repository") })
	_, err = PrepareIsolation("process", IsolationInputs{Workspace: filepath.Dir(broken)}, detect)
	require.ErrorIs(t, err, ErrIsolationUnavailable, "a repository that cannot be resolved fails closed")
	assert.Contains(t, err.Error(), "cannot tell")
}
