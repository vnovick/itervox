package workspace

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestExcludePathsKeepsGitsMessage (C9): a failed `git rev-parse
// --git-path` keeps git's stderr, not just "exit status 128".
func TestExcludePathsKeepsGitsMessage(t *testing.T) {
	err := ExcludePaths(context.Background(), t.TempDir(), []string{"/x/"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "locate info/exclude")
	assert.Contains(t, err.Error(), "not a git repository", "git's stderr is in the error")
}

type closeFails struct{ io.Writer }

func (closeFails) Close() error { return errors.New("close: input/output error") }

// TestExcludePathsReportsACloseError (C17): an append whose close fails is
// an error, not a silent success.
func TestExcludePathsReportsACloseError(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	gitIn(t, dir, "init", "-q")
	prev := excludeOpen
	t.Cleanup(func() { excludeOpen = prev })
	excludeOpen = func(path string) (io.WriteCloser, error) {
		f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
		if err != nil {
			return nil, err
		}
		t.Cleanup(func() { _ = f.Close() })
		return closeFails{f}, nil
	}
	err := ExcludePaths(ctx, dir, []string{"/x/"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "input/output error")
	assert.Contains(t, err.Error(), filepath.Join("info", "exclude"))
}
