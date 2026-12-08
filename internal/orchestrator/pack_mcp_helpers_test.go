package orchestrator

import (
	"context"

	"github.com/vnovick/itervox/internal/agent"
	"github.com/vnovick/itervox/internal/config"
)

// writeCursorMCP is writeWorktreeMCP for Cursor CLI (the tests' shorthand).
func writeCursorMCP(ctx context.Context, rp config.ResolvedPack, servers []agent.MCPServer, wsPath string, report func(string)) (func(), error) {
	return writeWorktreeMCP(ctx, worktreeMCPFiles[config.BackendCursor], rp, servers, wsPath, report)
}

// writeOmpMCP is writeWorktreeMCP for omp (the tests' shorthand).
func writeOmpMCP(ctx context.Context, rp config.ResolvedPack, servers []agent.MCPServer, wsPath string, report func(string)) (func(), error) {
	return writeWorktreeMCP(ctx, worktreeMCPFiles[config.BackendOMP], rp, servers, wsPath, report)
}
