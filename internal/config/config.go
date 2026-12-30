package config

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/vnovick/itervox/internal/issuefilter"
	"github.com/vnovick/itervox/internal/profiles"
	"github.com/vnovick/itervox/internal/workflow"
)

// profiles_Lookup is a thin wrapper that lets parseAgentProfiles call the
// built-in profile registry without colliding with the local profiles map
// variable name elsewhere in this file.
func profiles_Lookup(name string) *profiles.Builtin {
	return profiles.Lookup(name)
}

// IsBuiltinProfile reports whether name is a profile the binary embeds
// (merge-bot): its entry may leave out the command, backend, allowed
// actions and prompt files, which Load fills in from the embedded profile.
func IsBuiltinProfile(name string) bool { return profiles_Lookup(name) != nil }

var envVarRe = regexp.MustCompile(`^\$([A-Za-z_][A-Za-z0-9_]*)$`)

// LatestWorkflowSchemaVersion is the newest WORKFLOW.md front-matter shape
// accepted for daemon startup.
const LatestWorkflowSchemaVersion = 2

// DefaultDependencyAuditRefreshIntervalMs / TimeoutMs / BatchSize are the
// config-loader defaults for the off-loop dependency-audit refresh (see
// AgentConfig.DependencyAuditRefresh* below). Exported so
// internal/orchestrator can fall back to the same values when clamping a
// non-positive runtime value (Task 6 review Gap F): positiveIntField already
// floors these at load time for anything reachable from WORKFLOW.md, so a
// non-positive value can only originate from a hand-constructed
// config.Config (tests). If it ever reached production unclamped,
// batchSize<=0 would silently disable the refresh and
// context.WithTimeout(ctx, 0<=timeout) would make every batch fetch nothing
// while still arming the throttle. Sharing these constants keeps the
// load-time default and the runtime clamp from drifting apart.
// The interval default is 10 minutes, NOT a poll-interval-scale value, and that
// is deliberate. This throttle is the only thing bounding how often a given
// audit row costs a tracker request, and the dependency audit is one of the
// largest consumers of the tracker's request budget (see issue #42: it was
// ~28% of Linear traffic on a real deployment that sat at zero remaining
// budget for 35 minutes of every hour).
//
// An interval SHORTER than polling.interval_ms never binds — every row is
// eligible on every tick — so the batch cap alone governs, and at
// BatchSize=100 against a 60s poll that is 6000 requests/hour from this path
// alone, roughly 2.4x Linear's documented 2500/hour ceiling. At 10 minutes a
// 59-row audit set costs ~354/hour instead. Raise it if you want fresher
// dependency state and have the budget; do not lower it below
// polling.interval_ms without checking the rate-limit headroom the dashboard
// already reports.
const (
	DefaultDependencyAuditRefreshIntervalMs = 600000
	DefaultDependencyAuditRefreshTimeoutMs  = 30000
	DefaultDependencyAuditRefreshBatchSize  = 100
)

// DefaultDepsAnalyzerTimeoutMs / DefaultDepsAnalyzerChunkSize are exported so
// the analyzer service clamps to the SAME values the loader defaults to. A
// second copy in the service would drift.
const (
	DefaultDepsAnalyzerTimeoutMs = 600000 // 10 min — matches the dashboard's poll deadline
	DefaultDepsAnalyzerChunkSize = 75
)

// DefaultServerPort is the HTTP port bound when `server.port` is absent from
// WORKFLOW.md. A fixed default — not ephemeral — so the dashboard URL survives
// daemon restarts and config reloads; 8090 matches the Vite dev proxy target.
// `itervox init` does NOT scaffold this default: it writes an explicit
// `server.port: 0` (OS-assigned), the knob for running several daemons at
// once, so this constant only applies when `server.port` is omitted from
// WORKFLOW.md entirely (e.g. hand-written or older configs).
const DefaultServerPort = 8090

// DefaultRateLimitReservePercent is the share of the tracker request budget
// reserved for writes. Mirrored by orchestrator.DefaultRateLimitReservePercent
// so a hand-built config.Config clamps to the same value the loader defaults
// to.
const DefaultRateLimitReservePercent = 10

// DefaultDependenciesConfidenceThreshold / DefaultDependenciesStalenessHours
// are the config-loader defaults for DependenciesConfig. Exported so callers
// that need to fall back to the same values (e.g. clamping a
// hand-constructed config.Config in tests) do not drift from the load-time
// default.
const (
	DefaultDependenciesConfidenceThreshold = 0.7
	DefaultDependenciesStalenessHours      = 168
)

// DefaultDependenciesAutoAnalyzeMinIntervalMinutes /
// DefaultDependenciesAutoAnalyzeDebounceMinutes are the config-loader
// defaults for auto-analyzer triggering. These values parse via positiveIntField
// so <=0 in YAML becomes the default; unlike escalate_blocked_after_hours,
// there is no meaningful zero here (analyzer must not run every tick).
const (
	DefaultDependenciesAutoAnalyzeMinIntervalMinutes = 60
	DefaultDependenciesAutoAnalyzeDebounceMinutes    = 5
)

const (
	// DepsAnalysisModeAuto schedules the LLM dependency analyzer automatically.
	DepsAnalysisModeAuto = "auto"
	// DepsAnalysisModeManual leaves the analyzer to explicit operator triggers.
	DepsAnalysisModeManual = "manual"
)

// agent.rate_limit_error_patterns_mode values (CORE-100).
const (
	// RateLimitPatternsModeReplace (the default) makes a non-empty
	// agent.rate_limit_error_patterns the whole list: the built-in defaults
	// no longer apply.
	RateLimitPatternsModeReplace = "replace"
	// RateLimitPatternsModeExtend adds the operator's patterns to the
	// built-in defaults.
	RateLimitPatternsModeExtend = "extend"
)

// ValidateRateLimitPatternsMode reports whether mode is an accepted
// agent.rate_limit_error_patterns_mode value. Exact lowercase tokens only.
func ValidateRateLimitPatternsMode(mode string) error {
	switch mode {
	case RateLimitPatternsModeReplace, RateLimitPatternsModeExtend:
		return nil
	}
	return fmt.Errorf("config: agent.rate_limit_error_patterns_mode must be %q or %q, got %q",
		RateLimitPatternsModeExtend, RateLimitPatternsModeReplace, mode)
}

// ValidateDepsAnalysisMode reports whether mode is an accepted
// dependencies.analysis_mode value. Exact lowercase tokens only.
func ValidateDepsAnalysisMode(mode string) error {
	switch mode {
	case DepsAnalysisModeAuto, DepsAnalysisModeManual:
		return nil
	}
	return fmt.Errorf("config: dependencies.analysis_mode must be %q or %q, got %q",
		DepsAnalysisModeAuto, DepsAnalysisModeManual, mode)
}

// DependenciesOrderingCriticalPath / DependenciesOrderingCriticalPathStrict /
// DependenciesOrderingSimple are the accepted values for
// dependencies.ordering. DefaultDependenciesOrdering is the config-loader
// default (critical-path-aware dispatch ordering).
//
// critical_path and critical_path_strict differ ONLY in whether the priority
// band outranks graph leverage. critical_path compares priority first, so
// fan-out/chain-length only break ties within one band; critical_path_strict
// compares fan-out first, so a high-leverage blocker dispatches ahead of an
// unrelated urgent leaf. See SortForDispatchCriticalPath and
// SortForDispatchCriticalPathStrict in internal/orchestrator.
// DefaultDependenciesEscalateHours is the config-loader default for
// dependencies.escalate_blocked_after_hours: how long an issue may sit
// blocked before automation escalation triggers. An explicit `0` disables
// escalation (a meaningful, deliberately-chosen value) and must NOT be
// treated as "absent" — see the parse site in LoadFromFrontMatter, which
// uses a plain intField + explicit sign check instead of positiveIntField
// specifically to preserve that distinction.
// ReviewQuorumAnyBlock / ReviewQuorumMajority / ReviewQuorumUnanimous are the
// accepted values for agent.review_quorum, deciding how multiple reviewer
// verdicts combine into one outcome (#58).
//
// The default is deliberately the STRICTEST of the three: with any_block, a
// single reviewer raising a concern blocks. A review gate that gets weaker as
// you add reviewers would be a strange default — adding a second opinion
// should never make it easier to ship.
const (
	ReviewQuorumAnyBlock  = "any_block"
	ReviewQuorumMajority  = "majority"
	ReviewQuorumUnanimous = "unanimous"
	DefaultReviewQuorum   = ReviewQuorumAnyBlock
)

const (
	DependenciesOrderingCriticalPath       = "critical_path"
	DependenciesOrderingCriticalPathStrict = "critical_path_strict"
	DependenciesOrderingSimple             = "simple"
	DefaultDependenciesOrdering            = DependenciesOrderingCriticalPath
	DefaultDependenciesEscalateHours       = 48
)

// TrackerConfig holds tracker-related configuration.
type TrackerConfig struct {
	Kind     string
	Endpoint string
	APIKey   string
	// ProjectSlug is the project scope: a Linear project slug (optional;
	// empty reads every project), a GitHub owner/repo, or the local
	// tracker's identifier prefix.
	ProjectSlug string
	// Assignee narrows a Linear tracker to the issues assigned to one user
	// (#182): "me" (the API key's own user), a user id, or an email. ANDed
	// with ProjectSlug and Labels; alone it reads that user's issues in
	// every project of every team the key can read. Resolved to a user id
	// once per load, off the event loop. Load-time only: the dashboard's
	// scope filter changes the tracker client's runtime scope, not this
	// field. With tracker.kind local it is a name: only the issue files
	// whose `assignee` names it (ignoring case) are listed and dispatched,
	// so teammates sharing the files each run their own issues.
	Assignee string
	// Team narrows an assignee scope to one Linear team, by key (ENG) or id
	// (#182). Ignored without Assignee.
	Team string
	// Labels narrows a Linear tracker to the issues carrying ANY of these
	// labels (#182), ANDed with the project and assignee. Empty: no label
	// filter. Load-time only, like Assignee.
	Labels []string
	// Filter is tracker.filter (#198): groups of conditions, ANDed inside a
	// group and ORed between groups. When set it replaces ProjectSlug (for
	// Linear), Assignee, Team and Labels, which act as one implicit group
	// otherwise; setting both is a validation error. Load-time config: the
	// dashboard's scope save changes the tracker client's runtime filter
	// (and WORKFLOW.md, reload-fenced), not this field.
	Filter         issuefilter.Filter
	ActiveStates   []string
	TerminalStates []string
	// WorkingState is the state name to transition an issue to when it is
	// dispatched to an agent (e.g. "In Progress"). Empty string = no transition.
	WorkingState string
	// CompletionState is the state name to transition an issue to when the agent
	// finishes successfully (e.g. "In Review", "Done"). Empty string = no transition.
	// When set, the issue leaves active_states so Itervox stops re-dispatching it.
	CompletionState string
	// BacklogStates are always fetched and shown as the leftmost board column(s).
	// Defaults to ["Backlog"] for linear, [] for github.
	BacklogStates []string
	// FailedState is the state to move issues to when max retries are exhausted.
	// When empty, issues are paused instead of transitioned.
	FailedState string
	// Outbox enables the write-ahead outbox for tracker state transitions and
	// comments: writes are persisted durably and flushed by an independent
	// worker instead of being made synchronously (with inline retries) from
	// the orchestrator's completion/failed-state paths. Default true; set
	// false as a kill switch to restore the old synchronous behavior.
	Outbox bool
	// PushIntervalMs is tracker.push_interval_ms (#115): how long a
	// non-urgent outbox write waits for its issue's batch before it is
	// pushed. Inside one batch only an issue's last state move is sent;
	// comments keep their order. Urgent writes (input-required questions and
	// replies, failure notices, operator comments) skip it. 0 pushes every
	// write as soon as the flusher sees it; a negative value falls back to
	// the default. Only used with Outbox on. Load-time only: no runtime
	// setter, so it is not in the cfgMu allowlist.
	PushIntervalMs int
	// CommentCommands (#84) lets repository maintainers drive Itervox from
	// GitHub issue comments (`/itervox run|stop|review`). Off by default;
	// GitHub only. Read once at startup.
	CommentCommands CommentCommandsConfig
	// Store (#113) keeps a local copy of the tracked issues under .itervox/
	// and serves the orchestrator's and dashboard's list reads from it; a
	// background sync refreshes it from the tracker. Linear and GitHub only.
	// Read once at startup.
	Store TrackerStoreConfig
	// GitHubProject is tracker.github_project; nil without it.
	GitHubProject *GitHubProjectConfig
	// Webhooks is tracker.webhooks (#131): signed Linear/GitHub deliveries
	// refresh the store by issue, and the store's periodic pull slows to the
	// safety-net interval.
	Webhooks TrackerWebhooksConfig
	// Sync is tracker.sync (#118): two-way sync of the local issue files
	// with a Linear project or GitHub repository. kind: local only. Read
	// once at startup.
	Sync TrackerSyncConfig
	// LabelTransitions is tracker.label_transitions (#368): label edits the
	// daemon applies itself when an issue enters a state. Read once at load
	// (not a cfgMu field).
	LabelTransitions []LabelTransition
}

// DefaultTrackerPushIntervalMs is tracker.push_interval_ms when unset (#115):
// long enough to fold a run's closing moves (completion state, review state)
// into one write, short enough that the tracker trails the board by seconds.
const DefaultTrackerPushIntervalMs = 10000

// TrackerStoreConfig configures the local tracker store (#113).
// GitHubProjectConfig is tracker.github_project: a GitHub Projects (v2)
// board whose single-select status field holds the issue states, read and
// written instead of state labels (tracker.kind github only). Load-time
// only, NOT in the cfgMu allowlist.
type GitHubProjectConfig struct {
	// Owner is the user or organization that owns the project; empty is
	// the owner of tracker.project_slug.
	Owner string
	// Number is the project's number, as in
	// github.com/users/<owner>/projects/<number>.
	Number int
	// StatusField is the single-select field whose options are the states
	// (active_states, terminal_states, …); default "Status".
	StatusField string
	// Query filters the project's items on GitHub's side (the project
	// filter syntax, e.g. "is:open"); empty reads every item.
	Query string
}

type TrackerStoreConfig struct {
	// Enabled turns the store on (Linear and GitHub only). Default true
	// (#132): the claim check (#116) re-reads each issue by ID before an
	// agent starts, so a change a person made since the last sync is seen.
	// `enabled: false` restores direct polling.
	Enabled bool
	// SyncIntervalMs is how often the store re-pulls from the tracker
	// (default 60000). Reads between syncs cost no tracker requests. On
	// Linear and GitHub a pull asks only for what changed since the last one
	// (#114).
	SyncIntervalMs int
	// FullSyncIntervalMs is how often a pull is a full one even so (#114,
	// default 3600000): it catches what a changes listing cannot show, such
	// as an issue moved to another project or repository, or deleted on
	// GitHub.
	FullSyncIntervalMs int
}

// TrackerWebhooksConfig is tracker.webhooks (#131).
type TrackerWebhooksConfig struct {
	// Enabled serves POST /api/v1/webhooks/<kind> and slows the store's
	// periodic pull to SafetyNetIntervalMs. Needs tracker.store.enabled and
	// a Secret.
	Enabled bool
	// Secret signs deliveries ($VAR resolves from the environment); an
	// unsigned or wrongly signed delivery is dropped.
	Secret string
	// SafetyNetIntervalMs is the store's pull interval while webhooks are on
	// (default 600000): it repairs missed deliveries.
	SafetyNetIntervalMs int
}

// DefaultTrackerWebhookSafetyNetMs is tracker.webhooks.safety_net_interval_ms
// when unset.
const DefaultTrackerWebhookSafetyNetMs = 600000

// BudgetConfig is agent.budget (#136). Zero (the default) means no limit.
type BudgetConfig struct {
	// Tokens is the most input plus output tokens one issue may use.
	Tokens int
	// CostUSD is the most estimated cost one issue may run up (Claude runs
	// only: Codex reports no cost).
	CostUSD float64
}

// Enabled reports whether any limit is set.
func (b BudgetConfig) Enabled() bool { return b.Tokens > 0 || b.CostUSD > 0 }

// PollingConfig holds polling settings.
type PollingConfig struct {
	IntervalMs int
	// RateLimitReservePercent is the share of the tracker's request budget
	// held back for writes. Below it, the orchestrator stops spending
	// requests on polling reads so state transitions, comments and the
	// input-resume path can still land (issue #42-E: reads and writes drew on
	// one budget, so polling exhausted the hour early and then starved the
	// very writes that would have drained the queue).
	//
	// An explicit 0 disables shedding entirely. Values >= 100 would shed
	// permanently and are clamped to the default.
	RateLimitReservePercent int
	// AutomationIntervalMs is how often the automation event poll
	// (tracker_comment_added, issue_entered_state, issue_moved_to_backlog)
	// lists issues from the tracker (#155). The poll stretches it while the
	// tracker's remaining request budget is low. Load-time only: no runtime
	// setter, so it is not in the cfgMu allowlist.
	AutomationIntervalMs int
}

// DefaultAutomationPollIntervalMs is polling.automation_interval_ms when
// unset: the automation event poll's historical fixed 15s cadence.
const DefaultAutomationPollIntervalMs = 15000

// WorkspaceConfig holds workspace settings.
type WorkspaceConfig struct {
	Root string
	// AutoClearWorkspace removes the cloned workspace directory after a task
	// succeeds (reaches the completion state) so disk space is reclaimed
	// automatically. Logs are kept separately and unaffected.
	AutoClearWorkspace bool
	// Worktree enables git worktree mode. When true, Itervox manages
	// per-issue git worktrees inside workspace.root instead of creating
	// one empty directory per issue. Requires the base git clone at
	// workspace.root to already exist. Default: false.
	Worktree bool
	// CloneURL is the git remote URL used to initialise the bare clone when
	// worktree mode is enabled. When empty and worktree is true, the caller
	// must ensure a git repo already exists at Root.
	CloneURL string
	// BaseBranch is the branch worktrees are created from (default: "main").
	BaseBranch string
	// CopyFiles are paths or globs, relative to the repository root that
	// holds WORKFLOW.md, copied into each new worktree before
	// hooks.after_create runs and refreshed on later runs (#250). Only
	// gitignored files are copied. Empty (the default): nothing is copied.
	CopyFiles []string
	// CopyFilesMaxBytes caps the bytes CopyFiles copies into one worktree
	// per run (default 10 MB); the rest is skipped and reported.
	CopyFilesMaxBytes int
	// PortRange is workspace.port_range as written ("41000-41999" by
	// default); PortMin and PortMax are its bounds. Each issue's workspace
	// gets one port from it as ITERVOX_PORT (#250).
	PortRange        string
	PortMin, PortMax int
	// DiskWarnFreeGB: below this many GB free on the volume holding Root,
	// the dashboard and the desktop tray warn (workspace.disk_warn_free_gb,
	// default 5; 0 turns the warning off). Read-only after startup.
	DiskWarnFreeGB int
	// DiskPauseFreeGB: below this many GB free, all dispatch is paused
	// until free space is back above it (workspace.disk_pause_free_gb,
	// default 0 = never). Read-only after startup.
	DiskPauseFreeGB int
}

// DefaultTrackerStoreSyncIntervalMs is tracker.store.sync_interval_ms when
// unset.
const DefaultTrackerStoreSyncIntervalMs = 60000

// DefaultTrackerStoreFullSyncIntervalMs is tracker.store.full_sync_interval_ms
// when unset or not positive (#114).
const DefaultTrackerStoreFullSyncIntervalMs = 3600000

// DefaultReviewerPrompt is used when reviewer_prompt is absent from WORKFLOW.md.
//
// Reviewers are read-only (#79): they judge the change and record a verdict;
// they never commit, push or move the issue. Requested fixes go back to the
// worker through the verdict's reasons and line comments, which Itervox posts
// on the issue.
const DefaultReviewerPrompt = `You are an AI code reviewer for issue {{ issue.identifier }}: {{ issue.title }}.

You are a read-only reviewer. Do not edit files, commit, push or move the issue:
Itervox flags a reviewer that changes the branch and counts its verdict as a block.

Your job:
1. Read the "## Changes to Review" block below (the diff against the base branch)
   and the latest handoff. Open files in the workspace for context as needed.
2. Review for: correctness, test coverage, edge cases, security issues.
3. Record your verdict as the "## Review Verdict (required)" block describes:
   approve, or block with the reasons and line comments the worker must address.

Be concise. Focus on real problems, not style nits.`

// AgentProfile holds settings for a named agent profile.
type AgentProfile struct {
	// Command overrides the default agent CLI command (e.g. "claude --model ...").
	Command string
	// Prompt is the legacy inline role description for this sub-agent.
	// Schema 2 rejects this field; it remains for legacy migration and tests.
	Prompt string
	// SoulFile is the configured path to this profile's SOUL.md file, relative
	// to WORKFLOW.md when not absolute.
	SoulFile string
	// InstructionsFile is the configured path to this profile's INSTRUCTIONS.md
	// file, relative to WORKFLOW.md when not absolute.
	InstructionsFile string
	// Soul is the loaded SOUL.md template content for this profile.
	Soul string
	// Instructions is the loaded INSTRUCTIONS.md template content for this profile.
	Instructions string
	// Backend optionally overrides runner selection when it cannot be inferred
	// from the command binary alone (for example, a wrapper script around codex).
	Backend string
	// Pool names a separate quota pool for the profile's backend, for a
	// profile that points a known agent CLI at another model server (for
	// example `ANTHROPIC_BASE_URL=http://127.0.0.1:<port> claude`, pool
	// "local"). The run's circuit breaker key is then the lane
	// "claude/local", so a limit on plain claude does not hold it, and
	// agent.backend_fallback can name the lane as its own step. Empty (the
	// default) shares the backend's breaker. Matches [a-z0-9-]+. YAML key:
	// pool. Load-time only: the dashboard profile editor carries it over.
	// A profile with a ModelServer and no pool gets its server's pool here
	// (AssignModelServerPools), with PoolAuto set.
	Pool string
	// PoolAuto is set when Pool was derived from ModelServer
	// (AssignModelServerPools) rather than configured; such a pool is not
	// written back to WORKFLOW.md.
	PoolAuto bool
	// ModelServer is the base URL of the model server this profile's agent
	// talks to, as configured: an http(s) URL or a whole $VAR. Itervox sets
	// the variable the profile's backend reads (ModelServerEnvVar) when it
	// runs the agent. Empty (the default): none. YAML key: model_server.
	ModelServer string
	// ModelServerURL is ModelServer with a $VAR resolved, set by
	// ApplyProfileModelServer; "" without a model server.
	ModelServerURL string
	// ModelServerName names the quota pool of this profile's model server,
	// shared by every profile on that server (AssignModelServerPools);
	// without it the pool is "model-<profile>" after the first such
	// profile by name. Matches [a-z0-9-]+; needs ModelServer. Empty (the
	// default): derived. YAML key: model_server_name. Load-time only: the
	// dashboard profile editor carries it over.
	ModelServerName string
	// ReadTimeoutMs, TurnTimeoutMs and StallTimeoutMs override the
	// agent-level timeouts for this profile's runs; 0 (absent) inherits
	// them, raised to the model-server defaults when the profile has a
	// model_server and the run uses its own backend (ProfileTimeouts). YAML
	// keys: read_timeout_ms, turn_timeout_ms, stall_timeout_ms; positive
	// values up to MaxTimeoutMs.
	ReadTimeoutMs  int
	TurnTimeoutMs  int
	StallTimeoutMs int
	// Enabled controls whether the profile is selectable and dispatchable.
	// Nil means true for backward compatibility with older tests/config literals.
	Enabled *bool
	// AllowedActions grants the profile access to daemon-backed actions such as
	// tracker comments or provide-input. Empty = no extra actions.
	AllowedActions []string
	// CreateIssueState is the tracker state/column used when the create_issue
	// action is allowed for this profile.
	CreateIssueState string
	// CreateIssueLabels is the allow-list of labels a create_issue call may
	// put on the new issue (#253); a requested label outside it is refused
	// with agent_action_denied. Empty (the default) allows no labels.
	// YAML key: create_issue_labels.
	CreateIssueLabels []string
	// PermissionMode selects the approval/sandbox flags this profile's agent
	// turns launch with: "bypass" or "sandbox". Empty inherits
	// agent.permission_mode, else bypass (the long-standing behaviour). Both are non-interactive — itervox is headless, so a mode
	// that can pause for approval hangs the turn until the timeout kills it.
	// See internal/agent/permission.go (issue #66).
	PermissionMode string
	// Isolation runs this profile's agent inside an operating-system
	// sandbox (#258): "process", or "none" for no sandbox. Empty inherits
	// agent.isolation. See internal/agent/isolation.go.
	Isolation string
	// IsolationExtraWrite are absolute paths (or ~/...) added to the
	// sandbox's writable list. Used only with isolation "process".
	IsolationExtraWrite []string
	// IsolationExtraDeny are absolute paths (or ~/...) added to the
	// sandbox's unreadable list. Used only with isolation "process".
	IsolationExtraDeny []string
	// Egress closes this profile's network but for an allowlist (with
	// isolation "process" only): "allowlist", or "off". Empty inherits
	// agent.egress. See internal/config/egress.go. YAML key: egress.
	// Load-time only: the dashboard profile editor carries it over.
	Egress string
	// EgressAllow are hosts (host, host:port, *.domain) this profile may
	// reach on top of agent.egress_allow and the defaults. YAML key:
	// egress_allow.
	EgressAllow []string
	// EgressDefaults overrides agent.egress_defaults for this profile; nil
	// inherits it. YAML key: egress_defaults.
	EgressDefaults *bool
	// Push is who publishes this profile's branch: "agent" (the agent
	// pushes and opens its pull request, as before) or "daemon" (patches
	// only: the agent gets no forge credentials, its push and pull-request
	// commands are refused, and the daemon pushes after the run's gates).
	// Empty inherits agent.push. See internal/config/push.go. YAML key:
	// push. Load-time only: the dashboard profile editor carries it over.
	Push string
	// RequireEvidence lists the checks a run of this profile must prove
	// before Itervox moves its issue to completion_state (#80). Each name
	// but "ci" must appear as a passing entry in the run's evidence file
	// (run.evidence_path), recorded on the worktree's current commit; "ci"
	// requires the run's pull request to have only passing checks. Empty
	// (the default) turns the gate off. YAML key: require_evidence.
	RequireEvidence []string
	// Verify lists checks the daemon runs itself in the worktree after a
	// successful run of this profile, before the run counts as succeeded
	// (signed checks: the writer is never the judge). Each is recorded and
	// signed by internal/attest; any non-zero exit holds the run like a
	// failed require_evidence gate. A name also in RequireEvidence is
	// satisfied by this run, not by the agent's evidence file. Empty (the
	// default) runs nothing. YAML key: verify. Load-time only: the
	// dashboard profile editor carries it over.
	Verify []VerifyCheck
	// Pack is the "publisher/name@version" of the enabled pack this profile
	// came from (docs/design/packs.md); "" for a project profile. Set by the
	// pack resolver at load; read-only after it. The profile editor never
	// writes a pack profile into WORKFLOW.md.
	Pack string
	// BackendCommands are a pack profile's commands on the other backends
	// its pack lists (backend → the backend's CLI with the pack's models
	// and args for it, docs/design/packs.md §5.4). The dispatch resolver
	// uses one when the issue's backend (an operator pin, an automatic
	// switch, backend_fallback) differs from Command's. Set by the pack
	// resolver at load; nil for a project profile. Load-time.
	BackendCommands map[string]string
}

// DefaultHandoffBudgetBytes is agent.handoff_budget_bytes' default: 30 KiB
// of prior handoffs in each worker prompt (#369).
const DefaultHandoffBudgetBytes = 30 * 1024

// AgentConfig holds agent runner settings.
type AgentConfig struct {
	MaxConcurrentAgents        int
	MaxConcurrentAgentsByState map[string]int
	// PauseDispatchWhenAnyInState lists tracker states (case-insensitive); when
	// ANY tracked issue is in one of these states, no new dispatch may begin
	// regardless of available slots. Use case: pause Todo dispatch while any
	// issue is "In Review" so PRs queue and merge before the next start. Empty
	// disables the guard. Snapshotted into State at tick boundary.
	PauseDispatchWhenAnyInState []string
	// MergeStrategy controls how the daemon-backed `merge_pr` agent action
	// finalizes a pull request: "squash" (default), "rebase", or "merge".
	// Read at request time by the merge_pr handler; misconfigured values
	// fall back to "squash".
	MergeStrategy string
	// MergeBlockLabels lists case-insensitive PR labels that, when present,
	// cause the `merge_pr` action to refuse the merge with reason
	// "blocked_label:<label>". Empty list disables the guard. Default at
	// load time:
	//   ["needs-human", "migration", "auth", "feature-flag", "breaking"]
	MergeBlockLabels []string
	// AllowUncheckedMerge controls the SRV-1 unarmed-gate refusal in the
	// merge_pr agent action. gh's `pr checks --required` exits non-zero with
	// "no required checks reported" on a repo with no branch-protection
	// required checks configured — that is an unarmed gate (spec F3: "a gate
	// that can never fail is not a gate"), so the default (false) refuses the
	// merge with reason "unarmed_gate:...". Set true to proceed anyway,
	// logging a loud warning instead of refusing. Read-only after startup.
	AllowUncheckedMerge bool
	// MergePR is agent.merge_pr (#398): allowed bases, blockers first,
	// same parent and named checks for merge_pr. Read-only after startup.
	MergePR MergePRPolicy
	// PreferHighOutdegreeSort, when true, inserts a tiebreaker between
	// priority and createdAt that ranks issues which block more dependent
	// siblings first (P2). Default false to preserve existing behaviour.
	PreferHighOutdegreeSort bool
	// TransportErrorPatterns lists case-insensitive substrings that, when
	// matched against an agent-runner error message, classify the failure
	// as a transient transport error (codex "stream disconnected", network
	// hiccups, etc.) so the orchestrator pauses dispatch with reason
	// "transport_error" instead of marking the issue failed. todolist4 A.4.
	TransportErrorPatterns []string
	// ProviderErrorPatterns, NetworkErrorPatterns, DiskErrorPatterns and
	// ForgeErrorPatterns are the fault signatures (#390): case-insensitive
	// substrings that, matched against a failed run's terminal error line
	// (redacted), class the failure as exogenous with that cause (a model
	// provider 5xx or overload, a network or DNS failure, a full disk, the
	// git remote unreachable). A failure that matches none is "unknown" and
	// is handled as before. Load-time (not in the cfgMu allowlist).
	ProviderErrorPatterns []string
	NetworkErrorPatterns  []string
	DiskErrorPatterns     []string
	ForgeErrorPatterns    []string
	// MaxAutomationQueueLength caps durable automation dispatch entries waiting
	// for worker capacity or dependency resolution. Values <= 0 use the default
	// of 100; the queue is never unlimited.
	MaxAutomationQueueLength int
	// MaxRetryBackoffMs caps the exponential back-off between agent retries.
	// The progression is 10 s × 2^(attempt-1): 10 s, 20 s, 40 s, 80 s, 160 s,
	// then capped at MaxRetryBackoffMs for all subsequent attempts.
	// Values <= 0 fall back to the default. Retry count is controlled by
	// MaxRetries.
	// Default: 300 000 ms (5 min).
	MaxRetryBackoffMs int
	MaxTurns          int
	// HandoffBudgetBytes caps the `## Prior Agent Handoffs` block in each
	// worker prompt (#369, agent.handoff_budget_bytes); <= 0 is the default
	// (DefaultHandoffBudgetBytes). Load-time.
	HandoffBudgetBytes int
	Command            string
	// Backend optionally overrides runner selection for the default agent command
	// when it cannot be inferred from the command string alone.
	Backend string
	// TurnTimeoutMs is the hard wall-clock limit for an entire agent session
	// (all turns combined). When the limit is exceeded the subprocess is killed
	// and the issue is scheduled for retry. Default: 3 600 000 ms (1 hour).
	// Set to 0 to disable.
	TurnTimeoutMs int
	// ReadTimeoutMs is the per-read timeout on the subprocess stdout pipe. If
	// no bytes arrive within this window the read is considered stalled and the
	// subprocess is killed. This catches hangs at the OS/pipe level before the
	// higher-level stall detector fires. Default: 30 000 ms (30 s).
	ReadTimeoutMs int
	// StallTimeoutMs is the orchestrator-level inactivity timeout. The
	// orchestrator checks every tick whether any running worker has produced an
	// SSE event within this window; if not, it cancels the worker context and
	// schedules a retry. Unlike ReadTimeoutMs (pipe-level), this operates on
	// the parsed event stream and can detect semantic stalls (e.g. the agent is
	// looping without making progress). Default: 300 000 ms (5 min).
	// Set to ≤ 0 to disable stall detection entirely.
	StallTimeoutMs int
	// DependencyAuditRefreshIntervalMs is the minimum gap between refreshes of
	// the same dependency-audit row. Startup-only: there is no HTTP setter, so
	// it needs no cfgMu guard (same reasoning as StallTimeoutMs — see
	// CLAUDE.md, section "`cfgMu` guards exactly these fields (and nothing
	// else)").
	DependencyAuditRefreshIntervalMs int
	// DependencyAuditRefreshTimeoutMs bounds one off-loop refresh batch.
	// Startup-only; see DependencyAuditRefreshIntervalMs.
	DependencyAuditRefreshTimeoutMs int
	// DependencyAuditRefreshBatchSize caps how many rows one batch may fetch.
	// Replaces the former dependencyAuditRefreshPerTickBudget constant, whose
	// value of 20 existed only because the fetches blocked the event loop.
	// Startup-only; see DependencyAuditRefreshIntervalMs.
	DependencyAuditRefreshBatchSize int
	// SSHHosts is an optional list of "host" or "host:port" addresses.
	// When set, agent turns are executed on these hosts via SSH in order,
	// falling back to the next host on failure. Empty = run locally.
	SSHHosts []string
	// SSHHostDescriptions maps SSH host address -> optional human-readable label.
	// Keys must match entries in SSHHosts. The dashboard shows these descriptions
	// alongside the host list, and runtime edits persist them back to WORKFLOW.md.
	SSHHostDescriptions map[string]string
	// SSHStrictHostChecking is the default StrictHostKeyChecking mode applied
	// to every SSH-hosted runner command, unless overridden per-host via
	// SSHStrictHostByHost. Defaults to "accept-new" (TOFU — pin on first
	// contact, reject on mismatch). Other valid values: "yes", "no", "ask",
	// "off". Read at startup and applied via agent.SetSSHStrictHostDefault.
	// T-32.
	SSHStrictHostChecking string
	// SSHStrictHostByHost maps SSH host address -> StrictHostKeyChecking mode
	// (overrides SSHStrictHostChecking for the specific host). Useful for
	// per-host hardening (e.g. "yes" on production, "no" on a sandbox VM).
	// Applied via agent.SetSSHStrictHostOverrides. T-32.
	SSHStrictHostByHost map[string]string
	// DispatchStrategy controls how issues are routed to SSH hosts when
	// multiple are configured. Valid values: "round-robin" (default),
	// "least-loaded". Ignored when SSHHosts is empty.
	DispatchStrategy string
	// ReviewerPrompt is the Liquid template used when a reviewer worker is
	// dispatched (e.g. via the AI Review button). Falls back to DefaultReviewerPrompt.
	// Deprecated: prefer ReviewerProfile which uses the profile's own prompt.
	ReviewerPrompt string
	// ReviewerProfile is the name of the agent profile used for code review.
	// When set, the reviewer uses this profile's command, backend, and prompt
	// instead of the legacy ReviewerPrompt field. The reviewer runs as a
	// regular worker in the queue with Kind="reviewer".
	ReviewerProfile string
	// PlannerProfile is the agent profile that drafts an issue's plan
	// (internal/issueplan) in a throwaway checkout, read-only by
	// instruction and in the sandbox permission mode. Empty falls back to
	// ReviewerProfile, then to the default agent.command. Load-time only
	// (not in the cfgMu allowlist).
	PlannerProfile string
	// PlanRequiredLabels gates dispatch on a plan: an issue with one of
	// these labels (case-insensitive) is held as plan_required until its
	// plan is approved, and a plan is drafted for it unless PlanAutoDraft
	// is off. Empty turns the gate off. Load-time only.
	PlanRequiredLabels []string
	// PlanAutoDraft drafts a plan for an issue the plan gate holds that
	// has none yet (default true). Load-time only.
	PlanAutoDraft bool
	// PlanMaxQuestions is how many questions the planner may ask the
	// person per round (agent.plan_max_questions, 0 to MaxPlanQuestions,
	// default DefaultPlanMaxQuestions; #411). 0: it asks none and lists
	// every open decision under assumptions. Load-time only.
	PlanMaxQuestions int
	// NewTaskPlanFirst makes "Create and plan" New task's main action, and
	// `itervox task` plan first unless --start or --no-plan (default
	// false). Load-time only.
	NewTaskPlanFirst bool
	// PlanSplit is agent.plan_split (#388): what a plan split copies to
	// each sub-issue and whether the parent waits for them. Load-time only.
	PlanSplit PlanSplitConfig
	// ReviewerProfiles is the ordered list of profiles used for multi-reviewer
	// fan-out (#58). When it has more than one entry, each reviewer runs
	// SEQUENTIALLY and independently over the same issue and emits a verdict;
	// the combined outcome is decided by ReviewQuorum.
	//
	// Sequential rather than concurrent is deliberate: `State.Running` is keyed
	// by issue.ID (one agent per issue), an invariant dispatch, the janitor,
	// retry, automation, and worktree isolation all depend on. Fan-out here
	// buys independence of judgement, not wall-clock.
	//
	// Empty means "fall back to ReviewerProfile", so existing single-reviewer
	// configs are unaffected.
	ReviewerProfiles []string
	// ReviewQuorum decides how multiple reviewer verdicts combine. One of
	// ReviewQuorumAnyBlock (default — any single blocking verdict blocks),
	// ReviewQuorumMajority, or ReviewQuorumUnanimous (every reviewer must
	// block before the review is treated as blocked).
	ReviewQuorum string
	// AutoReview, when true, automatically dispatches a reviewer worker
	// using ReviewerProfile after each successful worker completion.
	// Requires ReviewerProfile to be set. Default: false.
	AutoReview bool
	// Profiles is an optional map of named agent profiles. Each profile can
	// override the default agent Command. Profiles can be selected per-issue
	// from the web UI.
	Profiles map[string]AgentProfile
	// DepsAnalyzerProfile is the name of the agent profile used to populate
	// the inferred dependency layer for the Deps tab. When empty, the
	// dashboard's "Analyze dependencies" button is disabled and the Deps tab
	// shows tracker-declared edges only.
	DepsAnalyzerProfile string
	// DepsAnalyzerTimeoutMs bounds one analyzer job end to end, all chunks
	// included. Independent of TurnTimeoutMs, whose 1-hour default is far too
	// long for this job. Startup-only: no HTTP setter, so no cfgMu guard is
	// needed (same precedent as StallTimeoutMs).
	DepsAnalyzerTimeoutMs int
	// DepsAnalyzerChunkSize caps how many issues go into one analyzer turn.
	// Startup-only; see DepsAnalyzerTimeoutMs.
	DepsAnalyzerChunkSize int
	// InlineInput makes the tracker the only human reply channel for
	// input-required agents. The agent's question is always posted to the
	// tracker as a comment, and a comment on the issue always resumes the
	// agent — normally in the same session; after a daemon restart that had
	// to rebuild the entry from tracker comments, a fresh session starts with
	// the question and the reply as context. When false (default) the
	// dashboard ALSO offers a reply box. When true the dashboard reply box is
	// hidden and POST /api/v1/issues/{id}/provide-input returns 409 —
	// operators answer in Linear/GitHub. Automation replies (agent-actions
	// provide-input) are unaffected. Default: false.
	InlineInput bool
	// LiveSteering (#178) lets an operator message from the Sessions panel
	// reach a running local Claude turn mid-turn: the turn runs with
	// `--input-format stream-json` and the message is written into its
	// stdin (an omp turn runs in RPC mode and gets it as a steer command).
	// Off (default), and always for other backends and SSH workers, a message
	// waits for the current turn to end and is delivered as the prompt of
	// the next turn, which resumes the same session. Opt-in because a
	// wrapper script that reads its stdin to EOF before starting never sees
	// EOF in streaming mode. Read-only after startup.
	LiveSteering bool
	// ResourceSampling samples each local run's process tree every 2s for
	// CPU, memory, processes, disk I/O and connections
	// (agent.resource_sampling, default true). Read-only after startup.
	ResourceSampling bool
	// ActivityAudit is the per-run activity recording mode
	// (agent.activity_audit): ActivityAuditOff, ActivityAuditSampled (the
	// default) or ActivityAuditPrecise. Read-only after startup.
	ActivityAudit string
	// MaxSwitchesPerIssuePerWindow caps how many times a `rate_limited`
	// automation can swap an issue to a different profile / backend within
	// SwitchWindowHours. Default 2. 0 means "unlimited" (not recommended).
	// Gap E.
	MaxSwitchesPerIssuePerWindow int
	// SwitchWindowHours is the rolling window over which
	// MaxSwitchesPerIssuePerWindow is counted. Default 6. Gap E.
	SwitchWindowHours int
	// SwitchRevertHours, when > 0, triggers a periodic check that reverts
	// rate_limited auto-switched profile/backend overrides whose age has
	// exceeded the TTL. 0 (default) keeps the prior behaviour: overrides
	// only clear on the next successful worker exit. Gap §6.2.
	SwitchRevertHours int
	// RateLimitErrorPatterns are case-insensitive substrings the
	// orchestrator's terminal-failure classifier matches against the
	// worker's last-error text to decide if a failure was rate-limit
	// driven (and so should fire `rate_limited` automations rather than
	// just `run_failed`). Empty → the built-in default list
	// (orchestrator.defaultRateLimitErrorPatterns plus its clause rules and
	// the agent-side standalone 429 rule). A non-empty list either REPLACES
	// the defaults or is ADDED to them, per RateLimitErrorPatternsMode.
	// Gap §5.1.
	RateLimitErrorPatterns []string
	// RateLimitErrorPatternsMode is agent.rate_limit_error_patterns_mode
	// (CORE-100): "replace" (default — the pre-CORE-100 behaviour) or
	// "extend". WORKFLOW.md only; no runtime setter, so it is not in the
	// cfgMu allowlist. Read next to RateLimitErrorPatterns so the classifier
	// always sees a consistent pair.
	RateLimitErrorPatternsMode string
	// BackendFallback is agent.backend_fallback (CORE-054): the declarative
	// per-backend profile mapping used when a backend is limited, with
	// reset-time switch-back and a minimum dwell. Read at config load only;
	// not runtime-mutable, so not in the cfgMu allowlist.
	BackendFallback BackendFallbackConfig
	// MaxRetries is the maximum number of retry attempts before an issue is
	// moved to the failed state. 0 means unlimited retries (legacy behavior).
	// Default: 5.
	MaxRetries int
	// Budget is agent.budget (#136): the most one issue may spend, across
	// all its runs and retries, before it is paused with budget_exceeded.
	Budget BudgetConfig
	// BaseBranch is the remote branch used as the base for git diffs when
	// enriching PR context (e.g. "origin/main", "origin/develop", "origin/master").
	// When empty, Itervox auto-detects via `git symbolic-ref refs/remotes/origin/HEAD`,
	// falling back to "origin/main" if detection fails.
	BaseBranch string
	// PRFooter appends a one-line "Shipped with Itervox" footer to each pull
	// request an agent run produces, once per PR (#81). Off by default.
	// YAML key: agent.pr_footer.
	PRFooter bool
	// Isolation is the default isolation for profiles that do not set
	// their own (#258): "none" (the default, no sandbox) or "process" (the
	// agent subprocess runs inside an OS sandbox). Read-only after startup.
	Isolation string
	// IsolationAllowDirectoryMode lets process isolation load in directory
	// mode (workspace.worktree: false), where each workspace's repository
	// is the agent's own and Itervox's own git there uses its settings
	// (ValidateIsolationWorkspace). Honoured only in the local settings
	// layer. YAML key: agent.isolation_allow_directory_mode. Read-only
	// after startup.
	IsolationAllowDirectoryMode bool
	// Egress is the default egress for profiles that do not set their own
	// (#258 follow-up): "off" (the default) or "allowlist" (with isolation
	// "process": the agent reaches only allowlisted hosts through a
	// per-run proxy). Read-only after startup.
	Egress string
	// EgressAllow are hosts every egress run may reach, on top of the
	// defaults. Read-only after startup.
	EgressAllow []string
	// EgressDefaults adds the backend's model API hosts and the package
	// registries (EgressModelHosts, EgressRegistryHosts) to every egress
	// allowlist. Default true. Read-only after startup.
	EgressDefaults bool
	// Push is the default push mode for profiles that do not set their
	// own: "agent" (the default) or "daemon" (patches only; see
	// AgentProfile.Push). Read-only after startup.
	Push string
	// PermissionMode is agent.permission_mode: the permission mode for runs
	// without a profile and for profiles that leave theirs empty
	// ("bypass" or "sandbox"; a profile's own value wins). Empty means the
	// built-in default (bypass for dispatched runs). Read-only after
	// startup; see ResolvePermissionMode.
	PermissionMode string
	// AvailableModels maps backend names ("claude", "codex") to model options
	// discovered at init time. The dashboard profile editor uses these for the
	// model dropdown. When empty, the frontend falls back to a built-in default
	// list.
	AvailableModels map[string][]ModelOption
	// Playbooks is agent.playbooks (#218): per-task-type playbooks chosen by
	// label, then by a keyword classifier. Load-time config.
	Playbooks PlaybooksConfig
}

// ModelOption represents an available model for a backend. Matches the
// agent.ModelOption type but lives here to avoid import cycles.
type ModelOption struct {
	ID    string `json:"id" yaml:"id"`
	Label string `json:"label" yaml:"label"`
}

// HooksConfig holds lifecycle hook settings.
type HooksConfig struct {
	AfterCreate  string
	BeforeRun    string
	AfterRun     string
	BeforeRemove string
	// AfterRunRequired makes the after_run hook a per-unit gate (spec F3):
	// when true, a worker whose final after_run hook exits non-zero fails the
	// unit instead of reaching TerminalSucceeded. Default false preserves the
	// historical best-effort behavior (hook failures logged and ignored).
	AfterRunRequired bool
	TimeoutMs        int
}

// ServerConfig holds HTTP server settings.
type ServerConfig struct {
	Port *int
	Host string
	// HostSource / PortSource name what set Host / Port (CORE-058):
	// "ITERVOX_SERVER_HOST", "ITERVOX_SERVER_PORT", "PORT", "server.host",
	// "server.port" or "default". Logged at bind time. Read-only after load.
	HostSource string
	PortSource string
	// AllowUnauthenticatedLAN, when true, lets the daemon start (on ANY
	// bind address, loopback included) without requiring ITERVOX_API_TOKEN.
	// Explicit opt-in for trusted environments. Default false: a random
	// token is always auto-generated when no token is set, regardless of
	// bind address — see #48. Bind address is not a security boundary (a
	// loopback daemon behind a tunnel or reverse proxy is exactly as
	// exposed as a non-loopback one), so this is no longer LAN-specific.
	//
	// YAML key: `server.allow_unauthenticated` (preferred). The legacy key
	// `server.allow_unauthenticated_lan` still parses as a deprecated alias
	// (one-time slog.Warn); the new key wins if both are present.
	AllowUnauthenticatedLAN bool
	// AllowedHosts (YAML `server.allowed_hosts`) lists extra Host-header
	// names the dashboard answers in allow_unauthenticated mode. Without a
	// token the server refuses any request addressed to a DNS name other than
	// localhost, server.host, or one listed here (DNS-rebinding protection,
	// CORE-162); IP literals are always accepted. Reverse-proxy, tunnel and
	// MagicDNS hostnames belong here. Ignored in token mode. Read-only after
	// startup.
	AllowedHosts []string
	// AllowedOrigins (YAML `server.allowed_origins`, #231) is the CORS
	// allow-list: origins (scheme://host[:port], normalized as a browser
	// sends them) whose pages may call this daemon's API, and the hub when
	// this daemon serves it, cross-origin with a bearer token — a dashboard
	// hosted elsewhere, for example. Empty (the default) is same-origin
	// only. Read-only after startup.
	AllowedOrigins []string
	// Metrics (YAML `server.metrics`) controls the Prometheus text endpoint
	// GET /metrics (CORE-045). Read-only after startup.
	Metrics MetricsConfig
}

// MetricsConfig is `server.metrics`.
type MetricsConfig struct {
	// Enabled (YAML `server.metrics.enabled`, default false) registers
	// GET /metrics on the dashboard listener, behind the same bearer token
	// as the rest of the API. Off by default so an upgrade exposes nothing
	// new; when off, /metrics answers 404.
	Enabled bool
}

// DependenciesConfig holds settings for the unified dependency graph:
// whether inferred (non-tracker) dependency edges gate automation dispatch,
// and the confidence/staleness thresholds inferred edges are held to.
type DependenciesConfig struct {
	// InferredGating, when true, lets inferred dependency edges (not just
	// tracker-declared blockers) hold automation dispatch until resolved.
	// Default true.
	InferredGating bool
	// ConfidenceThreshold is the minimum confidence score (0.0-1.0) an
	// inferred dependency edge must meet to be treated as gating. Values
	// outside [0,1] fall back to DefaultDependenciesConfidenceThreshold.
	ConfidenceThreshold float64
	// StalenessHours is how long an inferred dependency edge is trusted
	// before it is considered stale and re-evaluated. Non-positive values
	// fall back to DefaultDependenciesStalenessHours.
	StalenessHours int
	// Ordering selects the dispatch ordering strategy: "critical_path"
	// (default) ranks issues by how many dependents they unblock but only
	// within a priority band, "critical_path_strict" ranks by that same
	// graph leverage ahead of the priority band, and "simple" uses the
	// legacy priority/createdAt sort with no graph awareness. An
	// unrecognized value falls back to DefaultDependenciesOrdering with a
	// slog.Warn. See also the deprecated agent.sort.prefer_high_outdegree
	// alias, handled at the parse site.
	Ordering string
	// EscalateBlockedAfterHours is how long an issue may remain blocked
	// before automation escalation fires. Default 48. An explicit `0` is
	// meaningful — it disables escalation — and is preserved as-is. A
	// negative value falls back to DefaultDependenciesEscalateHours with a
	// slog.Warn.
	EscalateBlockedAfterHours int
	// AnalysisMode selects how the LLM dependency analyzer is triggered:
	// "auto" (default) runs it on the scheduler's debounce/min-interval
	// rules; "manual" never schedules it — the Deps tab's Analyze button and
	// POST /api/v1/deps/analyze are the only triggers. The blocker audit (the
	// tracker-declared dependency reads) is unaffected by this setting.
	// Runtime-mutable under cfgMu (see CLAUDE.md); the scheduler reads it
	// through Orchestrator.DepsAnalysisModeCfg, never off this struct.
	AnalysisMode string
	// AutoAnalyzeMinIntervalMinutes is the minimum gap between consecutive
	// dependency analyses on the same issue. Parsed via positiveIntField;
	// <=0 becomes the default. There is no meaningful zero here (unlike
	// escalate_blocked_after_hours) — analyzer must not run every tick.
	AutoAnalyzeMinIntervalMinutes int
	// AutoAnalyzeDebounceMinutes delays analysis start after a dispatch to
	// avoid analyzing while state is still settling. Parsed via positiveIntField;
	// <=0 becomes the default. No meaningful zero — debounce must delay.
	AutoAnalyzeDebounceMinutes int
	// StackedPRs bases an issue's worktree on its blocker's branch instead of
	// workspace.base_branch, when the issue has exactly one live blocker, so
	// the resulting PR shows only the increment rather than its blocker's
	// commits as well.
	//
	// Opt-in (default false): it changes which commit work starts from, which
	// is not a change to make silently on upgrade. Best-effort — an
	// unresolvable blocker branch falls back to base_branch rather than
	// failing the dispatch.
	StackedPRs bool
}

// Config is the fully-parsed, defaulted, and resolved Itervox configuration.
type Config struct {
	// SchemaVersion is the WORKFLOW.md schema version declared by
	// itervox_schema_version. Missing versions parse as 0 and are rejected
	// by ValidateDispatch before daemon startup.
	SchemaVersion int
	// WorkflowPath is the path passed to Load, used for actionable validation
	// and migration errors.
	WorkflowPath string
	// WorkflowHash is the sha256 of the WORKFLOW.md bytes Load parsed into
	// this Config. cmd/itervox passes it to its config watcher as the
	// watcher's baseline (M1-close C2). Zero when not built by Load.
	// Read-only after startup.
	WorkflowHash [32]byte
	Tracker      TrackerConfig
	Polling      PollingConfig
	Workspace    WorkspaceConfig
	Agent        AgentConfig
	Hooks        HooksConfig
	Server       ServerConfig
	// Hub is the `hub` section (#228). Read-only after startup.
	Hub HubConfig
	// Knowledge is the `knowledge` section (the project brief). Read-only
	// after startup.
	Knowledge KnowledgeConfig
	// Related is the `related` section (docs/design/manager.md §3): the
	// related-work block of every run. Read-only after startup.
	Related      RelatedConfig
	Dependencies DependenciesConfig
	// Sessions configures the Sessions panel's discovery of agent sessions
	// started by hand (#178). Read-only after startup.
	Sessions SessionsConfig
	// Memory configures the managed memory block of each run (#202).
	// Read-only after startup.
	Memory MemoryConfig
	// Guardrails limits what agents Itervox starts may do with git, the
	// GitHub/GitLab CLIs and deploy commands (#204). Read-only after
	// startup.
	Guardrails GuardrailsConfig
	// PREvents is pr_events (#173): how the PR-event automation triggers
	// (pr_check_completed, pr_synchronized, pr_review_submitted,
	// pr_mergeable_changed) learn about GitHub activity. Read once at
	// startup.
	PREvents    PREventsConfig
	Automations []AutomationConfig
	// PRLanes is pr_lanes (#389): groups of automations that share a pull
	// request, with one run per PR at a time, coalesced events and round
	// caps. Validated against Automations at load. Load-time and read-only
	// after it (NOT in the cfgMu allowlist).
	PRLanes []PRLaneConfig
	// NeedsPerson is needs_person (#387): the kinds a run's needs-person
	// marker may name, and whom each is for. Load-time and read-only after
	// it (NOT in the cfgMu allowlist).
	NeedsPerson    NeedsPersonConfig
	PromptTemplate string
	// PromptFile is the file agent.prompt_file names (resolved), whose
	// content is PromptTemplate in place of WORKFLOW.md's body; empty when
	// unset. PromptFileHash is workflow.FileHash of the bytes read (the
	// config watcher's baseline); PromptFileShadowsBody: WORKFLOW.md has a
	// body too, which is then unused (itervox doctor says so). Load-time,
	// read-only after it (NOT in the cfgMu allowlist).
	PromptFile            string
	PromptFileHash        [32]byte
	PromptFileShadowsBody bool
	// FrontMatter reports the layered keys WORKFLOW.md's front matter still
	// sets: deprecated (they move to the settings files) and in conflict
	// with a settings file (#239). Set by Load; read-only after startup.
	FrontMatter FrontMatterReport
	// SettingsFiles are the user, project and local settings files Load
	// looked at, present or not, each with the hash of the bytes it read
	// (#245). cmd/itervox watches them alongside WORKFLOW.md with these
	// hashes as the baselines. Set by Load; read-only after startup.
	SettingsFiles []SettingsFile
	// PackEntries is the `packs` settings list (enabled packs), and
	// PacksLayer the settings layer that set it. Packs are the entries the
	// load resolved (installed, lock-verified, envelope checked). All three
	// are load-time and read-only after it (not in the cfgMu allowlist).
	PackEntries []PackEntry
	PacksLayer  string
	Packs       []ResolvedPack
}

// PREventsConfig is pr_events (#173).
type PREventsConfig struct {
	// WebhookSecret, when set, serves POST /api/v1/webhooks/pr-events for
	// signed GitHub check_run, status, pull_request and pull_request_review
	// deliveries ($VAR resolves from the environment). Checks and reviews
	// then arrive by webhook and the poll only reads each managed PR (head
	// SHA and mergeable_state, which GitHub sends no event for). Empty: the
	// poll also reads check runs, commit statuses and reviews.
	WebhookSecret string
}

// Load reads a WORKFLOW.md file, parses front matter, applies defaults, and resolves env vars.
// It does not validate required fields. Call ValidateDispatch before starting the agent
// dispatch loop (i.e. before calling Orchestrator.Run). Utility callers that only need
// cfg.Workspace.Root, cfg.Tracker.Kind, or similar non-critical fields may omit ValidateDispatch.
func Load(path string) (*Config, error) {
	return LoadWith(path, LoadOptions{})
}

// LoadOptions changes what LoadWith checks.
type LoadOptions struct {
	// OwnWorkspaces: the caller runs agents in workspaces of its own, never
	// under workspace.root (itervox run: the checkout, or its worktrees
	// under .itervox/run/), so the check of the daemon's workspace mode
	// (ValidateIsolationWorkspace) is not applied.
	OwnWorkspaces bool
}

// LoadWith is Load with options.
func LoadWith(path string, opts LoadOptions) (*Config, error) {
	wf, err := workflow.Load(path)
	if err != nil {
		return nil, err
	}
	// #129, #239: the user, project and local settings files sit over the
	// front matter; what the front matter still sets of the layered
	// sections is reported (deprecated, or in conflict with a file).
	layers, files, err := readSettingsLayerFiles(path)
	if err != nil {
		return nil, err
	}
	report := frontMatterReport(wf.Config, layers)
	packLayer := packsLayer(wf.Config, layers)
	if err := checkLocalOnlyAgentKeys(wf.Config, layers); err != nil {
		return nil, err
	}
	if err := checkProjectOnlyKeys(layers); err != nil {
		return nil, err
	}
	if len(layers) > 0 {
		wf.Config, _ = mergeLayers(wf.Config, layers)
	}
	// Reject removed fields loudly so operators see a clear migration error
	// instead of silently-changed behavior. (`agent_mode` + `enable_agent_teams`
	// were removed in favor of always-on profile prompt + subagent roster
	// injection — see CHANGELOG.)
	if intField(wf.Config, "itervox_schema_version", 0) == LatestWorkflowSchemaVersion {
		agent := nestedMap(wf.Config, "agent")
		if _, has := agent["agent_mode"]; has {
			return nil, fmt.Errorf("config: agent.agent_mode has been removed; delete this field from WORKFLOW.md (see CHANGELOG)")
		}
		if _, has := agent["enable_agent_teams"]; has {
			return nil, fmt.Errorf("config: agent.enable_agent_teams has been removed; delete this field from WORKFLOW.md (see CHANGELOG)")
		}
	}
	cfg, err := fromWorkflow(wf, path, packLayer)
	if err != nil {
		return nil, err
	}
	if !opts.OwnWorkspaces {
		// After fromWorkflow: pack profiles are among the profiles.
		if err := ValidateIsolationWorkspace(cfg); err != nil {
			return nil, err
		}
	}
	cfg.WorkflowHash = wf.ContentHash
	cfg.SettingsFiles = files
	cfg.FrontMatter = report
	return cfg, nil
}

// fromWorkflow builds a Config from a parsed Workflow, applying all defaults.
// packLayer is the settings layer that set the `packs` list (packsLayer).
func fromWorkflow(wf *workflow.Workflow, workflowPath, packLayer string) (*Config, error) {
	raw := wf.Config

	cfg := &Config{
		SchemaVersion:  intField(raw, "itervox_schema_version", 0),
		WorkflowPath:   workflowPath,
		PromptTemplate: wf.PromptTemplate,
	}
	if cfg.SchemaVersion > LatestWorkflowSchemaVersion {
		return nil, fmt.Errorf("unsupported itervox_schema_version %d: latest supported version is %d", cfg.SchemaVersion, LatestWorkflowSchemaVersion)
	}

	// Tracker
	tracker := nestedMap(raw, "tracker")
	// The connection keys (kind, endpoint, api_key, project_slug and the
	// state lists) are parsed by the helper tracker.sync shares (#118). The
	// Linear default endpoint applies only to kind linear, so GitHub users
	// who omit endpoint: get the GitHub client's own default.
	conn := parseTrackerConnection(tracker)
	cfg.Tracker.Kind = conn.Kind
	cfg.Tracker.Endpoint = conn.Endpoint
	cfg.Tracker.APIKey = conn.APIKey
	cfg.Tracker.ProjectSlug = conn.ProjectSlug
	cfg.Tracker.Assignee = conn.Assignee // #182
	cfg.Tracker.Team = conn.Team
	cfg.Tracker.Labels = conn.Labels
	// #198: tracker.filter. A malformed filter fails the load, so a typo
	// never silently widens what Itervox reads.
	filter, err := issuefilter.Parse(tracker["filter"], "tracker.filter")
	if err != nil {
		return nil, fmt.Errorf("config: %w", err)
	}
	cfg.Tracker.Filter = filter
	if filter != nil {
		noteSetting(tracker, "filter", tracker["filter"])
	}
	cfg.Tracker.ActiveStates = conn.ActiveStates
	cfg.Tracker.TerminalStates = conn.TerminalStates
	cfg.Tracker.WorkingState = strField(tracker, "working_state", "In Progress")
	cfg.Tracker.CompletionState = conn.CompletionState
	cfg.Tracker.BacklogStates = conn.BacklogStates
	cfg.Tracker.FailedState = strField(tracker, "failed_state", "")
	cfg.Tracker.Outbox = boolField(tracker, "outbox", true)
	// #115: intField, not positiveIntField — an explicit 0 (no batching) is
	// meaningful; only a negative value falls back to the default.
	cfg.Tracker.PushIntervalMs = intField(tracker, "push_interval_ms", DefaultTrackerPushIntervalMs)
	if cfg.Tracker.PushIntervalMs < 0 {
		cfg.Tracker.PushIntervalMs = DefaultTrackerPushIntervalMs
	}
	// tracker.github_project: project mode is on with a project number; the
	// keys are always read (their defaults are what the Settings page and
	// `itervox config show` list).
	gp := nestedMap(tracker, "github_project")
	project := GitHubProjectConfig{
		Owner:       strings.TrimSpace(strField(gp, "owner", "")),
		Number:      intField(gp, "number", 0),
		StatusField: strings.TrimSpace(strField(gp, "status_field", "Status")),
		Query:       strings.TrimSpace(strField(gp, "query", "")),
	}
	if project.StatusField == "" {
		project.StatusField = "Status"
	}
	if project.Number != 0 {
		cfg.Tracker.GitHubProject = &project
	}
	store := nestedMap(tracker, "store")
	cfg.Tracker.Store = TrackerStoreConfig{
		Enabled:            boolField(store, "enabled", true), // #132: on by default
		SyncIntervalMs:     positiveIntField(store, "sync_interval_ms", DefaultTrackerStoreSyncIntervalMs),
		FullSyncIntervalMs: positiveIntField(store, "full_sync_interval_ms", DefaultTrackerStoreFullSyncIntervalMs),
	}
	wh := nestedMap(tracker, "webhooks")
	cfg.Tracker.Webhooks = TrackerWebhooksConfig{
		Enabled:             boolField(wh, "enabled", false),
		Secret:              resolveSecret(strField(wh, "secret", "")),
		SafetyNetIntervalMs: positiveIntField(wh, "safety_net_interval_ms", DefaultTrackerWebhookSafetyNetMs),
	}
	if err := validateTrackerWebhooks(cfg.Tracker); err != nil {
		return nil, err
	}
	labelTransitions, err := parseLabelTransitions(tracker["label_transitions"]) // #368
	if err != nil {
		return nil, err
	}
	cfg.Tracker.LabelTransitions = labelTransitions
	if labelTransitions != nil {
		noteSetting(tracker, "label_transitions", tracker["label_transitions"])
	}
	cfg.Tracker.Sync = parseTrackerSync(tracker) // #118
	if err := validateTrackerSync(cfg.Tracker); err != nil {
		return nil, err
	}
	cfg.PREvents = PREventsConfig{
		WebhookSecret: resolveSecret(strField(nestedMap(raw, "pr_events"), "webhook_secret", "")),
	}
	if s := cfg.PREvents.WebhookSecret; s != "" && len(s) < MinWebhookSecretLength {
		return nil, fmt.Errorf("config: pr_events.webhook_secret is shorter than %d characters (generate one with: openssl rand -hex 32)", MinWebhookSecretLength)
	}
	cc := nestedMap(tracker, "comment_commands")
	cfg.Tracker.CommentCommands = CommentCommandsConfig{
		Enabled:             boolField(cc, "enabled", false),
		Allow:               strSliceField(cc, "allow", nil),
		AllowTokenUser:      boolField(cc, "allow_token_user", false),
		ReplyToUnauthorized: boolField(cc, "reply_to_unauthorized", false),
	}

	// Polling
	polling := nestedMap(raw, "polling")
	cfg.Polling.IntervalMs = intField(polling, "interval_ms", 30000)
	// intField, not positiveIntField: an explicit 0 is meaningful here (shed
	// nothing) and must survive, exactly like escalate_blocked_after_hours.
	cfg.Polling.RateLimitReservePercent = intField(polling, "rate_limit_reserve_percent", DefaultRateLimitReservePercent)
	// #155: the automation event poll's cadence. Not under automations:,
	// which is a list; a zero or negative value falls back to the default.
	cfg.Polling.AutomationIntervalMs = positiveIntField(polling, "automation_interval_ms", DefaultAutomationPollIntervalMs)

	// Workspace
	ws := nestedMap(raw, "workspace")
	defaultWSRoot := defaultWorkspaceRoot(WorkspaceProjectKey(workflowPath))
	cfg.Workspace.Root = resolvePathValue(strField(ws, "root", ""), defaultWSRoot)
	cfg.Workspace.AutoClearWorkspace = boolField(ws, "auto_clear", false)
	cfg.Workspace.Worktree = boolField(ws, "worktree", false)
	cfg.Workspace.CloneURL = strField(ws, "clone_url", "")
	cfg.Workspace.BaseBranch = strField(ws, "base_branch", "main")
	if err := parseWorkspaceSetup(ws, &cfg.Workspace); err != nil { // #250
		return nil, err
	}

	// Agent
	agent := nestedMap(raw, "agent")
	if pf := strings.TrimSpace(strField(agent, "prompt_file", "")); pf != "" {
		if err := cfg.loadPromptFile(workflowPath, pf); err != nil {
			return nil, err
		}
	}
	cfg.Agent.MaxConcurrentAgents = positiveIntField(agent, "max_concurrent_agents", 10)
	cfg.Agent.MaxAutomationQueueLength = positiveIntField(agent, "max_automation_queue_length", 100)
	cfg.Agent.MaxRetryBackoffMs = positiveIntField(agent, "max_retry_backoff_ms", 300000)
	cfg.Agent.MaxTurns = positiveIntField(agent, "max_turns", 20)
	cfg.Agent.HandoffBudgetBytes = positiveIntField(agent, "handoff_budget_bytes", DefaultHandoffBudgetBytes) // #369
	cfg.Agent.Command = strField(agent, "command", "claude")
	cfg.Agent.Backend = strField(agent, "backend", "")
	cfg.Agent.TurnTimeoutMs = intField(agent, "turn_timeout_ms", 3600000)
	cfg.Agent.ReadTimeoutMs = positiveIntField(agent, "read_timeout_ms", 30000)
	cfg.Agent.StallTimeoutMs = intField(agent, "stall_timeout_ms", 300000)
	if err := checkAgentTimeoutsMax(agent); err != nil {
		return nil, err
	}
	cfg.Agent.DependencyAuditRefreshIntervalMs = positiveIntField(agent, "dependency_audit_refresh_interval_ms", DefaultDependencyAuditRefreshIntervalMs)
	cfg.Agent.DependencyAuditRefreshTimeoutMs = positiveIntField(agent, "dependency_audit_refresh_timeout_ms", DefaultDependencyAuditRefreshTimeoutMs)
	cfg.Agent.DependencyAuditRefreshBatchSize = positiveIntField(agent, "dependency_audit_refresh_batch_size", DefaultDependencyAuditRefreshBatchSize)
	cfg.Agent.MaxConcurrentAgentsByState = normalizeStateLimits(mapField(agent, "max_concurrent_agents_by_state"))
	cfg.Agent.PauseDispatchWhenAnyInState = strSliceField(agent, "pause_dispatch_when_any_in_state", nil)
	cfg.Agent.MergeStrategy = strField(agent, "merge_strategy", "squash")
	cfg.Agent.MergeBlockLabels = strSliceField(agent, "merge_block_labels", []string{"needs-human", "migration", "auth", "feature-flag", "breaking"})
	cfg.Agent.AllowUncheckedMerge = boolField(agent, "allow_unchecked_merge", false)
	if raw, set := agent["merge_pr"]; set && raw != nil {
		switch raw.(type) {
		case map[string]any, map[any]any:
		default:
			return nil, fmt.Errorf("config: agent.merge_pr must be an object, got %v", raw)
		}
	}
	if cfg.Agent.MergePR, err = parseMergePRPolicy(nestedMap(agent, "merge_pr")); err != nil { // #398
		return nil, err
	}
	cfg.Agent.TransportErrorPatterns = strSliceField(agent, "transport_error_patterns", []string{"stream disconnected", "connection reset", "i/o timeout"})
	cfg.Agent.ProviderErrorPatterns = strSliceField(agent, "provider_error_patterns", slices.Clone(DefaultProviderErrorPatterns))
	cfg.Agent.NetworkErrorPatterns = strSliceField(agent, "network_error_patterns", slices.Clone(DefaultNetworkErrorPatterns))
	cfg.Agent.DiskErrorPatterns = strSliceField(agent, "disk_error_patterns", slices.Clone(DefaultDiskErrorPatterns))
	cfg.Agent.ForgeErrorPatterns = strSliceField(agent, "forge_error_patterns", slices.Clone(DefaultForgeErrorPatterns))
	sortMap := mapField(agent, "sort")
	cfg.Agent.PreferHighOutdegreeSort = boolField(sortMap, "prefer_high_outdegree", false)
	cfg.Agent.SSHHosts = strSliceField(agent, "ssh_hosts", nil)
	cfg.Agent.SSHHostDescriptions = stringMapField(agent, "ssh_host_descriptions", nil)
	// T-32: optional StrictHostKeyChecking config. Default "accept-new" (TOFU)
	// is enforced at the agent package level even if the field is omitted from
	// WORKFLOW.md, so this just lets users override the default.
	sshStrict, sshStrictErr := sshStrictHostCheckingField(agent)
	if sshStrictErr != nil {
		return nil, sshStrictErr
	}
	cfg.Agent.SSHStrictHostChecking = sshStrict
	cfg.Agent.SSHStrictHostByHost = stringMapField(agent, "ssh_strict_host_by_host", nil)
	cfg.Agent.DispatchStrategy = strField(agent, "dispatch_strategy", "round-robin")
	cfg.Agent.ReviewerPrompt = strField(agent, "reviewer_prompt", DefaultReviewerPrompt)
	cfg.Agent.ReviewerProfile = strField(agent, "reviewer_profile", "")
	cfg.Agent.PlannerProfile = strField(agent, "planner_profile", "")
	cfg.Agent.PlanRequiredLabels = cleanLabelList(strSliceField(agent, "plan_required_labels", nil))
	cfg.Agent.PlanAutoDraft = boolField(agent, "plan_auto_draft", true)
	cfg.Agent.NewTaskPlanFirst = boolField(agent, "new_task_plan_first", false)
	if cfg.Agent.PlanMaxQuestions, err = parsePlanMaxQuestions(agent); err != nil { // #411
		return nil, err
	}
	if cfg.Agent.PlanSplit, err = parsePlanSplitConfig(nestedMap(agent, "plan_split")); err != nil { // #388
		return nil, err
	}
	cfg.Agent.ReviewerProfiles = strSliceField(agent, "reviewer_profiles", nil)
	normalizeReviewerProfiles(&cfg.Agent)
	cfg.Agent.ReviewQuorum = strField(agent, "review_quorum", DefaultReviewQuorum)
	switch cfg.Agent.ReviewQuorum {
	case ReviewQuorumAnyBlock, ReviewQuorumMajority, ReviewQuorumUnanimous:
		// recognized
	default:
		slog.Warn("config: agent.review_quorum unrecognized, using default",
			"value", cfg.Agent.ReviewQuorum, "default", DefaultReviewQuorum)
		cfg.Agent.ReviewQuorum = DefaultReviewQuorum
	}
	cfg.Agent.DepsAnalyzerProfile = strField(agent, "deps_analyzer_profile", "")
	cfg.Agent.DepsAnalyzerTimeoutMs = positiveIntField(agent, "deps_analyzer_timeout_ms", DefaultDepsAnalyzerTimeoutMs)
	cfg.Agent.DepsAnalyzerChunkSize = positiveIntField(agent, "deps_analyzer_chunk_size", DefaultDepsAnalyzerChunkSize)
	cfg.Agent.AutoReview = boolField(agent, "auto_review", false)
	cfg.Agent.InlineInput = boolField(agent, "inline_input", false)
	cfg.Agent.LiveSteering = boolField(agent, "live_steering", false)
	parseVisibilityConfig(agent, ws, cfg)                                     // system visibility
	cfg.Agent.Playbooks = parsePlaybooksConfig(nestedMap(agent, "playbooks")) // #218
	cfg.Agent.MaxRetries = intField(agent, "max_retries", 5)
	budget := nestedMap(agent, "budget")
	cfg.Agent.Budget = BudgetConfig{
		Tokens:  max(0, intField(budget, "tokens", 0)),
		CostUSD: max(0, floatField(budget, "cost_usd", 0)),
	}
	// Gap E — per-issue switch cap defaults: 2 switches per 6h window.
	cfg.Agent.MaxSwitchesPerIssuePerWindow = intField(agent, "max_switches_per_issue_per_window", 2)
	// Gap §6.2 — operator-configurable TTL for auto-switched overrides.
	cfg.Agent.SwitchRevertHours = intField(agent, "switch_revert_hours", 0)
	// Gap §5.1 — operator-configurable rate-limit error-message patterns.
	cfg.Agent.RateLimitErrorPatterns = strSliceField(agent, "rate_limit_error_patterns", nil)
	// CORE-100 — replace (default) | extend; an unknown value fails the load.
	cfg.Agent.RateLimitErrorPatternsMode = strings.TrimSpace(strField(agent, "rate_limit_error_patterns_mode", RateLimitPatternsModeReplace))
	if err := ValidateRateLimitPatternsMode(cfg.Agent.RateLimitErrorPatternsMode); err != nil {
		return nil, err
	}
	cfg.Agent.SwitchWindowHours = intField(agent, "switch_window_hours", 6)
	// CORE-054 — agent.backend_fallback (validated in ValidateDispatch).
	backendFallback, err := parseBackendFallback(agent)
	if err != nil {
		return nil, err
	}
	cfg.Agent.BackendFallback = backendFallback
	cfg.Agent.BaseBranch = strField(agent, "base_branch", "")
	cfg.Agent.PRFooter = boolField(agent, "pr_footer", false)
	cfg.Agent.Isolation = strings.TrimSpace(strField(agent, "isolation", IsolationNone))
	if err := ValidateIsolationMode("agent.isolation", cfg.Agent.Isolation, false); err != nil {
		return nil, err
	}
	cfg.Agent.IsolationAllowDirectoryMode = boolField(agent, "isolation_allow_directory_mode", false)
	if cfg.Agent.Egress, err = egressModeField(agent, "agent.egress", EgressOff, false); err != nil {
		return nil, err
	}
	if cfg.Agent.EgressAllow, err = parseEgressAllow(agent, "agent.egress_allow"); err != nil {
		return nil, err
	}
	cfg.Agent.EgressDefaults = boolField(agent, "egress_defaults", true)
	cfg.Agent.Push = strings.TrimSpace(strField(agent, "push", PushAgent))
	if err := ValidatePushMode("agent.push", cfg.Agent.Push, false); err != nil {
		return nil, err
	}
	cfg.Agent.PermissionMode = strings.TrimSpace(strField(agent, "permission_mode", ""))
	if err := ValidatePermissionMode("agent.permission_mode", cfg.Agent.PermissionMode); err != nil {
		return nil, err
	}
	profiles, err := parseAgentProfiles(mapField(agent, "profiles"), cfg.SchemaVersion, workflowPath)
	if err != nil {
		return nil, err
	}
	for _, name := range slices.Sorted(maps.Keys(profiles)) {
		p := profiles[name]
		if err := ApplyProfileModelServer(name, &p, cfg.Agent.Command); err != nil {
			return nil, err
		}
		profiles[name] = p
	}
	if err := AssignModelServerPools(profiles); err != nil {
		return nil, err
	}
	cfg.Agent.Profiles = profiles
	// #258: process isolation is local only for now.
	if err := ValidateIsolationHosts(cfg.Agent); err != nil {
		return nil, err
	}
	if err := ValidateEgress(cfg.Agent); err != nil {
		return nil, err
	}
	cfg.Agent.AvailableModels = parseAvailableModels(mapField(agent, "available_models"))

	// Hooks
	hooks := nestedMap(raw, "hooks")
	cfg.Hooks.AfterCreate = strField(hooks, "after_create", "")
	cfg.Hooks.BeforeRun = strField(hooks, "before_run", "")
	cfg.Hooks.AfterRun = strField(hooks, "after_run", "")
	cfg.Hooks.BeforeRemove = strField(hooks, "before_remove", "")
	cfg.Hooks.AfterRunRequired = boolField(hooks, "after_run_required", false)
	hooksTimeout := intField(hooks, "timeout_ms", 0)
	if hooksTimeout <= 0 {
		hooksTimeout = 60000
	}
	cfg.Hooks.TimeoutMs = hooksTimeout

	// Server
	srv := nestedMap(raw, "server")
	cfg.Server.Host = strField(srv, "host", "127.0.0.1")
	if p, ok := srv["port"]; ok {
		if pInt, ok := toInt(p); ok && pInt >= 0 {
			cfg.Server.Port = &pInt
		}
	}
	yamlPortSet := cfg.Server.Port != nil
	// Absent (or unparseable) port → fixed default. Port stays a *int only so
	// an explicit `0` (OS picks a free port, for multi-daemon setups) remains
	// distinguishable in the YAML; after load it is always non-nil.
	if cfg.Server.Port == nil {
		defaultPort := DefaultServerPort
		cfg.Server.Port = &defaultPort
	}
	// CORE-058: ITERVOX_SERVER_HOST / ITERVOX_SERVER_PORT / PORT override the
	// YAML (see server_env.go for the precedence).
	_, yamlHostSet := srv["host"]
	if err := applyServerEnv(cfg, yamlHostSet, yamlPortSet, os.LookupEnv); err != nil {
		return nil, err
	}
	// Alias: server.allow_unauthenticated_lan is deprecated in favor of
	// server.allow_unauthenticated (#48 — the flag is no longer LAN-scoped,
	// it opts out of auth entirely regardless of bind address). The new key
	// wins if both are present in the same WORKFLOW.md.
	_, newAllowUnauthKeySet := srv["allow_unauthenticated"]
	_, oldAllowUnauthKeySet := srv["allow_unauthenticated_lan"]
	switch {
	case newAllowUnauthKeySet:
		cfg.Server.AllowUnauthenticatedLAN = boolField(srv, "allow_unauthenticated", false)
		if oldAllowUnauthKeySet {
			slog.Warn("config: both server.allow_unauthenticated and deprecated server.allow_unauthenticated_lan are set; using server.allow_unauthenticated")
		}
	case oldAllowUnauthKeySet:
		slog.Warn("config: server.allow_unauthenticated_lan is deprecated, use server.allow_unauthenticated instead")
		cfg.Server.AllowUnauthenticatedLAN = boolField(srv, "allow_unauthenticated_lan", false)
	default:
		cfg.Server.AllowUnauthenticatedLAN = false
	}
	allowedHosts, err := normalizeAllowedHosts(strSliceField(srv, "allowed_hosts", nil))
	if err != nil {
		return nil, err
	}
	cfg.Server.AllowedHosts = allowedHosts
	if cfg.Server.AllowedOrigins, err = normalizeAllowedOrigins(strSliceField(srv, "allowed_origins", nil)); err != nil {
		return nil, err
	}
	cfg.Server.Metrics.Enabled = boolField(nestedMap(srv, "metrics"), "enabled", false)
	if v, ok := srv["allowed_hosts"]; ok && v != nil {
		if _, isList := v.([]any); !isList {
			slog.Warn("config: server.allowed_hosts must be a list of host names; ignoring", "value", v)
		}
	}

	// Hub (#228)
	if cfg.Hub, err = parseHubConfig(nestedMap(raw, "hub")); err != nil {
		return nil, err
	}

	// Knowledge (the project brief)
	cfg.Knowledge = parseKnowledgeConfig(nestedMap(raw, "knowledge"))

	// Related work (docs/design/manager.md §3)
	cfg.Related = parseRelatedConfig(nestedMap(raw, "related"))

	// Needs-person kinds (#387)
	if cfg.NeedsPerson, err = parseNeedsPersonConfig(nestedMap(raw, "needs_person")); err != nil {
		return nil, err
	}

	// Sessions (#178)
	cfg.Sessions = parseSessionsConfig(nestedMap(raw, "sessions"))

	// Memory (#202)
	cfg.Memory = parseMemoryConfig(nestedMap(raw, "memory"))

	// Guardrails (#204)
	cfg.Guardrails = parseGuardrailsConfig(nestedMap(raw, "guardrails"))
	if humanLaneUnset(nestedMapValue(raw, "guardrails")) {
		cfg.Guardrails.Lanes.Human = DefaultHumanLaneFor(workflowPath, cfg.PromptFile)
	}
	if err := ValidatePushDaemon(cfg); err != nil {
		return nil, err
	}

	// Dependencies
	deps := nestedMap(raw, "dependencies")
	cfg.Dependencies.InferredGating = boolField(deps, "inferred_gating", true)
	confidenceThreshold := floatField(deps, "confidence_threshold", DefaultDependenciesConfidenceThreshold)
	if confidenceThreshold < 0 || confidenceThreshold > 1 {
		slog.Warn("config: dependencies.confidence_threshold out of range [0,1], using default",
			"value", confidenceThreshold, "default", DefaultDependenciesConfidenceThreshold)
		confidenceThreshold = DefaultDependenciesConfidenceThreshold
	}
	cfg.Dependencies.ConfidenceThreshold = confidenceThreshold
	cfg.Dependencies.StalenessHours = positiveIntField(deps, "staleness_hours", DefaultDependenciesStalenessHours)

	_, orderingExplicit := deps["ordering"]
	cfg.Dependencies.Ordering = strField(deps, "ordering", DefaultDependenciesOrdering)
	switch cfg.Dependencies.Ordering {
	case DependenciesOrderingCriticalPath, DependenciesOrderingCriticalPathStrict, DependenciesOrderingSimple:
		// recognized
	default:
		slog.Warn("config: dependencies.ordering unrecognized, using default",
			"value", cfg.Dependencies.Ordering, "default", DefaultDependenciesOrdering)
		cfg.Dependencies.Ordering = DefaultDependenciesOrdering
	}

	// escalate_blocked_after_hours: absent -> default (48); explicit 0 is a
	// meaningful "disabled" value and must be preserved; negative -> default
	// with a warning. Deliberately NOT positiveIntField, which would treat
	// an explicit 0 the same as absent and destroy the "disabled" signal —
	// the exact footgun documented for timeout fields in CLAUDE.md.
	if _, ok := deps["escalate_blocked_after_hours"]; ok {
		escalateHours := intField(deps, "escalate_blocked_after_hours", DefaultDependenciesEscalateHours)
		if escalateHours < 0 {
			slog.Warn("config: dependencies.escalate_blocked_after_hours negative, using default",
				"value", escalateHours, "default", DefaultDependenciesEscalateHours)
			escalateHours = DefaultDependenciesEscalateHours
		}
		cfg.Dependencies.EscalateBlockedAfterHours = escalateHours
	} else {
		cfg.Dependencies.EscalateBlockedAfterHours = DefaultDependenciesEscalateHours
	}

	// analysis_mode: "auto" (default) | "manual". The pre-v0.2.2 bool
	// auto_analyze is a deprecated alias: false -> manual, true -> auto.
	// analysis_mode wins when both are present (same precedence rule as
	// server.allow_unauthenticated over its deprecated alias).
	_, modeKeySet := deps["analysis_mode"]
	_, legacyKeySet := deps["auto_analyze"]
	switch {
	case modeKeySet:
		mode := strings.TrimSpace(strField(deps, "analysis_mode", DepsAnalysisModeAuto))
		if err := ValidateDepsAnalysisMode(mode); err != nil {
			slog.Warn("config: invalid dependencies.analysis_mode, using auto", "value", mode, "error", err)
			mode = DepsAnalysisModeAuto
		}
		cfg.Dependencies.AnalysisMode = mode
		if legacyKeySet {
			slog.Warn("config: both dependencies.analysis_mode and deprecated dependencies.auto_analyze are set; using dependencies.analysis_mode")
		}
	case legacyKeySet:
		slog.Warn("config: dependencies.auto_analyze is deprecated, use dependencies.analysis_mode: auto|manual instead")
		if boolField(deps, "auto_analyze", true) {
			cfg.Dependencies.AnalysisMode = DepsAnalysisModeAuto
		} else {
			cfg.Dependencies.AnalysisMode = DepsAnalysisModeManual
		}
	default:
		cfg.Dependencies.AnalysisMode = DepsAnalysisModeAuto
	}
	cfg.Dependencies.StackedPRs = boolField(deps, "stacked_prs", false)
	// auto_analyze_min_interval_minutes and auto_analyze_debounce_minutes:
	// both parsed via positiveIntField (<=0 -> default). No meaningful zero
	// here — analyzer must not run every tick, and debounce must delay.
	cfg.Dependencies.AutoAnalyzeMinIntervalMinutes = positiveIntField(deps, "auto_analyze_min_interval_minutes", DefaultDependenciesAutoAnalyzeMinIntervalMinutes)
	cfg.Dependencies.AutoAnalyzeDebounceMinutes = positiveIntField(deps, "auto_analyze_debounce_minutes", DefaultDependenciesAutoAnalyzeDebounceMinutes)

	// Alias: agent.sort.prefer_high_outdegree is deprecated in favor of
	// dependencies.ordering. If set, log a one-time deprecation warning. If
	// dependencies.ordering was absent from the YAML, the alias leaves the
	// default critical_path in place (net effect: same behavior, better
	// tiebreaking). If dependencies.ordering was explicitly present
	// (including explicit "simple"), it wins outright.
	if cfg.Agent.PreferHighOutdegreeSort {
		slog.Warn("config: agent.sort.prefer_high_outdegree is deprecated, use dependencies.ordering: critical_path instead")
		if !orderingExplicit {
			cfg.Dependencies.Ordering = DependenciesOrderingCriticalPath
		}
	}

	cfg.Automations = parseAutomations(raw["automations"])
	if len(cfg.Automations) == 0 {
		legacy := legacySchedulesToAutomations(parseSchedules(raw["schedules"]))
		if len(legacy) > 0 {
			slog.Warn("config: schedules: is deprecated; migrate to automations:", "count", len(legacy))
		}
		cfg.Automations = legacy
	}
	// #389: a malformed lane, or one naming an automation that is not
	// defined or is in another lane, fails the load.
	lanes, err := parsePRLanes(raw["pr_lanes"])
	if err != nil {
		return nil, err
	}
	if err := ValidatePRLanes(lanes, cfg.Automations); err != nil {
		return nil, err
	}
	cfg.PRLanes = lanes

	// Packs: parsed after everything else, since the resolver adds pack
	// profiles next to the project's and checks the envelope against the
	// project's agent and guardrails settings.
	entries, err := parsePackEntries(raw["packs"], packLayer)
	if err != nil {
		return nil, err
	}
	cfg.PackEntries, cfg.PacksLayer = entries, packLayer
	if err := resolvePacks(cfg); err != nil {
		return nil, err
	}
	if len(cfg.Packs) > 0 {
		// The pack profiles joined after the profile checks above ran:
		// run the ones that look across profiles again.
		if err := ValidateIsolationHosts(cfg.Agent); err != nil {
			return nil, err
		}
		// A pack profile with egress: allowlist needs isolation: process,
		// like any other: never a run whose allowlist nothing enforces.
		if err := ValidateEgress(cfg.Agent); err != nil {
			return nil, err
		}
		if err := ValidatePushDaemon(cfg); err != nil {
			return nil, err
		}
	}

	return cfg, nil
}

// resolveSecret resolves $VAR_NAME references for secret fields.
// Returns the resolved value, or empty string if unresolvable.
func resolveSecret(value string) string {
	if m := envVarRe.FindStringSubmatch(value); m != nil {
		return os.Getenv(m[1])
	}
	return value
}

// resolvePathValue resolves $VAR and ~ for path fields.
func resolvePathValue(value, defaultVal string) string {
	if value == "" {
		return defaultVal
	}
	// $VAR resolution
	if m := envVarRe.FindStringSubmatch(value); m != nil {
		resolved := os.Getenv(m[1])
		if resolved == "" {
			return defaultVal
		}
		return expandTilde(resolved)
	}
	expanded := expandTilde(value)
	if expanded == "" {
		return defaultVal
	}
	return expanded
}

// defaultWorkspaceRoot returns a per-PROJECT workspace root under
// ~/.itervox/workspaces, falling back to os.TempDir() if the home directory
// cannot be determined.
//
// The per-project namespace is not cosmetic. A workspace directory is keyed by
// issue IDENTIFIER alone (workspace.WorkspacePath), and identifiers are only
// unique within one tracker project:
//
//   - GitHub identifiers are the repo-local issue number — "#1", "#2". EVERY
//     GitHub repo has a #1, so a shared root put two repos' agents in the same
//     directory, each checking out different code over the other, and let one
//     project's workspace.auto_clear delete another project's live worktree
//     mid-run.
//   - Linear identifiers are team-scoped ("ENG-1"), so two workspaces sharing
//     a team prefix collide the same way.
//
// projectKey is derived from the workflow path, which is the only identity
// available this early — tracker config is still being parsed. An operator who
// sets workspace.root explicitly is untouched.
func defaultWorkspaceRoot(projectKey string) string {
	base := filepath.Join(os.TempDir(), "itervox_workspaces")
	if home, err := os.UserHomeDir(); err == nil {
		base = filepath.Join(home, ".itervox", "workspaces")
	}
	if projectKey == "" {
		return base
	}
	return filepath.Join(base, projectKey)
}

// CanonicalWorkflowPath returns an absolute, symlink-resolved form of
// workflowPath, so every per-project namespace derived from it agrees no
// matter which spelling the operator used.
//
// Two spellings of ONE checkout are routine: a symlinked working copy, or
// simply `/tmp/x` on macOS where /tmp is a symlink to /private/tmp. Hashing
// the unresolved path gave each spelling its own namespace — and those
// namespaces hold automation_queue.json (the dependency audit), history.json,
// paused.json, input_required.json, and a whole workspace/worktree set. A
// daemon restarted under the other spelling silently abandoned the previous
// run's queue, audit and worktrees. That is the same collision class the
// namespacing was added to prevent, merely keyed wrong.
//
// EvalSymlinks fails on a path that does not exist yet, which is normal before
// `itervox init`, so it degrades to the unresolved absolute form rather than
// erroring.
func CanonicalWorkflowPath(workflowPath string) string {
	abs, err := filepath.Abs(workflowPath)
	if err != nil {
		abs = workflowPath
	}
	if resolved, resolveErr := filepath.EvalSymlinks(filepath.Dir(abs)); resolveErr == nil {
		return filepath.Join(resolved, filepath.Base(abs))
	}
	return abs
}

// WorkspaceProjectKey derives a stable, filesystem-safe namespace for a
// project from its WORKFLOW.md path. Exported so cmd/itervox can reuse the
// same derivation for other per-project state.
func WorkspaceProjectKey(workflowPath string) string {
	if workflowPath == "" {
		return ""
	}
	abs := CanonicalWorkflowPath(workflowPath)
	sum := sha256.Sum256([]byte(abs))
	label := filepath.Base(filepath.Dir(abs))
	safe := strings.NewReplacer("/", "_", `\`, "_", ":", "_", " ", "_", ".", "_").Replace(label)
	if safe == "" || safe == "_" {
		safe = "project"
	}
	return safe + "-" + hex.EncodeToString(sum[:4])
}

func expandTilde(path string) string {
	if path == "~" || strings.HasPrefix(path, "~/") {
		home, err := os.UserHomeDir()
		if err != nil {
			slog.Warn("config: cannot expand ~, using path as-is", "path", path, "error", err)
			return path // return unexpanded path rather than silently returning ""
		}
		if path == "~" {
			return home
		}
		return filepath.Join(home, path[2:])
	}
	return path
}

// normalizeStateLimits lowercases state keys and drops invalid (non-positive) entries.
func normalizeStateLimits(raw map[string]any) map[string]int {
	result := make(map[string]int)
	for k, v := range raw {
		normalized := strings.ToLower(k)
		if normalized == "" {
			continue
		}
		if n, ok := toInt(v); ok && n > 0 {
			result[normalized] = n
		}
	}
	return result
}

// parseAgentProfiles parses the agent.profiles map from YAML into a
// map[string]AgentProfile. Unknown or invalid legacy entries are silently skipped.
func parseAgentProfiles(raw map[string]any, schemaVersion int, workflowPath string) (map[string]AgentProfile, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	profiles := make(map[string]AgentProfile, len(raw))
	for name, v := range raw {
		m := nestedMap(map[string]any{name: v}, name)
		if schemaVersion == LatestWorkflowSchemaVersion {
			if _, hasPrompt := m["prompt"]; hasPrompt {
				return nil, fmt.Errorf("%s", LegacyInlineProfilePromptMessage(workflowPath))
			}
			soulFile := strField(m, "soul_file", "")
			instructionsFile := strField(m, "instructions_file", "")
			builtin := profiles_Lookup(name)
			var soul, instructions string
			if soulFile == "" && instructionsFile == "" && builtin != nil {
				soul = builtin.Soul
				instructions = builtin.Instructions
				soulFile = builtin.SoulFilePath
				instructionsFile = builtin.InstructionsPath
			} else {
				if soulFile == "" || instructionsFile == "" {
					return nil, fmt.Errorf("config: agent.profiles.%s requires soul_file and instructions_file in schema %d", name, LatestWorkflowSchemaVersion)
				}
				readSoul, err := readProfileTemplateFile(workflowPath, soulFile)
				if err != nil {
					if builtin != nil && os.IsNotExist(errors.Unwrap(err)) {
						soul = builtin.Soul
					} else {
						return nil, fmt.Errorf("config: agent.profiles.%s.soul_file: %w", name, err)
					}
				} else {
					soul = readSoul
				}
				readInstructions, err := readProfileTemplateFile(workflowPath, instructionsFile)
				if err != nil {
					if builtin != nil && os.IsNotExist(errors.Unwrap(err)) {
						instructions = builtin.Instructions
					} else {
						return nil, fmt.Errorf("config: agent.profiles.%s.instructions_file: %w", name, err)
					}
				} else {
					instructions = readInstructions
				}
			}
			cmd := strField(m, "command", "")
			if cmd == "" && builtin != nil {
				cmd = builtin.DefaultCommand
			}
			if cmd == "" {
				return nil, fmt.Errorf("config: agent.profiles.%s.command is required in schema %d", name, LatestWorkflowSchemaVersion)
			}
			backend := strField(m, "backend", "")
			if backend == "" && builtin != nil {
				backend = builtin.DefaultBackend
			}
			allowed := NormalizeAllowedActions(strSliceField(m, "allowed_actions", nil))
			if len(allowed) == 0 && builtin != nil {
				allowed = NormalizeAllowedActions(builtin.DefaultActions)
			}
			requireEvidence, err := evidenceChecksField(m, name)
			if err != nil {
				return nil, err
			}
			verify, err := verifyChecksField(m, name)
			if err != nil {
				return nil, err
			}
			iso, err := profileIsolationFields(m, name)
			if err != nil {
				return nil, err
			}
			pool, err := profilePoolField(m, name)
			if err != nil {
				return nil, err
			}
			push, err := profilePushField(m, name)
			if err != nil {
				return nil, err
			}
			eg, err := profileEgressFields(m, name)
			if err != nil {
				return nil, err
			}
			modelServer, serverName, timeouts, err := profileModelServerFields(m, name)
			if err != nil {
				return nil, err
			}
			profiles[name] = AgentProfile{
				ModelServer:         modelServer,
				ModelServerName:     serverName,
				ReadTimeoutMs:       timeouts.ReadMs,
				TurnTimeoutMs:       timeouts.TurnMs,
				StallTimeoutMs:      timeouts.StallMs,
				Command:             cmd,
				SoulFile:            soulFile,
				InstructionsFile:    instructionsFile,
				Soul:                soul,
				Instructions:        instructions,
				Backend:             backend,
				Pool:                pool,
				Enabled:             boolPtr(boolField(m, "enabled", true)),
				AllowedActions:      allowed,
				CreateIssueState:    strField(m, "create_issue_state", ""),
				CreateIssueLabels:   NormalizeCreateIssueLabels(strSliceField(m, "create_issue_labels", nil)),
				PermissionMode:      strField(m, "permission_mode", ""),
				RequireEvidence:     requireEvidence,
				Verify:              verify,
				Isolation:           iso.Isolation,
				IsolationExtraWrite: iso.IsolationExtraWrite,
				IsolationExtraDeny:  iso.IsolationExtraDeny,
				Egress:              eg.Egress,
				EgressAllow:         eg.EgressAllow,
				EgressDefaults:      eg.EgressDefaults,
				Push:                push,
			}
			continue
		}
		cmd := strField(m, "command", "")
		if cmd == "" {
			continue
		}
		requireEvidence, err := evidenceChecksField(m, name)
		if err != nil {
			return nil, err
		}
		verify, err := verifyChecksField(m, name)
		if err != nil {
			return nil, err
		}
		iso, err := profileIsolationFields(m, name)
		if err != nil {
			return nil, err
		}
		pool, err := profilePoolField(m, name)
		if err != nil {
			return nil, err
		}
		push, err := profilePushField(m, name)
		if err != nil {
			return nil, err
		}
		eg, err := profileEgressFields(m, name)
		if err != nil {
			return nil, err
		}
		modelServer, serverName, timeouts, err := profileModelServerFields(m, name)
		if err != nil {
			return nil, err
		}
		profiles[name] = AgentProfile{
			ModelServer:         modelServer,
			ModelServerName:     serverName,
			ReadTimeoutMs:       timeouts.ReadMs,
			TurnTimeoutMs:       timeouts.TurnMs,
			StallTimeoutMs:      timeouts.StallMs,
			Command:             cmd,
			Prompt:              strField(m, "prompt", ""),
			Backend:             strField(m, "backend", ""),
			Pool:                pool,
			Enabled:             boolPtr(boolField(m, "enabled", true)),
			AllowedActions:      NormalizeAllowedActions(strSliceField(m, "allowed_actions", nil)),
			CreateIssueState:    strField(m, "create_issue_state", ""),
			CreateIssueLabels:   NormalizeCreateIssueLabels(strSliceField(m, "create_issue_labels", nil)),
			PermissionMode:      strField(m, "permission_mode", ""),
			RequireEvidence:     requireEvidence,
			Verify:              verify,
			Isolation:           iso.Isolation,
			IsolationExtraWrite: iso.IsolationExtraWrite,
			IsolationExtraDeny:  iso.IsolationExtraDeny,
			Egress:              eg.Egress,
			EgressAllow:         eg.EgressAllow,
			EgressDefaults:      eg.EgressDefaults,
			Push:                push,
		}
	}
	if len(profiles) == 0 {
		return nil, nil
	}
	return profiles, nil
}

func readProfileTemplateFile(workflowPath, configuredPath string) (string, error) {
	resolved := resolveWorkflowRelativeFile(workflowPath, configuredPath)
	data, err := os.ReadFile(resolved)
	if err != nil {
		return "", fmt.Errorf("read %s: %w", resolved, err)
	}
	return strings.TrimSpace(string(data)), nil
}

func resolveWorkflowRelativeFile(workflowPath, configuredPath string) string {
	if filepath.IsAbs(configuredPath) {
		return filepath.Clean(configuredPath)
	}
	base := "."
	if workflowPath != "" {
		base = filepath.Dir(workflowPath)
	}
	return filepath.Clean(filepath.Join(base, configuredPath))
}

func boolPtr(v bool) *bool {
	return &v
}

func ProfileEnabled(profile AgentProfile) bool {
	return profile.Enabled == nil || *profile.Enabled
}

// parseAvailableModels parses the agent.available_models YAML field.
// Expected format:
//
//	available_models:
//	  claude:
//	    - { id: "claude-sonnet-4-6", label: "Sonnet 4.6" }
//	  codex:
//	    - { id: "gpt-5.2-codex", label: "GPT-5.2 Codex" }
func parseAvailableModels(raw map[string]any) map[string][]ModelOption {
	if len(raw) == 0 {
		return nil
	}
	result := make(map[string][]ModelOption, len(raw))
	for backend, v := range raw {
		items, ok := v.([]any)
		if !ok {
			continue
		}
		models := make([]ModelOption, 0, len(items))
		for _, item := range items {
			m, ok := item.(map[string]any)
			if !ok {
				continue
			}
			id, _ := m["id"].(string)
			label, _ := m["label"].(string)
			if id == "" {
				continue
			}
			if label == "" {
				label = id
			}
			models = append(models, ModelOption{ID: id, Label: label})
		}
		if len(models) > 0 {
			result[backend] = models
		}
	}
	if len(result) == 0 {
		return nil
	}
	return result
}

// validateTrackerWebhooks refuses webhooks that could not work or would
// accept unsigned deliveries.
func validateTrackerWebhooks(t TrackerConfig) error {
	if !t.Webhooks.Enabled {
		return nil
	}
	switch {
	case t.Kind != "linear" && t.Kind != "github":
		return fmt.Errorf("config: tracker.webhooks is for linear and github trackers, not %q", t.Kind)
	case !t.Store.Enabled:
		return errors.New("config: tracker.webhooks needs tracker.store.enabled: true (webhooks refresh the store)")
	case t.Webhooks.Secret == "":
		return errors.New("config: tracker.webhooks.secret is empty (set it, e.g. secret: $ITERVOX_WEBHOOK_SECRET, and use the same value in the tracker's webhook settings)")
	case len(t.Webhooks.Secret) < MinWebhookSecretLength:
		return fmt.Errorf("config: tracker.webhooks.secret is shorter than %d characters (generate one with: openssl rand -hex 32)", MinWebhookSecretLength)
	}
	return nil
}

// MinWebhookSecretLength is the shortest tracker.webhooks.secret accepted: a
// guessable secret would let anyone trigger refreshes, and log redaction
// skips very short values.
const MinWebhookSecretLength = 16

// --- helpers ---

func nestedMap(m map[string]any, key string) map[string]any {
	child := nestedMapValue(m, key)
	noteSection(m, key, child)
	return child
}

func nestedMapValue(m map[string]any, key string) map[string]any {
	if m == nil {
		return map[string]any{}
	}
	v, ok := m[key]
	if !ok {
		return map[string]any{}
	}
	switch cast := v.(type) {
	case map[string]any:
		return cast
	case map[any]any:
		out := make(map[string]any, len(cast))
		for k, val := range cast {
			out[fmt.Sprintf("%v", k)] = val
		}
		return out
	}
	return map[string]any{}
}

func mapField(m map[string]any, key string) map[string]any {
	child := nestedMap(m, key)
	noteSetting(m, key, child)
	return child
}

func stringMapField(m map[string]any, key string, defaultVal map[string]string) map[string]string {
	v := stringMapFieldValue(m, key, defaultVal)
	noteSetting(m, key, v)
	return v
}

func stringMapFieldValue(m map[string]any, key string, defaultVal map[string]string) map[string]string {
	if m == nil {
		return defaultVal
	}
	raw := mapField(m, key)
	if len(raw) == 0 {
		return defaultVal
	}
	out := make(map[string]string, len(raw))
	for mapKey, value := range raw {
		if value == nil {
			continue
		}
		switch typed := value.(type) {
		case string:
			out[mapKey] = typed
		default:
			out[mapKey] = fmt.Sprintf("%v", typed)
		}
	}
	return out
}

func strField(m map[string]any, key, defaultVal string) string {
	v := strFieldValue(m, key, defaultVal)
	noteSetting(m, key, v)
	return v
}

func strFieldValue(m map[string]any, key, defaultVal string) string {
	if m == nil {
		return defaultVal
	}
	v, ok := m[key]
	if !ok || v == nil {
		return defaultVal
	}
	s, ok := v.(string)
	if !ok || s == "" {
		return defaultVal
	}
	return s
}

func intField(m map[string]any, key string, defaultVal int) int {
	v := intFieldValue(m, key, defaultVal)
	noteSetting(m, key, v)
	return v
}

func intFieldValue(m map[string]any, key string, defaultVal int) int {
	if m == nil {
		return defaultVal
	}
	v, ok := m[key]
	if !ok || v == nil {
		return defaultVal
	}
	n, ok := toInt(v)
	if !ok {
		return defaultVal
	}
	return n
}

func floatField(m map[string]any, key string, defaultVal float64) float64 {
	v := floatFieldValue(m, key, defaultVal)
	noteSetting(m, key, v)
	return v
}

func floatFieldValue(m map[string]any, key string, defaultVal float64) float64 {
	if m == nil {
		return defaultVal
	}
	v, ok := m[key]
	if !ok || v == nil {
		return defaultVal
	}
	f, ok := toFloat(v)
	if !ok {
		return defaultVal
	}
	return f
}

func boolField(m map[string]any, key string, defaultVal bool) bool {
	v := boolFieldValue(m, key, defaultVal)
	noteSetting(m, key, v)
	return v
}

func boolFieldValue(m map[string]any, key string, defaultVal bool) bool {
	if m == nil {
		return defaultVal
	}
	v, ok := m[key]
	if !ok || v == nil {
		return defaultVal
	}
	b, ok := v.(bool)
	if !ok {
		return defaultVal
	}
	return b
}

func positiveIntField(m map[string]any, key string, defaultVal int) int {
	v := positiveIntFieldValue(m, key, defaultVal)
	noteSetting(m, key, v)
	return v
}

func positiveIntFieldValue(m map[string]any, key string, defaultVal int) int {
	n := intFieldValue(m, key, 0)
	if n <= 0 {
		return defaultVal
	}
	return n
}

func strSliceField(m map[string]any, key string, defaultVal []string) []string {
	v := strSliceFieldValue(m, key, defaultVal)
	noteSetting(m, key, v)
	return v
}

func strSliceFieldValue(m map[string]any, key string, defaultVal []string) []string {
	if m == nil {
		return defaultVal
	}
	v, ok := m[key]
	if !ok || v == nil {
		return defaultVal
	}
	raw, ok := v.([]any)
	if !ok {
		return defaultVal
	}
	result := make([]string, 0, len(raw))
	for _, item := range raw {
		if s, ok := item.(string); ok {
			result = append(result, s)
		}
	}
	if len(result) == 0 {
		return defaultVal
	}
	return result
}

func toInt(v any) (int, bool) {
	switch n := v.(type) {
	case int:
		return n, true
	case int64:
		return int(n), true
	case float64:
		return int(n), true
	}
	return 0, false
}

// toFloat coerces a YAML-decoded numeric value to float64. YAML numbers
// arrive as int or float64 in a map[string]any, depending on whether the
// literal contained a decimal point — yaml.v3 never produces a float32, so
// there is no float32 case here (#50: it was dead defensive code, removed as
// pure churn).
func toFloat(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, true
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	}
	return 0, false
}

// normalizeReviewerProfiles makes a reviewer_profiles-only configuration
// usable. Every listed reviewer runs (sequentially, see
// orchestrator.ReviewerProfileChain); this only keeps the singular field in
// step with the list:
//
//   - ValidateReviewerAutoReview checks the SINGULAR reviewer_profile, so
//     `auto_review: true` with only reviewer_profiles set would hard-fail at
//     startup.
//   - Several dispatch decisions read cfg.Agent.ReviewerProfile directly, so
//     without a value there no review would ever start.
//
// Promoting the first entry into reviewer_profile when it is unset satisfies
// both. It does not change which reviewers run: the chain is built from the
// full list.
func normalizeReviewerProfiles(agent *AgentConfig) {
	trimmed := make([]string, 0, len(agent.ReviewerProfiles))
	for _, p := range agent.ReviewerProfiles {
		if p = strings.TrimSpace(p); p != "" {
			trimmed = append(trimmed, p)
		}
	}
	agent.ReviewerProfiles = trimmed
	if len(trimmed) == 0 {
		return
	}
	if agent.ReviewerProfile == "" {
		agent.ReviewerProfile = trimmed[0]
		slog.Info("config: agent.reviewer_profile was unset; using the first agent.reviewer_profiles entry as the primary reviewer",
			"reviewer_profile", trimmed[0], "reviewer_profiles", trimmed)
	}
}

// cleanLabelList trims labels and drops blanks and case-insensitive
// duplicates, keeping order. Nil when none remain.
func cleanLabelList(in []string) []string {
	var out []string
	for _, l := range in {
		l = strings.TrimSpace(l)
		if l == "" || slices.ContainsFunc(out, func(o string) bool { return strings.EqualFold(o, l) }) {
			continue
		}
		out = append(out, l)
	}
	return out
}
