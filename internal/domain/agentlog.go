package domain

import (
	"slices"
	"strings"
)

// The agent stream reader (internal/agent readLines) logs each line of an
// agent's output as "<runner>: <kind>" — "claude: text", "omp: subagent",
// "codex: action", … — and the dashboard's log parser (internal/server) and
// the buffer's sub-agent count (internal/logbuffer) read them back.
// agentLogRunners are the runner names, which are the backend names
// (config.SupportedBackends; internal/agent's
// TestAgentLogRunnersAreTheBackends keeps the two equal).
var agentLogRunners = [...]string{"claude", "codex", "opencode", "cursor", "omp", "custom"}

// AgentLogKind returns the kind of an agent log message ("text", "action",
// "subagent", "session started", …) and true, or "" and false for a
// message no runner logs ("worker: pr_opened").
func AgentLogKind(msg string) (string, bool) {
	runner, kind, ok := strings.Cut(msg, ": ")
	if !ok || !slices.Contains(agentLogRunners[:], runner) {
		return "", false
	}
	return kind, true
}

// AgentLogMessages returns every runner's message of one kind:
// "claude: subagent", "codex: subagent", ….
func AgentLogMessages(kind string) []string {
	out := make([]string, len(agentLogRunners))
	for i, r := range agentLogRunners {
		out[i] = r + ": " + kind
	}
	return out
}

// ActionLogMessage is how a log entry shows a tool call: "Bash — go test",
// or the tool's name alone when it has no description.
func ActionLogMessage(tool, desc string) string {
	if desc == "" {
		return tool
	}
	return tool + " — " + desc
}

// SubagentLogMessage is how a log entry shows a sub-agent call: its
// description, or "Task (subagent)" when it has none.
func SubagentLogMessage(tool, desc string) string {
	if desc == "" {
		return tool + " (subagent)"
	}
	return desc
}
