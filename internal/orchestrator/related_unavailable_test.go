package orchestrator

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vnovick/itervox/internal/domain"
	"github.com/vnovick/itervox/internal/related"
	"github.com/vnovick/itervox/internal/tracker"
)

// readFailingTracker is a memory tracker whose by-identifier read answers
// err (a rate limit, a timeout, not found) while err is set.
type readFailingTracker struct {
	*tracker.MemoryTracker
	err error
}

func (r *readFailingTracker) FetchIssueByIdentifier(ctx context.Context, identifier string) (*domain.Issue, error) {
	if r.err != nil {
		return nil, r.err
	}
	return r.MemoryTracker.FetchIssueByIdentifier(ctx, identifier)
}

// TestRelatedWorkReportsAnUnreadableIssue: the related route asked about an
// issue that is neither running nor indexed reads it from the tracker. When
// that read fails (a 429, a timeout), the answer still lists the declared
// links held locally (ENG-1, indexed, is blocked by ENG-2), says the issue
// could not be read instead of looking like "nothing related", and a
// warning is logged once, not on every request. An issue the tracker does
// not know is a plain empty answer.
func TestRelatedWorkReportsAnUnreadableIssue(t *testing.T) {
	cfg := automationBaseCfg()
	cfg.Related = relatedOnCfg()
	at := time.Now().Add(-time.Hour)
	issues := []domain.Issue{
		{ID: "id1", Identifier: "ENG-1", Title: "Export orders as CSV", State: "Todo", UpdatedAt: &at,
			BlockedBy: []domain.BlockerRef{{ID: strp("id2"), Identifier: strp("ENG-2"), State: strp("Backlog")}}},
		{ID: "id2", Identifier: "ENG-2", Title: "Add CSV parser", State: "Backlog", UpdatedAt: &at},
	}
	mt := tracker.NewMemoryTracker(issues, cfg.Tracker.ActiveStates, cfg.Tracker.TerminalStates)
	tr := &readFailingTracker{MemoryTracker: mt}
	o := New(cfg, tr, nil, &stubWorkspaceProvider{path: t.TempDir()})
	states := append(append([]string{}, cfg.Tracker.ActiveStates...), cfg.Tracker.TerminalStates...)
	o.SetRelatedSources(RelatedSources{
		Issues: func(ctx context.Context) ([]domain.Issue, error) { return mt.FetchIssuesByStates(ctx, states) },
	})
	o.buildRelatedIndexOnce(t.Context())
	idx := o.relatedIdx.index()
	require.NotNil(t, idx)
	_, indexed := idx.Lookup("ENG-2")
	require.False(t, indexed, "ENG-2 (Backlog) is not in the index")

	ids := func(res RelatedWorkResult) []string {
		var out []string
		for _, it := range res.Items {
			out = append(out, it.Identifier+": "+it.Reason)
		}
		return out
	}
	// The tracker answers: ENG-1 is related through its declared blocker.
	read := o.RelatedWork(t.Context(), "ENG-2")
	require.Equal(t, []string{"ENG-1: " + related.ReasonBlockedByThis}, ids(read))
	assert.False(t, read.Unavailable)

	logs := captureSlog(t)
	tr.err = errors.New("linear: 429 too many requests")
	res := o.RelatedWork(t.Context(), "ENG-2")
	assert.True(t, res.Enabled)
	assert.True(t, res.Ready)
	assert.True(t, res.Unavailable, "the answer says the issue could not be read")
	assert.Equal(t, ids(read), ids(res), "the declared link held locally is still served")
	require.Len(t, res.Items, 1)
	assert.Equal(t, related.KindDeclared, res.Items[0].Kind)
	out := logs.String()
	assert.Equal(t, 1, strings.Count(out, "level=WARN"), out)
	assert.Contains(t, out, "identifier=ENG-2")

	o.RelatedWork(t.Context(), "ENG-2")
	assert.Equal(t, 1, strings.Count(logs.String(), "level=WARN"), "asked again at once: no second warning")

	// Not found is an answer, not a failure: nothing related, nothing logged.
	tr.err = &tracker.NotFoundError{Adapter: "linear", Identifier: "ENG-404"}
	assert.Equal(t, RelatedWorkResult{Enabled: true, Ready: true}, o.RelatedWork(t.Context(), "ENG-404"))
	assert.Equal(t, 1, strings.Count(logs.String(), "level=WARN"))
}
