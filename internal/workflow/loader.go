package workflow

import (
	"crypto/sha256"
	"fmt"
	"os"
	"regexp"
	"slices"
	"sort"
	"strconv"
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
	raw := strings.Join(lines, "\n")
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

// detectBlockIndent scans forward from the block-header line for the first
// child entry and returns its leading-whitespace prefix (spaces or tabs).
// Falls back to `defaultBlockIndent` when:
//   - blockLine is negative (block not present yet),
//   - the block is empty,
//   - every child line is blank or a comment.
//
// Without this, the Patch* helpers hardcoded a
// 2-space prefix and silently corrupted any WORKFLOW.md whose front matter
// used 4-space indent (yaml.v3's default serialisation produces 4-space
// nested keys on common Go YAML codecs).
func detectBlockIndent(frontLines []string, blockLine int) string {
	if blockLine < 0 {
		return defaultBlockIndent
	}
	for j := blockLine + 1; j < len(frontLines); j++ {
		line := frontLines[j]
		// Stop at the next top-level key (no leading whitespace).
		if len(line) > 0 && line[0] != ' ' && line[0] != '\t' {
			break
		}
		trimmed := strings.TrimLeft(line, " \t")
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		return line[:len(line)-len(trimmed)]
	}
	return defaultBlockIndent
}

// findBlockHeader returns the index of the line naming the given top-level
// block. It tolerates a trailing " #comment" and/or trailing whitespace —
// both valid YAML on an otherwise-bare "<block>:" header — but NEVER leading
// whitespace, so a "<block>:" line nested under a different top-level key
// can never be mistaken for the top-level header (CORE-125). Quoted
// ("dependencies":) or flow-style keys are intentionally left unmatched;
// ApplyAndWriteFrontMatter's write-time re-parse turns that case into a
// refused write with an error instead of silently producing a duplicate,
// unparseable key.
func findBlockHeader(frontLines []string, block string) int {
	target := block + ":"
	for i, l := range frontLines {
		if l == target {
			return i
		}
		if l == "" || l[0] == ' ' || l[0] == '\t' {
			continue
		}
		candidate := l
		if ci := strings.Index(candidate, " #"); ci >= 0 {
			candidate = candidate[:ci]
		}
		if strings.TrimRight(candidate, " \t") == target {
			return i
		}
	}
	return -1
}

// findKeyInBlock searches inside the block for a child line whose stripped
// content starts with `key:`. Returns -1 when absent. Honours arbitrary
// indent (so a 4-space-indented file gets matched as cleanly as a 2-space).
func findKeyInBlock(frontLines []string, blockLine int, key string) int {
	if blockLine < 0 {
		return -1
	}
	for j := blockLine + 1; j < len(frontLines); j++ {
		line := frontLines[j]
		if len(line) > 0 && line[0] != ' ' && line[0] != '\t' {
			return -1 // next top-level block reached
		}
		trimmed := strings.TrimLeft(line, " \t")
		if strings.HasPrefix(trimmed, key+":") {
			return j
		}
	}
	return -1
}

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

// appendVerifyList appends the verify: block for checks, or nothing when
// there are none. Values are quoted so a command with ':' or '#' stays one
// YAML string.
func appendVerifyList(lines []string, header, itemIndent string, checks []VerifyEntry) []string {
	var body []string
	for _, c := range checks {
		if c.Name == "" || c.Run == "" {
			continue
		}
		body = append(body, itemIndent+"- name: "+strconv.Quote(c.Name), itemIndent+"  run: "+strconv.Quote(c.Run))
		if c.TimeoutMs > 0 {
			body = append(body, itemIndent+"  timeout_ms: "+strconv.Itoa(c.TimeoutMs))
		}
	}
	if len(body) == 0 {
		return lines
	}
	return append(append(lines, header), body...)
}

type AutomationTriggerEntry = automationdef.Trigger
type AutomationFilterEntry = automationdef.Filter
type AutomationPolicyEntry = automationdef.Policy
type AutomationEntry = automationdef.Definition

// appendQuotedList appends header and one quoted "- item" line per
// non-empty item, or nothing when items has none.
func appendQuotedList(lines []string, header, itemIndent string, items []string) []string {
	var body []string
	for _, item := range items {
		if item != "" {
			body = append(body, itemIndent+"- "+strconv.Quote(item))
		}
	}
	if len(body) == 0 {
		return lines
	}
	return append(append(lines, header), body...)
}

// MutateProfilesBlock returns a Mutator that replaces (or inserts) the
// agent.profiles: block. See PatchProfilesBlock.
func MutateProfilesBlock(profiles map[string]ProfileEntry) Mutator {
	return func(frontLines []string) ([]string, error) {
		// The whole block is emitted at the file's own indentation unit, not a
		// hardcoded 2-space prefix. A WORKFLOW.md whose front matter uses 4-space
		// indent (yaml.v3's default) keeps profiles: at one unit, names at two,
		// fields at three, list items at four. Hardcoding 2-space here used to
		// make this mutator fail to find a 4-space profiles: block and then
		// INSERT a duplicate at 2-space — a duplicate key at inconsistent indent
		// that breaks YAML parsing and freezes the daemon on reload. See
		// detectBlockIndent's comment and TestPatchProfilesBlock_Replace4SpaceNoDuplicate.
		agentLine := findBlockHeader(frontLines, "agent")
		unit := detectBlockIndent(frontLines, agentLine) // per-level indent ("  " or "    ")
		lvl1 := unit                                     // profiles:
		lvl2 := unit + unit                              // profile names
		lvl3 := unit + unit + unit                       // profile fields
		lvl4 := lvl3 + unit                              // allowed_actions list items

		// Locate an existing agent.profiles: block at whatever indent it uses.
		profilesStart, profilesEnd := -1, -1
		if idx := findKeyInBlock(frontLines, agentLine, "profiles"); idx >= 0 {
			profilesStart = idx
			blockIndent := len(frontLines[idx]) - len(strings.TrimLeft(frontLines[idx], " \t"))
			j := idx + 1
			for j < len(frontLines) {
				l := frontLines[j]
				if strings.TrimSpace(l) == "" {
					j++
					continue
				}
				indent := len(l) - len(strings.TrimLeft(l, " \t"))
				if indent > blockIndent {
					j++
				} else {
					break
				}
			}
			profilesEnd = j
		}

		var replacement []string
		if len(profiles) > 0 {
			replacement = append(replacement, lvl1+"profiles:")
			names := make([]string, 0, len(profiles))
			for n := range profiles {
				names = append(names, n)
			}
			sort.Strings(names)
			for _, name := range names {
				entry := profiles[name]
				// Strip accidental "command: " prefix users may have typed in the UI.
				cmd := strings.TrimPrefix(entry.Command, "command: ")
				cmd = strings.TrimPrefix(cmd, "command:")
				replacement = append(replacement, lvl2+name+":")
				replacement = append(replacement, lvl3+"command: "+cmd)
				if entry.SoulFile != "" {
					replacement = append(replacement, lvl3+"soul_file: "+entry.SoulFile)
				}
				if entry.InstructionsFile != "" {
					replacement = append(replacement, lvl3+"instructions_file: "+entry.InstructionsFile)
				}
				if entry.Backend != "" {
					replacement = append(replacement, lvl3+"backend: "+entry.Backend)
				}
				if entry.Pool != "" {
					replacement = append(replacement, lvl3+"pool: "+strconv.Quote(entry.Pool))
				}
				if entry.ModelServer != "" {
					replacement = append(replacement, lvl3+"model_server: "+strconv.Quote(entry.ModelServer))
				}
				if entry.ModelServerName != "" {
					replacement = append(replacement, lvl3+"model_server_name: "+strconv.Quote(entry.ModelServerName))
				}
				for _, t := range []struct {
					key string
					ms  int
				}{{"read_timeout_ms", entry.ReadTimeoutMs}, {"turn_timeout_ms", entry.TurnTimeoutMs}, {"stall_timeout_ms", entry.StallTimeoutMs}} {
					if t.ms > 0 {
						replacement = append(replacement, lvl3+t.key+": "+strconv.Itoa(t.ms))
					}
				}
				if entry.Enabled != nil && !*entry.Enabled {
					replacement = append(replacement, lvl3+"enabled: false")
				}
				if len(entry.AllowedActions) > 0 {
					replacement = append(replacement, lvl3+"allowed_actions:")
					for _, action := range entry.AllowedActions {
						if action == "" {
							continue
						}
						replacement = append(replacement, lvl4+"- "+action)
					}
				}
				if entry.CreateIssueState != "" {
					replacement = append(replacement, lvl3+"create_issue_state: "+strconv.Quote(entry.CreateIssueState))
				}
				if len(entry.CreateIssueLabels) > 0 {
					replacement = append(replacement, lvl3+"create_issue_labels:")
					for _, label := range entry.CreateIssueLabels {
						if label != "" {
							replacement = append(replacement, lvl4+"- "+strconv.Quote(label))
						}
					}
				}
				if entry.PermissionMode != "" {
					replacement = append(replacement, lvl3+"permission_mode: "+strconv.Quote(entry.PermissionMode))
				}
				if len(entry.RequireEvidence) > 0 {
					replacement = append(replacement, lvl3+"require_evidence:")
					for _, check := range entry.RequireEvidence {
						if check != "" {
							replacement = append(replacement, lvl4+"- "+strconv.Quote(check))
						}
					}
				}
				replacement = appendVerifyList(replacement, lvl3+"verify:", lvl4, entry.Verify)
				if entry.Isolation != "" {
					replacement = append(replacement, lvl3+"isolation: "+strconv.Quote(entry.Isolation))
				}
				replacement = appendQuotedList(replacement, lvl3+"isolation_extra_write:", lvl4, entry.IsolationExtraWrite)
				replacement = appendQuotedList(replacement, lvl3+"isolation_extra_deny:", lvl4, entry.IsolationExtraDeny)
				if entry.Egress != "" {
					replacement = append(replacement, lvl3+"egress: "+strconv.Quote(entry.Egress))
				}
				replacement = appendQuotedList(replacement, lvl3+"egress_allow:", lvl4, entry.EgressAllow)
				if entry.EgressDefaults != nil {
					replacement = append(replacement, lvl3+"egress_defaults: "+strconv.FormatBool(*entry.EgressDefaults))
				}
				if entry.Push != "" {
					replacement = append(replacement, lvl3+"push: "+strconv.Quote(entry.Push))
				}
				if entry.Prompt != "" {
					replacement = append(replacement, lvl3+"prompt: "+strconv.Quote(entry.Prompt))
				}
			}
		}

		var newFrontLines []string
		switch {
		case profilesStart >= 0:
			newFrontLines = append(newFrontLines, frontLines[:profilesStart]...)
			newFrontLines = append(newFrontLines, replacement...)
			newFrontLines = append(newFrontLines, frontLines[profilesEnd:]...)
		case len(profiles) > 0:
			// No existing block: insert after the agent: block (or append
			// one with an agent: header if there is no agent: key at all;
			// the indented block alone would land in the last section).
			if agentLine < 0 {
				newFrontLines = append(append(slices.Clone(frontLines), "agent:"), replacement...)
			} else {
				agentEnd := len(frontLines)
				for j := agentLine + 1; j < len(frontLines); j++ {
					l := frontLines[j]
					if strings.TrimSpace(l) == "" {
						continue
					}
					if l[0] != ' ' && l[0] != '\t' { // next top-level key
						agentEnd = j
						break
					}
				}
				newFrontLines = append(newFrontLines, frontLines[:agentEnd]...)
				newFrontLines = append(newFrontLines, replacement...)
				newFrontLines = append(newFrontLines, frontLines[agentEnd:]...)
			}
		default:
			// Block not found and profiles is empty: nothing to do.
			return frontLines, nil
		}
		return newFrontLines, nil
	}
}
