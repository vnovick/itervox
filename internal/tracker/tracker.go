package tracker

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/vnovick/itervox/internal/domain"
)

// RateLimitSnapshot holds the most recently observed API rate-limit counters.
// ComplexityLimit and ComplexityRemaining are only populated by the Linear
// adapter; GitHub uses only RequestsLimit/RequestsRemaining/Reset.
type RateLimitSnapshot struct {
	RequestsLimit       int
	RequestsRemaining   int
	Reset               *time.Time
	ComplexityLimit     int
	ComplexityRemaining int
}

// RateLimiter is an optional interface implemented by tracker adapters that
// expose API rate-limit counters. Callers should type-assert Tracker to
// RateLimiter rather than asserting the concrete adapter type (linear.Client
// or github.Client) directly, so new adapters can participate without
// requiring changes to the call site.
type RateLimiter interface {
	RateLimitSnapshot() *RateLimitSnapshot
}

// DetailBatcher is an optional interface implemented by tracker adapters that
// can fetch FULL issue detail — including comments — for many issues in one
// request. Callers should type-assert Tracker to DetailBatcher rather than
// asserting the concrete adapter type, so new adapters can participate without
// requiring changes to the call site, and must fall back to per-issue
// FetchIssueDetail when the assertion fails.
//
// This is separate from the mandatory FetchIssueStatesByIDs because the two
// answer different questions. FetchIssueStatesByIDs returns identity, state and
// blockers — enough for the dependency audit, which reads exactly those. The
// paths that dominated issue #42's request budget read Comments, which that
// query deliberately omits, so they could not batch at all until this existed.
//
// Contract for implementers: an ID absent from the result is NOT proof of
// deletion. It means only "not in this response". Callers that retire state on
// absence must confirm with a single-issue fetch first.
type DetailBatcher interface {
	FetchIssueDetailsByIDs(ctx context.Context, issueIDs []string) ([]domain.Issue, error)
}

// ScopedFetcher is an optional interface implemented by remote adapters that
// can read issues by ID and say which of them the tracker's scope (the
// project filter, the repository) covers, without a list request (#131).
// The result holds the in-scope issues that exist; an ID absent from it is
// out of scope, deleted, or trashed.
type ScopedFetcher interface {
	FetchIssuesInScope(ctx context.Context, issueIDs []string) ([]domain.Issue, error)
}

// IncrementalFetcher is an optional interface implemented by remote
// adapters that can list what changed since a time in one paginated request
// (#114), so the tracker store pulls only changes between full pulls.
//
// FetchIssuesUpdatedSince returns the tracked issues updated at or after
// since, in any state, and gone: the IDs among the updated issues that left
// the tracked scope (deleted, archived, or no longer carrying a tracked
// state). An issue absent from both is unchanged, or left the scope in a way
// the tracker does not report as an update (moved to another project or
// repository); the store's periodic full pull catches those.
type IncrementalFetcher interface {
	FetchIssuesUpdatedSince(ctx context.Context, since time.Time) (changed []domain.Issue, gone []string, err error)
}

// IncrementalAvailability is optional for an IncrementalFetcher whose
// incremental read depends on its configuration: when IncrementalAvailable
// reports false (a GitHub tracker in project mode, where a status change
// leaves the issue's update time alone), callers do full reads instead.
type IncrementalAvailability interface {
	IncrementalAvailable() bool
}

// IncrementalOn returns tr as an IncrementalFetcher when it implements one
// that is available now.
func IncrementalOn(tr any) (IncrementalFetcher, bool) {
	inc, ok := tr.(IncrementalFetcher)
	if !ok {
		return nil, false
	}
	if av, ok := tr.(IncrementalAvailability); ok && !av.IncrementalAvailable() {
		return nil, false
	}
	return inc, true
}

// IdempotentCommenter is an optional interface implemented by tracker
// adapters that can post a comment under a caller-supplied idempotency key
// and later answer whether a comment with that key exists. Callers should
// type-assert Tracker to IdempotentCommenter rather than asserting the
// concrete adapter type, and MUST fall back to Tracker.CreateComment when
// the assertion fails.
//
// This is what makes a comment retry safe. Without it, a create whose
// response is lost is indistinguishable from a create that never happened,
// so the write-ahead outbox had to choose between dropping writes and
// duplicating them.
//
// Contract for implementers: FindCommentByKey returns (nil, false, nil) for
// "definitely not present" and a non-nil error ONLY when the answer is
// unknown. Callers treat an error as "do not post" — reporting not-found on
// a failed lookup would reintroduce the duplicate this interface prevents.
type IdempotentCommenter interface {
	CreateCommentWithKey(ctx context.Context, issueID, key, body string) (*domain.Comment, error)
	FindCommentByKey(ctx context.Context, issueID, key string) (*domain.Comment, bool, error)
}

// ProjectManager is an optional interface implemented by tracker adapters that
// support listing available projects and scoping fetches to a project subset at
// runtime. Callers should type-assert Tracker to ProjectManager rather than
// asserting the concrete adapter type, so new adapters can participate without
// requiring changes to the call site.
type ProjectManager interface {
	// FetchProjects returns the available projects for this tracker account.
	FetchProjects(ctx context.Context) ([]domain.Project, error)
	// GetProjectFilter returns the currently active project slugs filter.
	// An empty slice means "all projects".
	GetProjectFilter() []string
	// SetProjectFilter updates the runtime project slug filter.
	SetProjectFilter(slugs []string)
}

// StateListSetter is an optional interface for adapters whose active and
// terminal state lists can change at runtime (CORE-160). The dashboard's
// tracker-states save applies the new lists through it, in memory, instead of
// reloading WORKFLOW.md (which would stop in-flight agent turns). Safe for
// concurrent use with every other adapter method.
type StateListSetter interface {
	SetStateLists(active, terminal []string)
}

// NewIssue describes the follow-up issue Tracker.CreateIssue writes.
type NewIssue struct {
	// Title is the new issue's title (required).
	Title string
	// Body is the new issue's description.
	Body string
	// State is the tracker state (Linear workflow state, GitHub state label,
	// local state) the issue is created in.
	State string
	// Labels are added to the new issue: Linear resolves each name among the
	// source issue's team and workspace labels (an unknown name fails the
	// create), GitHub adds them beside the state label, and the local tracker
	// writes them to the issue file. Callers check them against an allow-list
	// first; the adapters do not.
	Labels []string
	// BlockedBySource records the source issue as a blocker of the new one:
	// a Linear "blocks" relation, the GitHub "Blocked by #N" body line, or
	// the local tracker's blocked_by front matter.
	BlockedBySource bool
	// Assignees are set on the new issue, as the adapter reports them in
	// domain.Issue.Assignees: Linear sets the first as its assignee (a user
	// id), GitHub sends them as assignees (logins), the local tracker writes
	// them to the issue file's assignee. Only an operator's plan split sets
	// them (#388), to the parent's own assignees; a write made on an agent's
	// behalf never does (#182).
	Assignees []string
	// OperatorTask marks the operator's own task (New task, on either of
	// its choices): a tracker narrowed to one person (the local tracker's
	// tracker.assignee) gives it that person when it has no assignee, so
	// the daemon that made it lists and starts it. Never set on an agent's
	// behalf or for a plan split (#182); other adapters ignore it.
	OperatorTask bool
	// ParentID makes the new issue a sub-issue of that issue (a tracker
	// ID): Linear's parentId, a GitHub sub-issue, the local issue file's
	// parent. Linear holds a parent until its sub-issues are done; GitHub
	// and the local tracker do not (a plan split holds it through
	// BlocksID).
	ParentID string
	// BlocksID records the new issue as a blocker of that issue (a tracker
	// ID), so the dispatch gate holds it until the new one is done: a Linear
	// "blocks" relation (none when BlocksID is ParentID, whose sub-issues
	// already hold it), a "Blocked by" entry in that GitHub issue's managed
	// body line, or that local issue's blocked_by front matter.
	BlocksID string
}

// The follow-up writes Tracker.CreateIssue makes after the issue exists
// (#388): FollowUpError.Failed and IssueLinker.LinkIssue name them.
const (
	// FollowUpBlockedBySource is NewIssue.BlockedBySource.
	FollowUpBlockedBySource = "blocked_by_source"
	// FollowUpParent is NewIssue.ParentID.
	FollowUpParent = "parent"
	// FollowUpBlocks is NewIssue.BlocksID.
	FollowUpBlocks = "blocks"
	// FollowUpStatus is NewIssue.State where it is a write of its own: a
	// GitHub tracker in project mode puts a new issue on the board in that
	// status after creating it.
	FollowUpStatus = "status"
)

// FollowUps lists the follow-up writes in asks for.
func (in NewIssue) FollowUps() []string {
	var out []string
	if in.BlockedBySource {
		out = append(out, FollowUpBlockedBySource)
	}
	if strings.TrimSpace(in.ParentID) != "" {
		out = append(out, FollowUpParent)
	}
	if strings.TrimSpace(in.BlocksID) != "" {
		out = append(out, FollowUpBlocks)
	}
	return out
}

// FollowUpError is CreateIssue's (and LinkIssue's) error when the issue
// exists but some of its follow-up writes failed: Failed names them, and
// CreateIssue returns the issue beside it. Every requested write is
// attempted; Err joins their errors.
type FollowUpError struct {
	Identifier string
	Failed     []string
	Err        error
}

func (e *FollowUpError) Error() string {
	return e.Identifier + " exists but its " + strings.Join(e.Failed, ", ") + " write failed: " + e.Err.Error()
}

func (e *FollowUpError) Unwrap() error { return e.Err }

// PartialCreate reports whether CreateIssue's err is a partial success: the
// issue exists (issue is non-nil) and only follow-up writes failed (a
// *FollowUpError: a blocker or parent link, a project board's status). A
// caller that does not redo follow-ups keeps the issue and reports err as a
// warning: dropping it would make a retry create the issue twice.
func PartialCreate(issue *domain.Issue, err error) bool {
	var fe *FollowUpError
	return issue != nil && errors.As(err, &fe)
}

// IssueLinker is an optional interface implemented by adapters that can
// redo CreateIssue's follow-up writes for an issue that already exists, so
// a plan split can finish a sub-issue whose blocker or parent link failed
// (#388). It makes only the writes named in parts (FollowUp*), reading
// what is already there first, so a write that did land is not made
// twice; it returns a *FollowUpError naming the ones that still failed.
type IssueLinker interface {
	LinkIssue(ctx context.Context, issueID, sourceIssueID string, in NewIssue, parts []string) error
}

// LabelEditor is an optional interface implemented by adapters that can add
// and remove labels on an issue that already exists, by name (#368): Linear
// resolves each name to a label id among the issue's team and workspace
// labels and sends one issueUpdate with addedLabelIds/removedLabelIds;
// GitHub adds names to the issue and deletes each removed name from it; the
// local tracker edits the issue file's labels. Callers type-assert Tracker
// to LabelEditor (wrappers forward it) and treat a missing assertion as
// "this tracker cannot edit labels".
//
// Contract for implementers: names compare ignoring case; the edit is
// idempotent (adding a label the issue has, or removing one it lacks,
// changes nothing and is not an error); labels are named, never created —
// an add whose label the tracker does not have returns a
// *LabelNotFoundError before anything is written, so a transition never
// removes a label without adding its replacement.
type LabelEditor interface {
	EditIssueLabels(ctx context.Context, issueID string, add, remove []string) error
}

// LabelNotFoundError is EditIssueLabels' error when a label to add does not
// exist in the tracker.
type LabelNotFoundError struct {
	Adapter string
	Labels  []string
}

func (e *LabelNotFoundError) Error() string {
	return e.Adapter + ": label(s) not found: " + strings.Join(e.Labels, ", ")
}

// EditLabelNames applies add and remove to have, by name ignoring case: the
// result keeps have's order and spelling, drops the removed names and
// appends the added ones it lacks. changed reports whether it differs.
func EditLabelNames(have, add, remove []string) (out []string, changed bool) {
	fold := func(list []string, s string) bool {
		for _, v := range list {
			if strings.EqualFold(strings.TrimSpace(v), strings.TrimSpace(s)) {
				return true
			}
		}
		return false
	}
	for _, h := range have {
		if fold(remove, h) && !fold(add, h) {
			changed = true
			continue
		}
		out = append(out, h)
	}
	for _, a := range add {
		if a = strings.TrimSpace(a); a != "" && !fold(out, a) {
			out = append(out, a)
			changed = true
		}
	}
	return out, changed
}

// Tracker is the interface all tracker adapters must implement.
type Tracker interface {
	// FetchCandidateIssues returns issues in active states for the configured project.
	FetchCandidateIssues(ctx context.Context) ([]domain.Issue, error)

	// FetchIssuesByStates returns issues matching the given state names.
	// Empty stateNames returns empty slice without any API call.
	FetchIssuesByStates(ctx context.Context, stateNames []string) ([]domain.Issue, error)

	// FetchIssueStatesByIDs returns the current state snapshot for the given issue IDs.
	// Empty issueIDs returns empty slice without any API call.
	FetchIssueStatesByIDs(ctx context.Context, issueIDs []string) ([]domain.Issue, error)

	// CreateComment posts a comment on the given issue and returns the created
	// tracker comment when the adapter can provide it. Errors are logged and
	// non-fatal — callers should not abort a session on comment failure.
	CreateComment(ctx context.Context, issueID, body string) (*domain.Comment, error)

	// CreateIssue creates a follow-up issue in the same tracker/project context as
	// sourceIssueID and returns the created issue when the adapter can provide it.
	// in.Labels are applied to the new issue and in.BlockedBySource records
	// sourceIssueID as its blocker, each the way the adapter reads them back.
	CreateIssue(ctx context.Context, sourceIssueID string, in NewIssue) (*domain.Issue, error)

	// UpdateIssueState transitions the issue to the named state.
	// For Linear this resolves the state name to an ID; for GitHub it manages labels.
	// Errors are logged and non-fatal.
	UpdateIssueState(ctx context.Context, issueID, stateName string) error

	// FetchIssueDetail returns a single issue with full details including comments.
	// Used before rendering the agent prompt.
	FetchIssueDetail(ctx context.Context, issueID string) (*domain.Issue, error)

	// FetchIssueByIdentifier returns a single issue by its human-readable identifier
	// (e.g. "ENG-42" for Linear, "#42" for GitHub). Used by the dashboard detail endpoint
	// to avoid fetching all issues just to serve one.
	FetchIssueByIdentifier(ctx context.Context, identifier string) (*domain.Issue, error)

	// SetIssueBranch records the feature branch name on the tracker issue so
	// that retried workers can resume from the same branch instead of starting
	// over from the default branch. Errors are non-fatal — callers log and ignore.
	SetIssueBranch(ctx context.Context, issueID, branchName string) error
}
