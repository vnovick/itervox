package agent_test

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/agent"
)

// 0.3.4 (guardrails on SSH hosts): a turn's RemoteEnv reaches the remote
// script — exported after the login profile ran, PATH with the shim
// directory first — for every runner's SSH path, while its secret value
// (the guardrail token) is in no ssh argument: the script travels on ssh's
// stdin. Each turn reverse-forwards a fresh socket under ForwardDir and
// exports its path; the forward fails the connection when refused.
func TestRemoteRunEnvTravelsOnStdinNotArgv(t *testing.T) {
	const secret = "grd-secret-value-4b1e"
	runners := map[string]agent.Runner{
		"claude": agent.NewClaudeRunner(), "codex": agent.NewCodexRunner(), "opencode": agent.NewOpenCodeRunner(),
	}
	for name, runner := range runners {
		t.Run(name, func(t *testing.T) {
			payloadLog := installRecordingFakeSSH(t)
			argvLog := filepath.Join(t.TempDir(), "argv.log")
			t.Setenv("FAKE_SSH_ARGV_LOG", argvLog)
			ctx := agent.WithRunEnv(context.Background(), agent.RunEnv{Remote: &agent.RemoteEnv{
				Exports:     []string{"GIT_CONFIG_PARAMETERS='core.hooksPath'='/r/hooks'", "ITERVOX_GUARDRAIL_TOKEN=" + secret, "bad name=x"},
				PathPrepend: "/r/bin",
				ForwardDir:  "/r", ForwardTarget: "127.0.0.1:8090", ForwardEnv: "ITERVOX_GUARDRAIL_SOCKET",
			}})
			for range 2 {
				_, _ = runner.RunTurn(ctx, slog.Default(), nil, nil, "hi", "/ws", name, "worker.example.test", "", 30000, 60000, agent.PermissionBypass)
			}
			payload, err := os.ReadFile(payloadLog)
			require.NoError(t, err)
			argv, err := os.ReadFile(argvLog)
			require.NoError(t, err)
			p := string(payload)
			assert.Contains(t, p, "export GIT_CONFIG_PARAMETERS=''\\''core.hooksPath'\\''='\\''/r/hooks'\\'''; ")
			assert.Contains(t, p, "export ITERVOX_GUARDRAIL_TOKEN='"+secret+"'; ")
			assert.Contains(t, p, `export PATH='/r/bin':"$PATH"; `)
			assert.NotContains(t, p, "bad name")
			assert.Less(t, strings.Index(p, "export PATH="), strings.Index(p, "itervox_prompt="), "set before the agent command")
			assert.False(t, strings.Contains(string(argv), secret), "the token is never an ssh argument")

			var socks []string
			for _, a := range strings.Split(string(argv), "\n") {
				if strings.HasPrefix(a, "/r/cb-") {
					sock, target, _ := strings.Cut(a, ":")
					assert.Equal(t, "127.0.0.1:8090", target)
					socks = append(socks, sock)
					assert.Contains(t, p, "export ITERVOX_GUARDRAIL_SOCKET='"+sock+"'; ")
				}
			}
			require.Len(t, socks, 2, "one reverse forward per turn: %s", argv)
			assert.NotEqual(t, socks[0], socks[1], "a fresh socket per turn")
			assert.Equal(t, 2, strings.Count(string(argv), "ExitOnForwardFailure=yes"))

			// The forward options must come before the host: OpenSSH joins
			// every argument after it into the remote command, so an option
			// placed there makes no forward at all.
			invocations := strings.Split(strings.TrimSuffix(string(argv), "--END--\n"), "--END--\n")
			require.Len(t, invocations, 2, "one ssh call per turn")
			for _, inv := range invocations {
				args := strings.Split(strings.TrimSuffix(inv, "\n"), "\n")
				host := slices.Index(args, "worker.example.test")
				require.GreaterOrEqual(t, host, 0, "the host is an argument: %q", args)
				before := args[:host]
				r := slices.Index(before, "-R")
				require.GreaterOrEqual(t, r, 0, "-R comes before the host: %q", args)
				assert.True(t, strings.HasPrefix(before[r+1], "/r/cb-"), "the -R value is the socket forward: %q", args)
				assert.Contains(t, before, "ExitOnForwardFailure=yes", "ExitOnForwardFailure comes before the host: %q", args)
				for _, after := range args[host+1:] {
					assert.NotContains(t, after, "ExitOnForwardFailure", "not part of the remote command")
					assert.False(t, strings.HasPrefix(after, "/r/cb-"), "the forward is not part of the remote command: %q", after)
				}
			}
		})
	}
}
