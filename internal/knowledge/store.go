package knowledge

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/vnovick/itervox/internal/atomicfs"
)

// Files, relative to the project directory (the WORKFLOW.md directory).
const (
	// BriefDirRel holds the approved briefs (committable).
	BriefDirRel = ".itervox/knowledge"
	// RuntimeDirRel holds proposals and refresh status (runtime; ignored by
	// the nested .itervox/.gitignore's runtime/ line).
	RuntimeDirRel = ".itervox/runtime/knowledge"
)

// Errors.
var (
	// ErrBadSlug: the project slug cannot name a file.
	ErrBadSlug = errors.New("knowledge: invalid project slug")
	// ErrNoProposal: there is no proposal to approve or reject.
	ErrNoProposal = errors.New("knowledge: no proposal for this project")
	// ErrRefreshUnavailable: the daemon cannot refresh briefs (knowledge.enabled
	// is off, or the tracker cannot read project context).
	ErrRefreshUnavailable = errors.New("knowledge: project briefs are off or the tracker cannot read project context")
)

// slugRe is what a project slug may look like to become a file name.
var slugRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)

// ValidSlug reports whether slug can name a brief file.
func ValidSlug(slug string) bool { return slugRe.MatchString(slug) && !strings.Contains(slug, "..") }

// Proposal is a brief waiting for approval.
type Proposal struct {
	Slug        string    `json:"slug"`
	ProjectName string    `json:"projectName,omitempty"`
	CreatedAt   time.Time `json:"createdAt"`
	DraftedBy   string    `json:"draftedBy"`
	// Fingerprint identifies the tracker source revisions the proposal's
	// tracker sections cite.
	Fingerprint string `json:"fingerprint"`
	// Reason is "new" (no approved brief), "stale", or "facts" (it only
	// adds answers the manager keeps using to the approved brief).
	Reason  string     `json:"reason"`
	Brief   string     `json:"brief"`
	Sources []Citation `json:"sources"`
}

// Status is the last refresh's result for a project.
type Status struct {
	Slug      string    `json:"slug"`
	CheckedAt time.Time `json:"checkedAt,omitzero"`
	// Fingerprint identifies the source revisions the refresh saw.
	Fingerprint string `json:"fingerprint,omitempty"`
	// Staleness compares the approved brief with those sources.
	Staleness Staleness `json:"staleness,omitzero"`
	// Rejected is the fingerprint of the last rejected proposal: the same
	// source revisions are not proposed again.
	Rejected string `json:"rejected,omitempty"`
	// RejectedFacts are the fingerprints of the answers rejected proposals
	// added (the newest 200): the same answer is not proposed again.
	RejectedFacts []string `json:"rejectedFacts,omitempty"`
	// Error is the last refresh's failure (redacted, bounded), "" on success.
	Error string `json:"error,omitempty"`
}

// Store reads and writes one project's knowledge files. Writes are atomic
// (atomicfs) and serialized in-process.
type Store struct {
	// WorkflowPath locates the project: its directory holds .itervox/.
	WorkflowPath string
}

var storeMu sync.Mutex

func (s Store) dir() string { return filepath.Dir(s.WorkflowPath) }

// BriefRelPath is the approved brief's path relative to the project
// directory, with forward slashes (what the dashboard and the API show).
func BriefRelPath(slug string) string { return BriefDirRel + "/" + slug + ".md" }

// BriefPath is the approved brief's path.
func (s Store) BriefPath(slug string) string {
	return filepath.Join(s.dir(), filepath.FromSlash(BriefRelPath(slug)))
}

func (s Store) proposalPath(slug string) string {
	return filepath.Join(s.dir(), RuntimeDirRel, slug+".proposal.json")
}

func (s Store) statusPath(slug string) string {
	return filepath.Join(s.dir(), RuntimeDirRel, slug+".status.json")
}

// readCapped reads at most maxReadBytes of path; a missing file is "", nil.
func readCapped(path string) (string, error) {
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	b, err := io.ReadAll(io.LimitReader(f, maxReadBytes))
	return string(b), err
}

// Brief reads the approved brief ("" when there is none).
func (s Store) Brief(slug string) (string, error) {
	if !ValidSlug(slug) {
		return "", ErrBadSlug
	}
	return readCapped(s.BriefPath(slug))
}

// Proposal reads the pending proposal; nil when there is none.
func (s Store) Proposal(slug string) (*Proposal, error) {
	if !ValidSlug(slug) {
		return nil, ErrBadSlug
	}
	raw, err := readCapped(s.proposalPath(slug))
	if err != nil || raw == "" {
		return nil, err
	}
	var p Proposal
	if err := json.Unmarshal([]byte(raw), &p); err != nil {
		return nil, fmt.Errorf("knowledge: read proposal: %w", err)
	}
	return &p, nil
}

// Status reads the last refresh status (zero when none).
func (s Store) Status(slug string) (Status, error) {
	if !ValidSlug(slug) {
		return Status{}, ErrBadSlug
	}
	raw, err := readCapped(s.statusPath(slug))
	if err != nil || raw == "" {
		return Status{Slug: slug}, err
	}
	var st Status
	if err := json.Unmarshal([]byte(raw), &st); err != nil {
		return Status{Slug: slug}, fmt.Errorf("knowledge: read status: %w", err)
	}
	return st, nil
}

func writeJSON(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return atomicfs.WriteFile(path, append(b, '\n'), 0o644)
}

// SaveStatus writes the refresh status, keeping a recorded rejection when
// st carries none. A status file that cannot be read is not overwritten
// (the rejection it may hold would be lost).
func (s Store) SaveStatus(st Status) error {
	if !ValidSlug(st.Slug) {
		return ErrBadSlug
	}
	storeMu.Lock()
	defer storeMu.Unlock()
	return s.saveStatusLocked(st)
}

// saveStatusLocked is SaveStatus with storeMu held. The rejections st
// carries none of are the ones on disk.
func (s Store) saveStatusLocked(st Status) error {
	if st.Rejected == "" || st.RejectedFacts == nil {
		old, err := s.Status(st.Slug)
		if err != nil {
			return err
		}
		if st.Rejected == "" {
			st.Rejected = old.Rejected
		}
		if st.RejectedFacts == nil {
			st.RejectedFacts = old.RejectedFacts
		}
	}
	return writeJSON(s.statusPath(st.Slug), st)
}

// saveRefreshStatus is a refresh's status write. Refresh reads the brief
// and the status without the lock and may draft for minutes in between, so
// under the lock the rejection is the one on disk now (saveStatusLocked) and,
// when the brief changed since the refresh read it (an Approve), the
// staleness is recomputed against the brief on disk.
func (s Store) saveRefreshStatus(st Status, briefSeen string, cites []Citation) error {
	if !ValidSlug(st.Slug) {
		return ErrBadSlug
	}
	storeMu.Lock()
	defer storeMu.Unlock()
	if brief, err := s.Brief(st.Slug); err == nil && brief != briefSeen {
		st.Staleness = Staleness{}
		if brief != "" {
			st.Staleness = Compare(ParseCitations(brief), cites)
		}
	}
	return s.saveStatusLocked(st)
}

// WriteBrief writes the approved brief (the auto_approve_template path and
// Approve): the tracker sections' MaxBriefBytes plus the answers section's
// MaxFactsBytes at most.
func (s Store) WriteBrief(slug, brief string) error {
	if !ValidSlug(slug) {
		return ErrBadSlug
	}
	path := s.BriefPath(slug)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("knowledge: create %s: %w", filepath.Dir(path), err)
	}
	return atomicfs.WriteFile(path, []byte(Truncate(brief, MaxBriefBytes+MaxFactsBytes)), 0o644)
}

// Approve makes the pending proposal the project's brief and removes the
// proposal; the status's staleness is cleared (the brief now cites the
// proposal's revisions), except for a proposal that only added answers,
// whose tracker sections are the approved brief's. ErrNoProposal when
// there is none.
func (s Store) Approve(slug string) (Proposal, error) {
	storeMu.Lock()
	defer storeMu.Unlock()
	p, err := s.Proposal(slug)
	if err != nil {
		return Proposal{}, err
	}
	if p == nil {
		return Proposal{}, ErrNoProposal
	}
	if err := s.WriteBrief(slug, p.Brief); err != nil {
		return Proposal{}, err
	}
	if err := os.Remove(s.proposalPath(slug)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return Proposal{}, fmt.Errorf("knowledge: remove proposal: %w", err)
	}
	st, _ := s.Status(slug)
	st.Slug = slug
	if p.Reason != ReasonFacts {
		st.Staleness, st.Fingerprint = Staleness{}, p.Fingerprint
	}
	return *p, writeJSON(s.statusPath(slug), st)
}

// Reject discards the pending proposal and records its fingerprint so the
// same source revisions are not proposed again (not for a proposal that
// only added answers: it proposed no revisions), and the fingerprint of
// each answer it added to the approved brief, so the same answer is not
// proposed again either.
func (s Store) Reject(slug string) (Proposal, error) {
	storeMu.Lock()
	defer storeMu.Unlock()
	p, err := s.Proposal(slug)
	if err != nil {
		return Proposal{}, err
	}
	if p == nil {
		return Proposal{}, ErrNoProposal
	}
	brief, _ := s.Brief(slug)
	if err := os.Remove(s.proposalPath(slug)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return Proposal{}, fmt.Errorf("knowledge: remove proposal: %w", err)
	}
	st, _ := s.Status(slug)
	st.Slug = slug
	if p.Reason != ReasonFacts {
		st.Rejected = p.Fingerprint
	}
	st.RejectedFacts = rejectFacts(st.RejectedFacts, addedFacts(parseFacts(p.Brief), parseFacts(brief)))
	return *p, writeJSON(s.statusPath(slug), st)
}

// ProjectView is one project's knowledge for the dashboard and the CLI.
type ProjectView struct {
	Slug      string     `json:"slug"`
	Brief     string     `json:"brief,omitempty"`
	BriefPath string     `json:"briefPath"`
	Citations []Citation `json:"citations"`
	Status    Status     `json:"status"`
	Proposal  *Proposal  `json:"proposal,omitempty"`
	// AddedAnswers are the answers the pending proposal adds to the
	// approved brief (the section of answers the manager keeps using).
	AddedAnswers []Citation `json:"addedAnswers,omitempty"`
	// Err is a file that could not be read (redacted path errors only).
	Err string `json:"error,omitempty"`
}

// Slugs lists the projects with a brief, a proposal or a status on disk.
func (s Store) Slugs() []string {
	seen := map[string]bool{}
	scan := func(dir, suffix string) {
		entries, err := os.ReadDir(filepath.Join(s.dir(), dir))
		if err != nil {
			return
		}
		for _, e := range entries {
			if slug, ok := strings.CutSuffix(e.Name(), suffix); ok && !e.IsDir() && ValidSlug(slug) {
				seen[slug] = true
			}
		}
	}
	scan(BriefDirRel, ".md")
	scan(RuntimeDirRel, ".proposal.json")
	scan(RuntimeDirRel, ".status.json")
	out := make([]string, 0, len(seen))
	for slug := range seen {
		out = append(out, slug)
	}
	slices.Sort(out)
	return out
}

// View reads one project's brief, proposal and status.
func (s Store) View(slug string) ProjectView {
	v := ProjectView{Slug: slug, BriefPath: BriefRelPath(slug), Citations: []Citation{}}
	var errs []string
	brief, err := s.Brief(slug)
	if err != nil {
		errs = append(errs, err.Error())
	}
	v.Brief = brief
	if c := ParseCitations(brief); len(c) > 0 {
		v.Citations = c
	}
	if v.Status, err = s.Status(slug); err != nil {
		errs = append(errs, err.Error())
	}
	if v.Proposal, err = s.Proposal(slug); err != nil {
		errs = append(errs, err.Error())
	}
	if v.Proposal != nil {
		v.AddedAnswers = AddedAnswers(v.Proposal.Brief, brief)
	}
	v.Err = strings.Join(errs, "; ")
	return v
}

// List is View for every project on disk.
func (s Store) List() []ProjectView {
	slugs := s.Slugs()
	out := make([]ProjectView, 0, len(slugs))
	for _, slug := range slugs {
		out = append(out, s.View(slug))
	}
	return out
}
