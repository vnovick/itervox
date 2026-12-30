package workflow

import (
	"crypto/sha256"
	"fmt"
	"os"
	"regexp"
	"strings"

	"github.com/vnovick/itervox/internal/automationdef"
	"gopkg.in/yaml.v3"
)

// ErrorCode identifies the category of a workflow load/parse failure.
type ErrorCode string

// Workflow error code constants returned by Load.
const (
	ErrMissingFile        ErrorCode = "missing_workflow_file"
	ErrParseError         ErrorCode = "workflow_parse_error"
	ErrFrontMatterNotAMap ErrorCode = "workflow_front_matter_not_a_map"
)

// Error is a typed workflow error carrying a code and optional cause.
type Error struct {
	Code  ErrorCode
	Path  string
	Cause error
}

func (e *Error) Error() string {
	if e.Cause != nil {
		return fmt.Sprintf("%s: %s: %v", e.Code, e.Path, e.Cause)
	}
	return fmt.Sprintf("%s: %s", e.Code, e.Path)
}

func (e *Error) Unwrap() error { return e.Cause }

// Workflow holds the parsed front matter and prompt template from a WORKFLOW.md file.
type Workflow struct {
	Config         map[string]any
	PromptTemplate string
	// ContentHash is the sha256 of the exact bytes Load parsed. The daemon
	// hands it to the config watcher as its baseline, so an edit that lands
	// between Load and the watcher's first reading is still seen as a change
	// (M1-close C2). Zero for a Workflow not produced by Load.
	ContentHash [32]byte
}

// Load reads and parses a WORKFLOW.md file at the given path.
func Load(path string) (*Workflow, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, &Error{Code: ErrMissingFile, Path: path, Cause: err}
	}
	wf, err := parse(path, string(data))
	if err != nil {
		return nil, err
	}
	wf.ContentHash = sha256.Sum256(data)
	return wf, nil
}

func parse(path, content string) (*Workflow, error) {
	frontLines, promptLines := splitFrontMatter(content)

	config, err := parseFrontMatter(path, frontLines)
	if err != nil {
		return nil, err
	}

	prompt := strings.TrimSpace(strings.Join(promptLines, "\n"))
	return &Workflow{Config: config, PromptTemplate: prompt}, nil
}

// splitFrontMatter splits content on --- delimiters.
// Returns front matter lines and prompt body lines.
func splitFrontMatter(content string) (front []string, body []string) {
	lines := strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n")
	if len(lines) == 0 || lines[0] != "---" {
		return nil, lines
	}
	// Skip the opening "---"
	rest := lines[1:]
	for i, line := range rest {
		if line == "---" {
			return rest[:i], rest[i+1:]
		}
	}
	// Opening --- but no closing ---: treat all as front matter, empty body
	return rest, nil
}

func parseFrontMatter(path string, lines []string) (map[string]any, error) {
	if len(lines) == 0 {
		return map[string]any{}, nil
	}
	// The newline before the closing "---" belongs to the front matter: a
	// block scalar ("|") that ends it keeps its final newline, as it does
	// anywhere else in the front matter.
	raw := strings.Join(lines, "\n") + "\n"
	if strings.TrimSpace(raw) == "" {
		return map[string]any{}, nil
	}

	var decoded any
	if err := yaml.Unmarshal([]byte(raw), &decoded); err != nil {
		return nil, &Error{Code: ErrParseError, Path: path, Cause: err}
	}

	switch v := decoded.(type) {
	case map[string]any:
		return v, nil
	case nil:
		return map[string]any{}, nil
	default:
		return nil, &Error{Code: ErrFrontMatterNotAMap, Path: path}
	}
}

// keyLineRE matches a YAML key-value line like "  max_concurrent_agents: 3"
// and captures the leading whitespace, the key, and the value.
var keyLineRE = regexp.MustCompile(`^(\s*)([A-Za-z_][A-Za-z0-9_]*)(\s*:\s*)(.*)$`)

// defaultBlockIndent matches the convention written by `itervox init` for
// freshly-scaffolded workflows. Used as the fallback when the target block
// has no existing children to learn from.
const defaultBlockIndent = "  "

// renderFrontMatter and writeLocked are defined in settings_patch.go (shared
// trailing-newline policy and the single write primitive for every patcher
// in this package). Every key outside the agent profiles block lives in
// the layered settings files since #239 (config.SetSettings).

// ProfileEntry describes one named agent profile for PatchProfilesBlock.
type ProfileEntry struct {
	// Command is the CLI command string (e.g. "claude --model claude-haiku-4-5-20251001").
	// Any leading "command: " prefix typed by the user is stripped automatically.
	Command string
	// Prompt is an optional role description for this sub-agent, shown to the
	// orchestrating agent when agent teams are enabled.
	Prompt string
	// SoulFile is the configured path to the profile SOUL.md file.
	SoulFile string
	// InstructionsFile is the configured path to the profile INSTRUCTIONS.md file.
	InstructionsFile string
	// Backend is an optional explicit runner selection override.
	Backend string
	// Pool is the profile's quota pool ("" omits the key).
	Pool string
	// ModelServer is the profile's model_server as configured ("" omits
	// the key).
	ModelServer string
	// ModelServerName is the profile's model_server_name ("" omits the
	// key).
	ModelServerName string
	// ReadTimeoutMs, TurnTimeoutMs and StallTimeoutMs are the profile's
	// own timeouts (0 omits the key).
	ReadTimeoutMs  int
	TurnTimeoutMs  int
	StallTimeoutMs int
	// Enabled controls whether the profile is selectable and dispatchable.
	// Nil means omit the field from WORKFLOW.md, which defaults to true.
	Enabled *bool
	// AllowedActions is the optional allowlist of daemon-backed agent actions.
	AllowedActions []string
	// CreateIssueState is the target tracker state/column for the create_issue action.
	CreateIssueState string
	// CreateIssueLabels is the create_issue label allow-list (#253; empty
	// omits the key).
	CreateIssueLabels []string
	// PermissionMode is the profile's permission_mode ("" omits the key).
	PermissionMode string
	// RequireEvidence is the profile's require_evidence list (#80).
	RequireEvidence []string
	// Verify is the profile's verify list (signed checks; empty omits the
	// key). A TimeoutMs of 0 omits timeout_ms (the default applies).
	Verify []VerifyEntry
	// Isolation is the profile's isolation ("" omits the key, #258);
	// IsolationExtraWrite / IsolationExtraDeny its extra path lists.
	Isolation           string
	IsolationExtraWrite []string
	IsolationExtraDeny  []string
	// Egress is the profile's egress ("" omits the key), EgressAllow its
	// egress_allow list and EgressDefaults its egress_defaults (nil omits
	// it).
	Egress         string
	EgressAllow    []string
	EgressDefaults *bool
	// Push is the profile's push mode ("" omits the key; "daemon" is
	// patches only).
	Push string
}

// VerifyEntry is one agent.profiles.<name>.verify check as written back to
// WORKFLOW.md.
type VerifyEntry struct {
	Name      string
	Run       string
	TimeoutMs int
}

type AutomationTriggerEntry = automationdef.Trigger
type AutomationFilterEntry = automationdef.Filter
type AutomationPolicyEntry = automationdef.Policy
type AutomationEntry = automationdef.Definition
