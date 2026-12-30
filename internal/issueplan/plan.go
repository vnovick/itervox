// Package issueplan drafts and keeps an issue's plan: what a planner agent
// proposes to change before a worker starts, as structured data the
// dashboard draws (steps, a flow diagram, open questions, the checks that
// will show it works) and that an approved plan hands to the issue's next
// worker run as its first handoff.
//
// A plan is local runtime state under .itervox/plans/ (never a tracker
// write, never orchestrator State). Drafting runs a planner agent in a
// throwaway detached checkout of the project's repository, off the event
// loop; approval goes through the operator-review continuation of the
// orchestrator, so the issue is dispatched under every gate a tick applies.
package issueplan

import (
	"errors"
	"fmt"
	"path"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/vnovick/itervox/internal/config"
	"github.com/vnovick/itervox/internal/logging"
)

// Version is the plan file format.
const Version = 1

// Plan statuses.
const (
	StatusDrafting = "drafting"
	StatusDraft    = "draft"
	StatusFailed   = "failed"
	StatusApproved = "approved"
	// StatusSplit: the plan became one sub-issue per step (Children).
	StatusSplit = "split"
)

// Flow node statuses.
const (
	NodeNew       = "new"
	NodeChanged   = "changed"
	NodeUnchanged = "unchanged"
	NodeExternal  = "external"
)

// Bounds a plan is cut to, whatever the planner wrote.
const (
	MaxSteps     = 12
	MaxStepFiles = 20
	MaxNodes     = 24
	MaxEdges     = 40
	MaxQuestions = config.MaxPlanQuestions
	MaxOptions   = 4
	MaxListItems = 10
	// MaxNoteBytes bounds the operator's guidance for a draft and each
	// message of the planning conversation; MaxAnswerBytes each answer.
	MaxNoteBytes   = 16 << 10
	MaxAnswerBytes = 4 << 10
	// MaxRounds bounds the planning conversation: past it, approve the
	// plan or start over.
	MaxRounds = 20
	// MaxAttachmentsPerRound bounds the files one round names.
	MaxAttachmentsPerRound = 20
	maxTitleBytes          = 200
	maxTextBytes           = 1200
	maxSummaryBytes        = 2000
	maxReplyBytes          = 1500
	maxLabelBytes          = 60
	maxPathBytes           = 300
	maxIDBytes             = 32
)

// Errors shared by the plan service and the HTTP routes.
var (
	ErrNoPlan            = errors.New("issueplan: the issue has no plan")
	ErrDrafting          = errors.New("issueplan: a plan is already being drafted")
	ErrNotDraft          = errors.New("issueplan: the plan is not a draft")
	ErrRunLive           = errors.New("issueplan: the issue has a live run")
	ErrNoPlanner         = errors.New("issueplan: no planner is configured")
	ErrIssueNotFound     = errors.New("issueplan: issue not found")
	ErrInvalidIdentifier = errors.New("issueplan: invalid issue identifier")
	ErrRevisionChanged   = errors.New("issueplan: the plan changed meanwhile")
	ErrSplitting         = errors.New("issueplan: the plan is already being split")
	ErrNothingToSplit    = errors.New("issueplan: a plan needs at least two steps to split")
	ErrNoSplitState      = errors.New("issueplan: no tracker state to create the sub-issues in")
	ErrParentActive      = errors.New("issueplan: the parent issue is in an active state and no backlog state is configured to move it to")
	ErrSplitIncomplete   = errors.New("issueplan: the split stopped part way")
	ErrAlreadySplit      = errors.New("issueplan: the plan was split into sub-issues")
	ErrTooManyRounds     = fmt.Errorf("issueplan: the planning conversation has reached %d rounds: approve the plan or start over", MaxRounds)
	ErrNothingToRetry    = errors.New("issueplan: only a planning round that failed can be tried again")
)

// Step is one ordered piece of the change.
type Step struct {
	ID     string   `json:"id"`
	Title  string   `json:"title"`
	Detail string   `json:"detail,omitempty"`
	Files  []string `json:"files,omitempty"`
	// Size is "S", "M" or "L"; "" when the planner gave none.
	Size string `json:"size,omitempty"`
	// Shared marks a step that changes code other features use too.
	Shared bool `json:"shared,omitempty"`
	// DependsOn names earlier steps that must land before this one; empty
	// when the step can run in parallel with the others.
	DependsOn []string `json:"dependsOn,omitempty"`
}

// Child is the sub-issue a step became when the plan was split.
type Child struct {
	StepID     string `json:"stepId"`
	IssueID    string `json:"issueId,omitempty"`
	Identifier string `json:"identifier"`
	URL        string `json:"url,omitempty"`
	// Pending are the tracker writes still owed for this sub-issue after
	// it was created (tracker.FollowUp*: its blocker, the parent link, the
	// parent's hold, #388); splitting again redoes them.
	Pending []string `json:"pending,omitempty"`
}

// FlowNode is one box of the plan's flow diagram.
type FlowNode struct {
	ID    string `json:"id"`
	Label string `json:"label"`
	// Status is new, changed, unchanged or external.
	Status string `json:"status"`
}

// FlowEdge joins two nodes.
type FlowEdge struct {
	From  string `json:"from"`
	To    string `json:"to"`
	Label string `json:"label,omitempty"`
	// New marks a connection the change adds.
	New bool `json:"new,omitempty"`
}

// Flow is the diagram of how the change moves through the code.
type Flow struct {
	Nodes []FlowNode `json:"nodes"`
	Edges []FlowEdge `json:"edges,omitempty"`
}

// Question is a decision the planner leaves to the operator.
type Question struct {
	ID      string   `json:"id"`
	Text    string   `json:"text"`
	Options []string `json:"options,omitempty"`
	// Recommended indexes Options; nil when the planner recommends none.
	Recommended *int `json:"recommended,omitempty"`
}

// AttachmentRef names a file the operator attached (internal/attachments).
// The planner and the issue's worker runs find it at
// .itervox/attachments/<File> in their working directory.
type AttachmentRef struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	File string `json:"file"`
	Type string `json:"type"`
	Size int64  `json:"size"`
}

// Round is one exchange of the planning conversation: what the planner
// said and asked in one revision, and how the operator answered before
// asking for the next.
type Round struct {
	// Revision is the plan revision the planner wrote.
	Revision int `json:"revision"`
	// Reply is what the planner said to the operator in it.
	Reply string `json:"reply,omitempty"`
	// Summary is that revision's summary.
	Summary   string     `json:"summary,omitempty"`
	Questions []Question `json:"questions,omitempty"`
	// Answers are the operator's, by question id: an option, or their own
	// words.
	Answers map[string]string `json:"answers,omitempty"`
	// Message is what the operator wrote to the planner.
	Message     string          `json:"message,omitempty"`
	Attachments []AttachmentRef `json:"attachments,omitempty"`
	At          time.Time       `json:"at"`
	// Via is where the operator answered (#409): ViaSlack, ViaTracker, or
	// "" for the dashboard, the CLI and the API.
	Via string `json:"via,omitempty"`
}

// Where a round's answers were written (Round.Via).
const (
	ViaSlack   = "slack"
	ViaTracker = "tracker"
)

// Tokens is what drafting the plan cost.
type Tokens struct {
	Input  int `json:"input"`
	Output int `json:"output"`
}

// Plan is an issue's plan.
type Plan struct {
	Version    int       `json:"version"`
	Identifier string    `json:"identifier"`
	Status     string    `json:"status"`
	Revision   int       `json:"revision"`
	CreatedAt  time.Time `json:"createdAt"`
	UpdatedAt  time.Time `json:"updatedAt"`
	// DraftedBy is "profile:<name>" or "agent.command".
	DraftedBy  string `json:"draftedBy,omitempty"`
	BaseCommit string `json:"baseCommit,omitempty"`
	// Grounded is false when the planner had no checkout of the
	// repository and planned from the issue text alone.
	Grounded bool `json:"grounded"`
	// Note is the operator's guidance for the first draft, and Attachments
	// the files they attached with it.
	Note        string          `json:"note,omitempty"`
	Attachments []AttachmentRef `json:"attachments,omitempty"`
	// Rounds is the planning conversation before this revision, oldest
	// first; Reply is what the planner said to the latest round.
	Rounds      []Round           `json:"rounds,omitempty"`
	Reply       string            `json:"reply,omitempty"`
	Summary     string            `json:"summary,omitempty"`
	Steps       []Step            `json:"steps,omitempty"`
	Flow        *Flow             `json:"flow,omitempty"`
	Questions   []Question        `json:"questions,omitempty"`
	Assumptions []string          `json:"assumptions,omitempty"`
	Risks       []string          `json:"risks,omitempty"`
	Checks      []string          `json:"checks,omitempty"`
	Answers     map[string]string `json:"answers,omitempty"`
	ApprovedAt  *time.Time        `json:"approvedAt,omitempty"`
	// Children are the sub-issues of a split plan, in step order; a split
	// that stopped part way keeps the ones it created (and Error).
	Children []Child `json:"children,omitempty"`
	// Error is why drafting failed (status failed), redacted.
	Error  string  `json:"error,omitempty"`
	Tokens *Tokens `json:"tokens,omitempty"`
	// QuestionsPost is the tracker comment that asked this revision's open
	// questions (#409): a person's reply to it continues the plan.
	QuestionsPost *QuestionsPost `json:"questionsPost,omitempty"`
}

// QuestionsPost is where a revision's open questions were asked outside
// the dashboard: the tracker comment and when it was posted.
type QuestionsPost struct {
	Revision  int       `json:"revision"`
	CommentID string    `json:"commentId,omitempty"`
	PostedAt  time.Time `json:"postedAt"`
}

// Content is the part of a plan the planner writes.
type Content struct {
	// Reply answers the operator's latest message, if they wrote one.
	Reply       string     `json:"reply,omitempty"`
	Summary     string     `json:"summary"`
	Steps       []Step     `json:"steps"`
	Flow        *Flow      `json:"flow"`
	Questions   []Question `json:"questions"`
	Assumptions []string   `json:"assumptions"`
	Risks       []string   `json:"risks"`
	Checks      []string   `json:"checks"`
}

// Apply copies normalized content into p.
func (p *Plan) Apply(c Content) {
	c = Normalize(c)
	p.Reply, p.Summary, p.Steps, p.Flow, p.Questions = c.Reply, c.Summary, c.Steps, c.Flow, c.Questions
	p.Assumptions, p.Risks, p.Checks = c.Assumptions, c.Risks, c.Checks
}

var (
	identifierRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,63}$`)
	// githubIdentifierRE is the GitHub tracker's "#12".
	githubIdentifierRE = regexp.MustCompile(`^#[0-9]{1,18}$`)
)

// ValidIdentifier reports whether id is a plain tracker identifier (or the
// GitHub tracker's "#<number>"), safe as a file name.
func ValidIdentifier(id string) bool {
	return githubIdentifierRE.MatchString(id) || (identifierRE.MatchString(id) && !strings.Contains(id, ".."))
}

// clean collapses whitespace runs to single spaces, redacts secrets and
// cuts the result to max bytes on a rune boundary.
func clean(s string, max int) string {
	return Cut(logging.RedactString(strings.Join(strings.Fields(s), " ")), max)
}

// cleanText is clean for multi-line text: it keeps line breaks.
func cleanText(s string, max int) string {
	lines := strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n")
	for i, l := range lines {
		lines[i] = strings.TrimRight(l, " \t")
	}
	return Cut(logging.RedactString(strings.TrimSpace(strings.Join(lines, "\n"))), max)
}

// Cut cuts s to at most n bytes on a rune boundary.
func Cut(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// cleanID keeps letters, digits, '-' and '_'.
func cleanID(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r < 128 && (r == '-' || r == '_' || r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z') {
			b.WriteRune(r)
		}
	}
	return Cut(b.String(), maxIDBytes)
}

// cleanPath returns a repository-relative path, or "" for one that leaves
// the repository.
func cleanPath(p string) string {
	p = strings.TrimSpace(strings.ReplaceAll(p, "\\", "/"))
	p = strings.TrimPrefix(p, "./")
	if p == "" || strings.HasPrefix(p, "/") || len(p) > maxPathBytes || strings.ContainsAny(p, "\x00\n\r") {
		return ""
	}
	c := path.Clean(p)
	if c == "." || c == ".." || strings.HasPrefix(c, "../") {
		return ""
	}
	if strings.HasSuffix(p, "/") {
		c += "/"
	}
	return c
}

func cleanList(in []string, maxItems, maxBytes int) []string {
	var out []string
	for _, s := range in {
		if s = clean(s, maxBytes); s != "" {
			out = append(out, s)
		}
		if len(out) == maxItems {
			break
		}
	}
	return out
}

// uniqueID returns want when it is free, else the first free fallback+n.
func uniqueID(want, fallback string, seen map[string]bool) string {
	if id := cleanID(want); id != "" && !seen[id] {
		seen[id] = true
		return id
	}
	for n := 1; ; n++ {
		id := fmt.Sprintf("%s%d", fallback, n)
		if !seen[id] {
			seen[id] = true
			return id
		}
	}
}

// Normalize bounds, redacts and repairs what a planner wrote: ids made
// unique, sizes and statuses from their sets, file paths kept inside the
// repository, edges only between existing nodes, a recommendation only
// when it names an option.
func Normalize(c Content) Content {
	out := Content{
		Reply:       cleanText(c.Reply, maxReplyBytes),
		Summary:     cleanText(c.Summary, maxSummaryBytes),
		Assumptions: cleanList(c.Assumptions, MaxListItems, maxTextBytes),
		Risks:       cleanList(c.Risks, MaxListItems, maxTextBytes),
		Checks:      cleanList(c.Checks, MaxListItems, maxTextBytes),
	}
	seen := map[string]bool{}
	stepIDs := map[string]string{} // the planner's id → ours, earlier steps only
	for _, s := range c.Steps {
		title := clean(s.Title, maxTitleBytes)
		if title == "" {
			continue
		}
		st := Step{ID: uniqueID(s.ID, "s", seen), Title: title, Detail: cleanText(s.Detail, maxTextBytes), Shared: s.Shared}
		// A dependency is kept only when it names an EARLIER step: no
		// cycles, no forward or unknown references.
		deps := map[string]bool{}
		for _, d := range s.DependsOn {
			if id, ok := stepIDs[strings.TrimSpace(d)]; ok && !deps[id] {
				deps[id] = true
				st.DependsOn = append(st.DependsOn, id)
			}
		}
		if raw := strings.TrimSpace(s.ID); raw != "" {
			if _, dup := stepIDs[raw]; !dup {
				stepIDs[raw] = st.ID
			}
		}
		switch strings.ToUpper(strings.TrimSpace(s.Size)) {
		case "S", "M", "L":
			st.Size = strings.ToUpper(strings.TrimSpace(s.Size))
		}
		files := map[string]bool{}
		for _, f := range s.Files {
			if f = cleanPath(f); f != "" && !files[f] {
				files[f] = true
				st.Files = append(st.Files, f)
			}
			if len(st.Files) == MaxStepFiles {
				break
			}
		}
		out.Steps = append(out.Steps, st)
		if len(out.Steps) == MaxSteps {
			break
		}
	}
	if c.Flow != nil {
		f := Flow{}
		ids := map[string]string{} // the planner's id → ours
		nseen := map[string]bool{}
		for _, n := range c.Flow.Nodes {
			label := clean(n.Label, maxLabelBytes)
			if label == "" {
				continue
			}
			id := uniqueID(n.ID, "n", nseen)
			if raw := strings.TrimSpace(n.ID); raw != "" {
				if _, dup := ids[raw]; !dup {
					ids[raw] = id
				}
			}
			status := strings.ToLower(strings.TrimSpace(n.Status))
			switch status {
			case NodeNew, NodeChanged, NodeUnchanged, NodeExternal:
			default:
				status = NodeUnchanged
			}
			f.Nodes = append(f.Nodes, FlowNode{ID: id, Label: label, Status: status})
			if len(f.Nodes) == MaxNodes {
				break
			}
		}
		eseen := map[[2]string]bool{}
		for _, e := range c.Flow.Edges {
			from, okf := ids[strings.TrimSpace(e.From)]
			to, okt := ids[strings.TrimSpace(e.To)]
			if !okf || !okt || from == to || eseen[[2]string{from, to}] {
				continue
			}
			eseen[[2]string{from, to}] = true
			f.Edges = append(f.Edges, FlowEdge{From: from, To: to, Label: clean(e.Label, maxLabelBytes), New: e.New})
			if len(f.Edges) == MaxEdges {
				break
			}
		}
		if len(f.Nodes) > 0 {
			out.Flow = &f
		}
	}
	qseen := map[string]bool{}
	for _, q := range c.Questions {
		text := clean(q.Text, maxTextBytes)
		if text == "" {
			continue
		}
		nq := Question{ID: uniqueID(q.ID, "q", qseen), Text: text, Options: cleanList(q.Options, MaxOptions, maxTitleBytes)}
		if q.Recommended != nil && *q.Recommended >= 0 && *q.Recommended < len(nq.Options) {
			r := *q.Recommended
			nq.Recommended = &r
		}
		out.Questions = append(out.Questions, nq)
		if len(out.Questions) == MaxQuestions {
			break
		}
	}
	return out
}

// NormalizeAnswers keeps the answers to p's questions: an answer to an
// unknown question is dropped, the rest are cleaned (line breaks kept: an
// answer can be the operator's own words) and cut.
func NormalizeAnswers(p Plan, answers map[string]string) map[string]string {
	if len(answers) == 0 {
		return nil
	}
	out := map[string]string{}
	for _, q := range p.Questions {
		if a := cleanText(answers[q.ID], MaxAnswerBytes); a != "" {
			out[q.ID] = a
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// CleanMessage is an operator message as the plan keeps it: line breaks
// kept, secrets redacted, cut to MaxNoteBytes.
func CleanMessage(s string) string { return cleanText(s, MaxNoteBytes) }

// HasContent reports whether p carries a drafted plan (a summary or steps).
func (p Plan) HasContent() bool { return len(p.Steps) > 0 || strings.TrimSpace(p.Summary) != "" }

// Content is the drafted part of p.
func (p Plan) Content() Content {
	return Content{Reply: p.Reply, Summary: p.Summary, Steps: p.Steps, Flow: p.Flow, Questions: p.Questions,
		Assumptions: p.Assumptions, Risks: p.Risks, Checks: p.Checks}
}

// AllAttachments are the files attached anywhere in p's conversation: with
// the first draft's guidance and in every round, in order, each once.
func (p Plan) AllAttachments() []AttachmentRef {
	var out []AttachmentRef
	seen := map[string]bool{}
	add := func(refs []AttachmentRef) {
		for _, r := range refs {
			if !seen[r.ID] {
				seen[r.ID] = true
				out = append(out, r)
			}
		}
	}
	add(p.Attachments)
	for _, r := range p.Rounds {
		add(r.Attachments)
	}
	return out
}

// ChildrenPending reports whether a split sub-issue still owes a tracker
// write (Child.Pending).
func ChildrenPending(p Plan) bool {
	for _, c := range p.Children {
		if len(c.Pending) > 0 {
			return true
		}
	}
	return false
}

// PendingBlocks is the Child.Pending entry of a sub-issue whose write
// making it block the parent (the split's hold) has not landed; it equals
// tracker.FollowUpBlocks.
const PendingBlocks = "blocks"

// HoldPending reports whether p is a split whose parent some sub-issue
// does not block in the tracker yet: the dispatch gate holds the parent
// until every hold write lands (#388).
func HoldPending(p Plan) bool {
	if p.Status != StatusSplit {
		return false
	}
	for _, c := range p.Children {
		for _, w := range c.Pending {
			if w == PendingBlocks {
				return true
			}
		}
	}
	return false
}
