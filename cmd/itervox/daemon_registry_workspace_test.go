package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The registry record names the generation's workspace.root, made absolute
// against the daemon's working directory (where a relative root lives), so
// an editor can tell which daemon a worktree folder belongs to. An unknown
// root stays "".
func TestDaemonRecordCarriesAbsoluteWorkspaceRoot(t *testing.T) {
	wf := filepath.Join(t.TempDir(), "WORKFLOW.md")
	record := func(root string) daemonRecord {
		return newDaemonRecord(wf, "127.0.0.1:8090", t.TempDir(), root, "tok", false, false)
	}

	abs := t.TempDir()
	assert.Equal(t, abs, record(abs).WorkspaceRoot)

	cwd, err := os.Getwd()
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(cwd, "workspaces"), record("workspaces").WorkspaceRoot)

	assert.Empty(t, record("").WorkspaceRoot)
}
