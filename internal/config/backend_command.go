package config

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"unicode"
)

// BackendHintPrefix is the leading token the orchestrator prepends to a
// runner command to force a backend ("@@itervox-backend=codex <cmd>") when the
// backend cannot be derived from the command's binary name.
//
// The pure command-token parser lives here, not in internal/agent, so that
// config validation (ValidateAutomationsWithDefaults) can derive a command's
// backend without config importing agent — the package order is agent →
// config, never the reverse (CORE-010). internal/agent delegates to these.
const BackendHintPrefix = "@@itervox-backend="

// Agent backend names (#OpenCode/Cursor/omp/custom). SupportedBackends is the
// one ordered list every surface that names a backend reads (the settings
// enum, validation messages, the dashboard selector mirrors it).
const (
	BackendClaude   = "claude"
	BackendCodex    = "codex"
	BackendOpenCode = "opencode"
	BackendCursor   = "cursor"
	// BackendOMP is Oh My Pi (github.com/can1357/oh-my-pi), whose CLI is
	// `omp`.
	BackendOMP = "omp"
	// BackendCustom runs any command that speaks the itervox JSON-lines
	// agent protocol (docs/guides/backends.md). It has no binary of its
	// own, so it is only ever selected explicitly (backend: custom).
	BackendCustom = "custom"
)

// SupportedBackends lists every agent backend itervox can run, in display
// order.
var SupportedBackends = []string{BackendClaude, BackendCodex, BackendOpenCode, BackendCursor, BackendOMP, BackendCustom}

// SupportedBackendsText is SupportedBackends for error messages:
// "claude, codex, opencode, cursor, omp or custom".
func SupportedBackendsText() string {
	n := len(SupportedBackends)
	return strings.Join(SupportedBackends[:n-1], ", ") + " or " + SupportedBackends[n-1]
}

// binaryBackends maps an agent CLI's executable basename to its backend.
// Cursor's CLI installs as cursor-agent; its newer `agent` alias is too
// generic a name to claim, so such a command needs backend: cursor.
var binaryBackends = map[string]string{
	"claude":       BackendClaude,
	"codex":        BackendCodex,
	"opencode":     BackendOpenCode,
	"cursor-agent": BackendCursor,
	"omp":          BackendOMP,
}

// BackendForBinary returns the backend whose CLI has the executable
// basename base, or "" when base is no known agent CLI (a wrapper script).
func BackendForBinary(base string) string {
	return binaryBackends[base]
}

// BackendBinary is the default executable for a backend: the inverse of
// BackendForBinary ("cursor" → "cursor-agent"). "" for custom, which has
// no binary of its own, and for an unknown backend.
func BackendBinary(backend string) string {
	for bin, b := range binaryBackends {
		if b == backend {
			return bin
		}
	}
	return ""
}

// IsSupportedBackend reports whether backend is exactly one of the agent
// backends itervox can run (SupportedBackends). The comparison is exact —
// no trimming or case folding — because callers feed the value into a
// runner command as a backend hint that is split at the first whitespace
// (CORE-040). The empty string is NOT a backend; callers that accept "" as
// "clear the override" must check for it separately.
//
// It lives in config, not internal/agent, for the same package-order reason
// as the parser below: internal/server (and config validation) must not
// import agent.
func IsSupportedBackend(backend string) bool {
	return slices.Contains(SupportedBackends, backend)
}

// BackendFromCommand returns the backend a command names: its backend hint,
// else the backend of its first real token's basename (after env
// assignments and an optional `env [-flags]` prefix; BackendForBinary), and
// "" for anything else — e.g. an opaque wrapper script. No I/O.
func BackendFromCommand(command string) string {
	backend, _ := SplitBackendFromCommand(command)
	return backend
}

// SplitBackendFromCommand is BackendFromCommand plus the command with any
// backend hint stripped (unchanged when there is no hint).
func SplitBackendFromCommand(command string) (backend, cleaned string) {
	if hinted, rest := ParseBackendHint(command); hinted != "" {
		return hinted, rest
	}
	first := FirstCommandToken(command)
	if first == "" {
		return "", command
	}
	if b := BackendForBinary(filepath.Base(first)); b != "" {
		return b, command
	}
	return "", command
}

// ParseBackendHint splits a leading BackendHintPrefix token off command.
func ParseBackendHint(command string) (backend, cleaned string) {
	trimmed := strings.TrimSpace(command)
	if !strings.HasPrefix(trimmed, BackendHintPrefix) {
		return "", command
	}
	rest := strings.TrimPrefix(trimmed, BackendHintPrefix)
	if rest == "" {
		return "", command
	}
	idx := strings.IndexAny(rest, " \t")
	if idx < 0 {
		return rest, ""
	}
	return rest[:idx], strings.TrimLeft(rest[idx:], " \t")
}

// FirstCommandToken returns the first token of command that is the program
// to run (ProgramWordIndex): env assignments are skipped, and
// `env [-flags] [VAR=val...] prog`, `exec prog` and `command prog` resolve
// to prog. For a command that is not one simple command (a
// `{ source ~/.nvm/nvm.sh; claude; }` group, `cd sub && claude`) it is the
// program of the final simple command — the one the runner's flags go to
// (ParseAgentCommand) — so the backend is read from it.
func FirstCommandToken(command string) string {
	if shape, err := ParseAgentCommand(command); err == nil && shape.Compound {
		return shape.Program
	}
	_, program := CommandPrefix(command)
	return program
}

// CommandPrefix splits the start of a simple command into the NAME=value
// assignments in front of the program and the program itself
// (ProgramWordIndex: leading assignments, an optional `env` (any path to
// it) with its flags and further assignments, `exec` or `command`, then the
// program; "" when there is none). It is the one parse of that grammar:
// FirstCommandToken (the program, and so the backend) and ModelServerURLs
// (the assignments) both use it.
func CommandPrefix(command string) (assignments []string, program string) {
	fields := strings.Fields(command)
	end := len(fields)
	if i := ProgramWordIndex(fields); i >= 0 {
		end, program = i, fields[i]
	}
	for _, token := range fields[:end] {
		if IsEnvAssignment(token) {
			assignments = append(assignments, token)
		}
	}
	return assignments, program
}

// IsEnvAssignment reports whether token has the shell NAME=value form.
func IsEnvAssignment(token string) bool {
	key, _, ok := strings.Cut(token, "=")
	if !ok || key == "" {
		return false
	}
	for i, r := range key {
		if i == 0 {
			if r != '_' && !unicode.IsLetter(r) {
				return false
			}
			continue
		}
		if r != '_' && !unicode.IsLetter(r) && !unicode.IsDigit(r) {
			return false
		}
	}
	return true
}

// validateSwitchBackendCommand rejects a rate_limited rule whose
// switch_to_backend disagrees with the backend derived from the switch
// profile's effective command. Effective = profile.Command when non-empty,
// else defaultCommand (agent.command) — the same inheritance
// the orchestrator's resolveDispatchTarget applies at dispatch. A command with no recognisable
// backend (an opaque wrapper) is accepted: that is what the backend hint the
// orchestrator prepends exists for.
func validateSwitchBackendCommand(id, switchProfileName string, switchProfile AgentProfile, switchToBackend, defaultCommand string) error {
	if switchToBackend == "" {
		return nil
	}
	effective := strings.TrimSpace(switchProfile.Command)
	source := "command"
	if effective == "" {
		effective = strings.TrimSpace(defaultCommand)
		source = "inherited agent.command"
	}
	derived := BackendFromCommand(effective)
	if derived == "" || derived == switchToBackend {
		return nil
	}
	if switchProfile.BackendCommands[switchToBackend] != "" {
		return nil // a pack profile's command on that backend (packs §5.4)
	}
	// Deliberately does not contain the substring "switch_to_profile": the
	// dashboard maps validation errors to a form field by substring
	// (internal/server writeAutomationValidationError), and this error
	// belongs to the switchToBackend field.
	return fmt.Errorf("automation %q: policy.switch_to_backend %q does not match switch profile %q, whose %s %q runs %q; use a profile whose command runs %s, or drop switch_to_backend",
		id, switchToBackend, switchProfileName, source, effective, derived, switchToBackend)
}
