package server

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/vnovick/itervox/internal/sysmon"
)

// summary.go — GET /api/v1/summary (#212): a few hundred bytes a supervisor
// (the Mac menu-bar app) polls instead of the full /api/v1/state. Its ETag
// changes whenever anything the supervisor shows changes, so an idle daemon
// answers a conditional request with 304 and no body, and the supervisor
// skips the /state read entirely.

// inputStateWaiting is InputRequiredRow.State for an agent waiting on a
// human (the other value, "pending_input_resume", is already answered).
const inputStateWaiting = "input_required"

// SummaryCounts are the per-state counts of GET /api/v1/summary.
type SummaryCounts struct {
	Running  int `json:"running"`
	Retrying int `json:"retrying"`
	// Paused counts paused issues (StateSnapshot.Counts.Paused); the
	// daemon-wide pause is Summary.Paused.
	Paused int `json:"paused"`
	// InputRequired counts agents waiting for a human answer.
	InputRequired int `json:"inputRequired"`
	// PendingInputResume counts answered questions whose agent is resuming.
	PendingInputResume int `json:"pendingInputResume"`
	// RecentFailures is the length of the recentFailures ring.
	RecentFailures int `json:"recentFailures"`
	// NeedsPerson counts the needs-person items (#389).
	NeedsPerson int `json:"needsPerson"`
}

// Summary is the payload of GET /api/v1/summary.
type Summary struct {
	// ETag is the response's ETag header without quotes. It is a digest of
	// every field below except GeneratedAt, plus the identity of each
	// input-required entry and recent failure, so a new question or failure
	// changes it even when the counts do not.
	ETag        string `json:"etag"`
	Version     string `json:"version"`
	ProjectName string `json:"projectName,omitempty"`
	// Capabilities are StateSnapshot.Capabilities: the optional features
	// this daemon serves (#228: the hub lists them per project).
	Capabilities []string      `json:"capabilities,omitempty"`
	Counts       SummaryCounts `json:"counts"`
	// Paused is the daemon-wide dispatch pause (#213): true while nothing
	// new starts. PauseReason and PausedUntil describe it.
	Paused      bool       `json:"paused"`
	PauseReason string     `json:"pauseReason,omitempty"`
	PausedUntil *time.Time `json:"pausedUntil,omitempty"`
	// Halted is true while the pause is a halt (#375): every running agent
	// was stopped, and only a resume ends it.
	Halted bool `json:"halted,omitempty"`
	// System is the run monitor's summary (system visibility): the live
	// runs' memory and the workspace disk warning, rounded so the ETag
	// moves only when the tray's text would. Absent without the monitor.
	System *SummarySystem `json:"system,omitempty"`
	// NeedsYou is the oldest StateSnapshot.NeedsYou rows (at most 20), so a
	// supervisor reading only the summary — the desktop app, directly or
	// through the hub's copy — can list what waits on a person.
	NeedsYou    []NeedsYouRow `json:"needsYou,omitempty"`
	GeneratedAt time.Time     `json:"generatedAt"`
}

// Summary rounding steps: the live runs' memory to 64 MiB, free disk to
// 256 MiB.
const (
	summaryRSSStep  = 64 << 20
	summaryDiskStep = 256 << 20
)

// SummarySystem is Summary.System.
type SummarySystem struct {
	// RunsRSSBytes is the live local runs' resident memory, rounded down
	// to 64 MiB.
	RunsRSSBytes uint64 `json:"runsRssBytes"`
	// DiskLow / DiskCritical: free space on the workspace volume is below
	// workspace.disk_warn_free_gb / disk_pause_free_gb; DiskFreeBytes is
	// that free space, rounded down to 256 MiB (0 when unknown).
	DiskLow       bool   `json:"diskLow,omitempty"`
	DiskCritical  bool   `json:"diskCritical,omitempty"`
	DiskFreeBytes uint64 `json:"diskFreeBytes,omitempty"`
}

// summarySystem rounds the snapshot's system block for the summary.
func summarySystem(sys *sysmon.SystemStatus) *SummarySystem {
	if sys == nil {
		return nil
	}
	out := &SummarySystem{RunsRSSBytes: sys.Runs.RSSBytes / summaryRSSStep * summaryRSSStep,
		DiskLow: sys.Machine.DiskLow, DiskCritical: sys.Machine.DiskCritical}
	if d := sys.Machine.Disk; d != nil {
		out.DiskFreeBytes = d.FreeBytes / summaryDiskStep * summaryDiskStep
	}
	return out
}

// summaryDigestInput is what the ETag is computed over. It never holds
// GeneratedAt or other wall-clock-derived values (AgeMinutes, Stale), which
// would change the tag on every request.
type summaryDigestInput struct {
	Version      string
	ProjectName  string
	Capabilities []string
	Counts       SummaryCounts
	Paused       bool
	PauseReason  string
	PausedUntil  *time.Time
	Halted       bool
	System       *SummarySystem
	Input        []summaryDigestInputRow
	Failures     []summaryDigestFailure
	NeedsYou     []NeedsYouRow
}

type summaryDigestInputRow struct {
	Identifier, SessionID, State, Context, QueuedAt string
}

type summaryDigestFailure struct {
	Kind, Identifier, Source, Message string
	OccurredAt                        time.Time
	Count                             int
}

// buildSummary derives the summary of snap for a daemon at version.
func buildSummary(snap StateSnapshot, version string) Summary {
	sum := Summary{
		Version:      version,
		ProjectName:  snap.ProjectName,
		Capabilities: snap.Capabilities,
		Counts: SummaryCounts{
			Running:        snap.Counts.Running,
			Retrying:       snap.Counts.Retrying,
			Paused:         snap.Counts.Paused,
			RecentFailures: len(snap.RecentFailures),
			NeedsPerson:    len(snap.NeedsPerson),
		},
		GeneratedAt: snap.GeneratedAt,
		System:      summarySystem(snap.System),
	}
	if p := snap.DispatchPaused; p != nil { // #213
		sum.Paused, sum.PauseReason, sum.PausedUntil, sum.Halted = true, p.Reason, p.Until, p.Halt
	}
	in := summaryDigestInput{Version: version, ProjectName: snap.ProjectName, Capabilities: snap.Capabilities}
	for _, r := range snap.InputRequired {
		if r.State == inputStateWaiting {
			sum.Counts.InputRequired++
		} else {
			sum.Counts.PendingInputResume++
		}
		in.Input = append(in.Input, summaryDigestInputRow{r.Identifier, r.SessionID, r.State, r.Context, r.QueuedAt})
	}
	for _, f := range snap.RecentFailures {
		in.Failures = append(in.Failures, summaryDigestFailure{f.Kind, f.Identifier, f.Source, f.Message, f.OccurredAt, f.Count})
	}
	in.Counts, in.Paused, in.PauseReason, in.PausedUntil, in.Halted = sum.Counts, sum.Paused, sum.PauseReason, sum.PausedUntil, sum.Halted
	in.System = sum.System
	if len(snap.NeedsYou) > 0 {
		// #387: never a needs-person item's kept answer (the summary is
		// viewer scope and the hub's copy).
		_, sum.NeedsYou = needsPersonWithoutAnswers(nil, snap.NeedsYou[:min(len(snap.NeedsYou), summaryNeedsYouMax)])
		in.NeedsYou = sum.NeedsYou
	}
	raw, _ := json.Marshal(in) // plain strings, ints and times: cannot fail
	digest := sha256.Sum256(raw)
	sum.ETag = hex.EncodeToString(digest[:16])
	return sum
}

// etagMatches reports whether an If-None-Match header value names etag
// (unquoted). It accepts a list, weak validators and "*" (RFC 9110 §13.1.2).
func etagMatches(ifNoneMatch, etag string) bool {
	for part := range strings.SplitSeq(ifNoneMatch, ",") {
		tag := strings.TrimPrefix(strings.TrimSpace(part), "W/")
		if tag == "*" || tag == `"`+etag+`"` {
			return true
		}
	}
	return false
}

// handleSummary serves GET /api/v1/summary from the same snapshot as
// /api/v1/state (never cfgMu), answering 304 when If-None-Match names the
// current ETag.
func (s *Server) handleSummary(w http.ResponseWriter, r *http.Request) {
	sum := buildSummary(s.snapshot(), s.version)
	w.Header().Set("ETag", `"`+sum.ETag+`"`)
	// Cacheable only with revalidation: generatedAt is outside the tag.
	w.Header().Set("Cache-Control", "no-cache")
	if inm := r.Header.Get("If-None-Match"); inm != "" && etagMatches(inm, sum.ETag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	writeJSON(w, http.StatusOK, sum)
}
