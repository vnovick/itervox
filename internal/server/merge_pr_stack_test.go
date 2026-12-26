package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vnovick/itervox/internal/agentactions"
	"github.com/vnovick/itervox/internal/config"
)

// agent.merge_pr (#398): allowed bases, blockers first, same parent and
// named checks. Each test drives MergePRGate through the fake gh and
// asserts both the refusal and whether `gh pr merge` was called.

const (
	stackViewKey     = "pr view 7 --json labels,mergeable,mergeStateStatus,state,url,baseRefName,headRefName"
	stackViewHeadKey = stackViewKey + ",headRefOid"
	// stackViewOwnKey / stackViewHeadOwnKey are the views with
	// blockers_first or same_parent on (the ownership check asks for
	// isCrossRepository).
	stackViewOwnKey     = stackViewKey + ",isCrossRepository"
	stackViewHeadOwnKey = stackViewHeadKey + ",isCrossRepository"
	stackHead           = "1111111111111111111111111111111111111111"
	stackStaleHead      = "2222222222222222222222222222222222222222"
)

// baseAgainKey is the base read right before the merge.
const baseAgainKey = "pr view 7 --json baseRefName"

func baseAgain(base string) fakeGHResponse {
	b, _ := json.Marshal(map[string]string{"baseRefName": base})
	return fakeGHResponse{out: b}
}

// recordingGH is fakeGH that also records every call, in order.
type recordingGH struct {
	mu        sync.Mutex
	calls     []string
	responses map[string]fakeGHResponse
}

func newRecordingGH(responses map[string]fakeGHResponse) *recordingGH {
	return &recordingGH{responses: responses}
}

func (r *recordingGH) run(_ context.Context, args ...string) ([]byte, error) {
	key := strings.Join(args, " ")
	r.mu.Lock()
	r.calls = append(r.calls, key)
	r.mu.Unlock()
	resp, ok := r.responses[key]
	if !ok {
		return nil, errors.New("fake gh: no canned response for: " + key)
	}
	return resp.out, resp.err
}

func (r *recordingGH) merged() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, c := range r.calls {
		if strings.HasPrefix(c, "pr merge ") {
			return true
		}
	}
	return false
}

func (r *recordingGH) called(prefix string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, c := range r.calls {
		if strings.HasPrefix(c, prefix) {
			return true
		}
	}
	return false
}

// stackView is the PR view answer: mergeable, clean, open, on base.
func stackView(base, head string) fakeGHResponse {
	v := map[string]any{"labels": []any{}, "mergeable": "MERGEABLE", "mergeStateStatus": "CLEAN", "state": "OPEN",
		"url": "https://github.com/o/r/pull/7", "baseRefName": base, "headRefName": "itervox/eng-3", "isCrossRepository": false}
	if head != "" {
		v["headRefOid"] = head
	}
	b, _ := json.Marshal(v)
	return fakeGHResponse{out: b}
}

// mergeTail are the answers after a successful merge.
func mergeTail(m map[string]fakeGHResponse, mergeKey string) map[string]fakeGHResponse {
	m[mergeKey] = fakeGHResponse{out: []byte("Merged pull request #7\n")}
	m["pr view 7 --json mergeCommit"] = fakeGHResponse{out: []byte(`{"mergeCommit":{"oid":"abc1234"}}`)}
	m["pr view 7 --json headRefName"] = fakeGHResponse{out: []byte(`{"headRefName":"itervox/eng-3"}`)}
	m["api -X DELETE repos/{owner}/{repo}/git/refs/heads/itervox/eng-3"] = fakeGHResponse{}
	return m
}

var (
	checksPass       = fakeGHResponse{out: []byte("all passing\n")}
	checksUnprotectd = fakeGHResponse{out: []byte("no required checks reported on the 'stack/root' branch\n"), err: errors.New("exit status 1")}
)

// fakeStack is a MergeStackReader.
type fakeStack struct {
	blockers    []MergeBlocker
	blockersErr error
	family      MergeFamily
	familyErr   error
	asked       []string
	// own is MergeOwnPR's answer; nil: the branch of stackView's head.
	own      *MergeOwn
	ownErr   error
	ownAsked int
}

func (f *fakeStack) MergeOwnPR(_ context.Context, _ string) (MergeOwn, error) {
	f.ownAsked++
	if f.own != nil {
		return *f.own, f.ownErr
	}
	return MergeOwn{Branches: []string{"itervox/eng-3"}}, f.ownErr
}

func (f *fakeStack) MergeBlockers(_ context.Context, identifier string) ([]MergeBlocker, error) {
	f.asked = append(f.asked, "blockers:"+identifier)
	return f.blockers, f.blockersErr
}

func (f *fakeStack) MergeFamily(_ context.Context, identifier string) (MergeFamily, error) {
	f.asked = append(f.asked, "family:"+identifier)
	return f.family, f.familyErr
}

func mustRefuse(t *testing.T, gh *recordingGH, gate MergePRGate, prefix string) string {
	t.Helper()
	gate.GH = gh.run
	if gate.Strategy == "" {
		gate.Strategy = "squash"
	}
	_, reason, err := gate.Merge(context.Background(), 7)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !strings.HasPrefix(reason, prefix) {
		t.Fatalf("reason = %q; want prefix %q (calls: %v)", reason, prefix, gh.calls)
	}
	if gh.merged() {
		t.Fatalf("gh pr merge was called although the merge was refused (%q); calls: %v", reason, gh.calls)
	}
	return reason
}

func mustMerge(t *testing.T, gh *recordingGH, gate MergePRGate) {
	t.Helper()
	gate.GH = gh.run
	if gate.Strategy == "" {
		gate.Strategy = "squash"
	}
	commit, reason, err := gate.Merge(context.Background(), 7)
	if err != nil {
		t.Fatalf("unexpected error: %v (calls: %v)", err, gh.calls)
	}
	if reason != "" {
		t.Fatalf("refused %q; want a merge (calls: %v)", reason, gh.calls)
	}
	if commit != "abc1234" || !gh.merged() {
		t.Fatalf("merge not made: commit %q, calls %v", commit, gh.calls)
	}
}

// ── allowed_bases ──────────────────────────────────────────────────────

// Acceptance 1: with allowed_bases ["stack/*"], a pull request whose base
// is the default branch is refused, even when GitHub would let the
// daemon's login merge it (clean, checks passing).
func TestMergePRAllowedBasesRefusesTheDefaultBranch(t *testing.T) {
	gh := newRecordingGH(mergeTail(map[string]fakeGHResponse{
		stackViewKey:             stackView("main", ""),
		"pr checks 7 --required": checksPass,
	}, "pr merge 7 --squash"))
	reason := mustRefuse(t, gh, MergePRGate{Policy: config.MergePRPolicy{AllowedBases: []string{"stack/*"}}}, MergePRReasonBaseNotAllowed)
	if reason != "base_not_allowed:main" {
		t.Errorf("reason = %q; want base_not_allowed:main", reason)
	}
	if !slices.Equal(gh.calls, []string{stackViewKey}) {
		t.Errorf("calls = %v; want only the view: nothing else is asked once the base is refused", gh.calls)
	}
}

func TestMergePRAllowedBasesMergesIntoAListedBase(t *testing.T) {
	gh := newRecordingGH(mergeTail(map[string]fakeGHResponse{
		stackViewKey:             stackView("stack/root", ""),
		"pr checks 7 --required": checksPass,
		baseAgainKey:             baseAgain("stack/root"),
	}, "pr merge 7 --squash"))
	mustMerge(t, gh, MergePRGate{Policy: config.MergePRPolicy{AllowedBases: []string{"release", "stack/*"}}})
	if !slices.Equal(gh.calls[:3], []string{stackViewKey, "pr checks 7 --required", baseAgainKey}) || gh.calls[3] != "pr merge 7 --squash" {
		t.Errorf("calls = %v; want the base read again right before the merge", gh.calls)
	}
}

// A pull request retargeted after the first read is refused, not merged
// into its new base; so is one whose base cannot be read again.
func TestMergePRBaseReadAgainBeforeTheMerge(t *testing.T) {
	for again, want := range map[*fakeGHResponse]string{
		{out: baseAgain("main").out}: "the base changed",
		{err: errors.New("gh: 502")}: "could not be read again",
		{out: []byte(`nope`)}:        "could not be parsed",
	} {
		gh := newRecordingGH(mergeTail(map[string]fakeGHResponse{
			stackViewKey:             stackView("stack/root", ""),
			"pr checks 7 --required": checksPass,
			baseAgainKey:             *again,
		}, "pr merge 7 --squash"))
		if r := mustRefuse(t, gh, MergePRGate{Policy: config.MergePRPolicy{AllowedBases: []string{"stack/*"}}}, MergePRReasonBaseNotAllowed); !strings.Contains(r, want) {
			t.Errorf("reason = %q; want it to say %q", r, want)
		}
	}
	gh := newRecordingGH(withBase(map[string]fakeGHResponse{}, "stack/root"))
	gh.responses[baseAgainKey] = baseAgain("stack/other-root")
	mustRefuse(t, gh, MergePRGate{Policy: config.MergePRPolicy{SameParent: true}, Identifier: "ENG-3", Stack: &fakeStack{family: stackFamily}},
		MergePRReasonBaseNotAllowed)
}

// A glob's * stops at /, and an unknown base matches nothing.
func TestMergePRAllowedBasesFailsClosed(t *testing.T) {
	for _, base := range []string{"stack/a/b", "", "stacks/x", "main"} {
		gh := newRecordingGH(mergeTail(map[string]fakeGHResponse{
			stackViewKey:             stackView(base, ""),
			"pr checks 7 --required": checksPass,
		}, "pr merge 7 --squash"))
		mustRefuse(t, gh, MergePRGate{Policy: config.MergePRPolicy{AllowedBases: []string{"stack/*"}}}, MergePRReasonBaseNotAllowed)
	}
}

// The base is refused before the lane's head check can be satisfied and
// before the mergeable state is read: no other answer leads to a merge.
func TestMergePRAllowedBasesComesBeforeMergeableState(t *testing.T) {
	gh := newRecordingGH(map[string]fakeGHResponse{
		stackViewKey: {out: []byte(`{"labels":[],"mergeable":"CONFLICTING","mergeStateStatus":"DIRTY","state":"OPEN","baseRefName":"main"}`)},
	})
	mustRefuse(t, gh, MergePRGate{Policy: config.MergePRPolicy{AllowedBases: []string{"stack/*"}}}, MergePRReasonBaseNotAllowed)
}

// ── blockers_first ─────────────────────────────────────────────────────

func blockerLists(open, merged string) map[string]fakeGHResponse {
	return map[string]fakeGHResponse{
		"pr list --head=itervox/eng-2 --state open --json number,state,url,isCrossRepository --limit 1":     {out: []byte(open)},
		"pr list --head=itervox/eng-2 --state merged --json number,state,url,isCrossRepository --limit 100": {out: []byte(merged)},
	}
}

func withBase(m map[string]fakeGHResponse, base string) map[string]fakeGHResponse {
	m[stackViewKey] = stackView(base, "")
	m[stackViewOwnKey] = stackView(base, "")
	m["pr checks 7 --required"] = checksPass
	m[baseAgainKey] = baseAgain(base)
	return mergeTail(m, "pr merge 7 --squash")
}

var eng2 = MergeBlocker{Identifier: "ENG-2", Branches: []string{"itervox/eng-2"}, StateKnown: true}

// Acceptance 2: a layer whose blocker's pull request is open is refused;
// once it is merged, the layer merges.
func TestMergePRBlockersFirstWaitsForTheBlockersPullRequest(t *testing.T) {
	stack := &fakeStack{blockers: []MergeBlocker{eng2}}
	gate := MergePRGate{Policy: config.MergePRPolicy{BlockersFirst: true}, Identifier: "ENG-3", Stack: stack}

	gh := newRecordingGH(withBase(blockerLists(`[{"number":11,"state":"OPEN","url":"u11"}]`, `[]`), "stack/root"))
	reason := mustRefuse(t, gh, gate, MergePRReasonBlockerOpen)
	if reason != "blocker_open:ENG-2 #11" {
		t.Errorf("reason = %q; want blocker_open:ENG-2 #11", reason)
	}
	if !slices.Equal(stack.asked, []string{"blockers:ENG-3"}) {
		t.Errorf("asked %v; want the blockers of ENG-3", stack.asked)
	}

	gh = newRecordingGH(withBase(blockerLists(`[]`, `[{"number":11,"state":"MERGED","url":"u11","isCrossRepository":false}]`), "stack/root"))
	mustMerge(t, gh, gate)
}

// A merged pull request counts for a blocker only from this repository:
// a fork's PR merged from a head of the same name does not, nor does one
// whose repository gh did not report.
func TestMergePRBlockersFirstIgnoresForkMerges(t *testing.T) {
	gate := MergePRGate{Policy: config.MergePRPolicy{BlockersFirst: true}, Identifier: "ENG-3", Stack: &fakeStack{blockers: []MergeBlocker{eng2}}}
	for _, merged := range []string{
		`[{"number":11,"state":"MERGED","isCrossRepository":true}]`,
		`[{"number":11,"state":"MERGED"}]`,
	} {
		mustRefuse(t, newRecordingGH(withBase(blockerLists(`[]`, merged), "stack/root")), gate, MergePRReasonBlockerOpen)
	}
	// Among several, one from this repository is enough.
	mustMerge(t, newRecordingGH(withBase(blockerLists(`[]`,
		`[{"number":11,"state":"MERGED","isCrossRepository":true},{"number":12,"state":"MERGED","isCrossRepository":false}]`), "stack/root")), gate)
}

// A name the tracker gives for the blocker's branch (OpenBranches) is
// searched for an open pull request, which refuses, but a merged one there
// never allows; a cross-repository blocker refuses as unknown.
func TestMergePRBlockersFirstTrackerBranchNamesOnlyRefuse(t *testing.T) {
	b := eng2
	b.OpenBranches = []string{"eng-2-from-tracker"}
	gate := MergePRGate{Policy: config.MergePRPolicy{BlockersFirst: true}, Identifier: "ENG-3", Stack: &fakeStack{blockers: []MergeBlocker{b}}}
	trackerOpen := "pr list --head=eng-2-from-tracker --state open --json number,state,url,isCrossRepository --limit 1"

	m := withBase(blockerLists(`[]`, `[]`), "stack/root")
	m[trackerOpen] = fakeGHResponse{out: []byte(`[{"number":31,"state":"OPEN"}]`)}
	if r := mustRefuse(t, newRecordingGH(m), gate, MergePRReasonBlockerOpen); r != "blocker_open:ENG-2 #31" {
		t.Errorf("reason = %q", r)
	}

	m = withBase(blockerLists(`[]`, `[]`), "stack/root")
	m[trackerOpen] = fakeGHResponse{out: []byte(`[]`)}
	m["pr list --head=eng-2-from-tracker --state merged --json number,state,url,isCrossRepository --limit 100"] =
		fakeGHResponse{out: []byte(`[{"number":32,"state":"MERGED","isCrossRepository":false}]`)}
	gh := newRecordingGH(m)
	mustRefuse(t, gh, gate, MergePRReasonBlockerOpen)
	if gh.called("pr list --head=eng-2-from-tracker --state merged") {
		t.Errorf("searched a tracker-given branch name for a merged PR; calls %v", gh.calls)
	}

	// Even with branches, a done state and a merged PR, Unknown refuses.
	cross := MergeBlocker{Identifier: "x/y#4", Unknown: "is in another repository", Branches: []string{"itervox/eng-2"}, StateKnown: true, Terminal: true}
	gate.Stack = &fakeStack{blockers: []MergeBlocker{cross}}
	mustRefuse(t, newRecordingGH(withBase(blockerLists(`[]`, `[{"number":8,"state":"MERGED","isCrossRepository":false}]`), "stack/root")), gate,
		MergePRReasonBlockerUnknown)
}

// A managed pull request (one the blocker's runs recorded) counts too,
// whatever its branch: open refuses, merged allows.
func TestMergePRBlockersFirstReadsManagedPullRequests(t *testing.T) {
	b := eng2
	b.PRs = []MergeRecordedPR{{URL: "https://github.com/o/r/pull/12", Head: "itervox/eng-2"}}
	gate := MergePRGate{Policy: config.MergePRPolicy{BlockersFirst: true}, Identifier: "ENG-3", Stack: &fakeStack{blockers: []MergeBlocker{b}}}
	view := "pr view https://github.com/o/r/pull/12 --json number,state,url,isCrossRepository,headRefName"

	m := withBase(blockerLists(`[]`, `[]`), "stack/root")
	m[view] = fakeGHResponse{out: []byte(`{"number":12,"state":"OPEN"}`)}
	if r := mustRefuse(t, newRecordingGH(m), gate, MergePRReasonBlockerOpen); r != "blocker_open:ENG-2 #12" {
		t.Errorf("reason = %q", r)
	}

	m = withBase(blockerLists(`[]`, `[]`), "stack/root")
	m[view] = fakeGHResponse{out: []byte(`{"number":12,"state":"MERGED","url":"https://github.com/o/r/pull/12","isCrossRepository":false,"headRefName":"itervox/eng-2"}`)}
	mustMerge(t, newRecordingGH(m), gate)

	// Item 2: a daemon-opened PR merged from a fork, in another repository,
	// or whose repository gh did not report is unknown, never merged.
	// Each answer has the recorded head, so the check it names is what refuses.
	for _, ans := range []string{
		`{"number":12,"state":"MERGED","url":"https://github.com/o/r/pull/12","isCrossRepository":true,"headRefName":"itervox/eng-2"}`,
		`{"number":12,"state":"MERGED","url":"https://github.com/o/r/pull/12","headRefName":"itervox/eng-2"}`,
		`{"number":12,"state":"MERGED","url":"https://github.com/x/y/pull/12","isCrossRepository":false,"headRefName":"itervox/eng-2"}`,
		`{"number":12,"state":"MERGED","isCrossRepository":false,"headRefName":"itervox/eng-2"}`,
		// Item 2 (round 3): merged from another head than the one the daemon opened it on.
		`{"number":12,"state":"MERGED","url":"https://github.com/o/r/pull/12","isCrossRepository":false,"headRefName":"eng-2-agent"}`,
	} {
		m = withBase(blockerLists(`[]`, `[]`), "stack/root")
		m[view] = fakeGHResponse{out: []byte(ans)}
		mustRefuse(t, newRecordingGH(m), gate, MergePRReasonBlockerUnknown)
	}
	other := eng2
	other.PRs = []MergeRecordedPR{{URL: "https://github.com/x/y/pull/12", Head: "itervox/eng-2"}}
	otherView := "pr view https://github.com/x/y/pull/12 --json number,state,url,isCrossRepository,headRefName"
	gate.Stack = &fakeStack{blockers: []MergeBlocker{other}}
	m = withBase(blockerLists(`[]`, `[]`), "stack/root")
	// The recorded address is another repository's (gh's answer, even if it
	// named this one, does not make it ours).
	m[otherView] = fakeGHResponse{out: []byte(`{"number":12,"state":"MERGED","url":"https://github.com/o/r/pull/12","isCrossRepository":false,"headRefName":"itervox/eng-2"}`)}
	mustRefuse(t, newRecordingGH(m), gate, MergePRReasonBlockerUnknown)

	// A PR the daemon did not open (found in agent output or issue text):
	// open it refuses, merged it never counts.
	found := eng2
	found.Terminal = true // only the open PR can refuse
	found.OpenPRURLs = []string{"https://github.com/o/r/pull/12"}
	gate.Stack = &fakeStack{blockers: []MergeBlocker{found}}
	m = withBase(blockerLists(`[]`, `[]`), "stack/root")
	m[view] = fakeGHResponse{out: []byte(`{"number":12,"state":"OPEN","url":"https://github.com/o/r/pull/12","isCrossRepository":false}`)}
	mustRefuse(t, newRecordingGH(m), gate, MergePRReasonBlockerOpen)
	m = withBase(blockerLists(`[]`, `[]`), "stack/root")
	m[view] = fakeGHResponse{out: []byte(`{"number":12,"state":"MERGED","url":"https://github.com/o/r/pull/12","isCrossRepository":false,"headRefName":"itervox/eng-2"}`)}
	found.Terminal = false
	gate.Stack = &fakeStack{blockers: []MergeBlocker{found}}
	if r := mustRefuse(t, newRecordingGH(m), gate, MergePRReasonBlockerOpen); !strings.Contains(r, "no merged pull request") {
		t.Errorf("reason = %q; a found PR merged must not count", r)
	}
}

// A blocker with no pull request (or only closed ones) counts as open
// unless it is terminal.
func TestMergePRBlockersFirstBlockerWithoutPullRequest(t *testing.T) {
	notDone := eng2
	gate := MergePRGate{Policy: config.MergePRPolicy{BlockersFirst: true}, Identifier: "ENG-3", Stack: &fakeStack{blockers: []MergeBlocker{notDone}}}
	mustRefuse(t, newRecordingGH(withBase(blockerLists(`[]`, `[]`), "stack/root")), gate, MergePRReasonBlockerOpen)

	done := eng2
	done.Terminal = true
	gate.Stack = &fakeStack{blockers: []MergeBlocker{done}}
	mustMerge(t, newRecordingGH(withBase(blockerLists(`[]`, `[]`), "stack/root")), gate)

	// A closed, unmerged managed PR is no merged PR.
	closed := eng2
	closed.PRs = []MergeRecordedPR{{URL: "https://github.com/o/r/pull/13", Head: "itervox/eng-2"}}
	gate.Stack = &fakeStack{blockers: []MergeBlocker{closed}}
	m := withBase(blockerLists(`[]`, `[]`), "stack/root")
	m["pr view https://github.com/o/r/pull/13 --json number,state,url,isCrossRepository,headRefName"] = fakeGHResponse{out: []byte(`{"number":13,"state":"CLOSED"}`)}
	mustRefuse(t, newRecordingGH(m), gate, MergePRReasonBlockerOpen)
}

// Every read blockers_first needs fails closed.
func TestMergePRBlockersFirstFailsClosed(t *testing.T) {
	cases := map[string]struct {
		stack MergeStackReader
		ident string
		lists map[string]fakeGHResponse
		extra map[string]fakeGHResponse
	}{
		"no stack reader": {stack: nil, ident: "ENG-3", lists: blockerLists(`[]`, `[]`)},
		"no issue":        {stack: &fakeStack{}, ident: "", lists: blockerLists(`[]`, `[]`)},
		"blockers read":   {stack: &fakeStack{blockersErr: errors.New("tracker down")}, ident: "ENG-3", lists: blockerLists(`[]`, `[]`)},
		"blocker without id": {stack: &fakeStack{blockers: []MergeBlocker{{Branches: []string{"itervox/eng-2"}, StateKnown: true, Terminal: true}}}, ident: "ENG-3",
			lists: blockerLists(`[]`, `[]`)},
		"blocker without branch": {stack: &fakeStack{blockers: []MergeBlocker{{Identifier: "ENG-2", StateKnown: true, Terminal: true}}},
			ident: "ENG-3", lists: blockerLists(`[]`, `[]`)},
		"open list fails": {stack: &fakeStack{blockers: []MergeBlocker{eng2}}, ident: "ENG-3", lists: map[string]fakeGHResponse{
			"pr list --head=itervox/eng-2 --state open --json number,state,url,isCrossRepository --limit 1":     {err: errors.New("gh: 502")},
			"pr list --head=itervox/eng-2 --state merged --json number,state,url,isCrossRepository --limit 100": {out: []byte(`[{"number":8,"state":"MERGED","isCrossRepository":false}]`)}}},
		"merged list fails": {stack: &fakeStack{blockers: []MergeBlocker{eng2}}, ident: "ENG-3", lists: map[string]fakeGHResponse{
			"pr list --head=itervox/eng-2 --state open --json number,state,url,isCrossRepository --limit 1":     {out: []byte(`[]`)},
			"pr list --head=itervox/eng-2 --state merged --json number,state,url,isCrossRepository --limit 100": {out: []byte(`not json`)}}},
		"managed view fails": {stack: &fakeStack{blockers: []MergeBlocker{{Identifier: "ENG-2", Branches: []string{"itervox/eng-2"}, StateKnown: true, Terminal: true, PRs: []MergeRecordedPR{{URL: "https://github.com/o/r/pull/9", Head: "itervox/eng-2"}}}}},
			ident: "ENG-3", lists: blockerLists(`[]`, `[{"number":8,"state":"MERGED","isCrossRepository":false}]`), extra: map[string]fakeGHResponse{
				"pr view https://github.com/o/r/pull/9 --json number,state,url,isCrossRepository,headRefName": {err: errors.New("gh: 404")}}},
		"managed state odd": {stack: &fakeStack{blockers: []MergeBlocker{{Identifier: "ENG-2", Branches: []string{"itervox/eng-2"}, StateKnown: true, Terminal: true, PRs: []MergeRecordedPR{{URL: "https://github.com/o/r/pull/9", Head: "itervox/eng-2"}}}}},
			ident: "ENG-3", lists: blockerLists(`[]`, `[{"number":8,"state":"MERGED","isCrossRepository":false}]`), extra: map[string]fakeGHResponse{
				"pr view https://github.com/o/r/pull/9 --json number,state,url,isCrossRepository,headRefName": {out: []byte(`{"number":9,"state":""}`)}}},
		"managed address not a URL": {stack: &fakeStack{blockers: []MergeBlocker{{Identifier: "ENG-2", Branches: []string{"itervox/eng-2"}, StateKnown: true, Terminal: true, PRs: []MergeRecordedPR{{URL: "--repo=x/y", Head: "itervox/eng-2"}}}}},
			ident: "ENG-3", lists: blockerLists(`[]`, `[{"number":8,"state":"MERGED","isCrossRepository":false}]`), extra: map[string]fakeGHResponse{
				"pr view --repo=x/y --json number,state,url,isCrossRepository,headRefName": {out: []byte(`{"number":9,"state":"MERGED"}`)}}},
		"blocker state unknown": {stack: &fakeStack{blockers: []MergeBlocker{{Identifier: "ENG-2", Branches: []string{"itervox/eng-2"}}}},
			ident: "ENG-3", lists: blockerLists(`[]`, `[]`)},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			m := withBase(c.lists, "stack/root")
			for k, v := range c.extra {
				m[k] = v
			}
			gate := MergePRGate{Policy: config.MergePRPolicy{BlockersFirst: true}, Identifier: c.ident, Stack: c.stack}
			mustRefuse(t, newRecordingGH(m), gate, MergePRReasonBlockerUnknown)
		})
	}
}

// ── same_parent ────────────────────────────────────────────────────────

var stackFamily = MergeFamily{Parent: "ENG-1", Branches: []string{"eng-1-epic", "stack/root", "itervox/eng-2"}}

// Acceptance 3: a layer whose base is the branch of an issue under
// another parent is refused; under its own parent it merges.
func TestMergePRSameParentRefusesAnotherParentsBranch(t *testing.T) {
	stack := &fakeStack{family: stackFamily}
	gate := MergePRGate{Policy: config.MergePRPolicy{SameParent: true}, Identifier: "ENG-3", Stack: stack}
	reason := mustRefuse(t, newRecordingGH(withBase(map[string]fakeGHResponse{}, "stack/other-root")), gate, MergePRReasonBaseOutsideParent)
	if !strings.HasPrefix(reason, "base_outside_parent:stack/other-root") {
		t.Errorf("reason = %q", reason)
	}
	if !slices.Equal(stack.asked, []string{"family:ENG-3"}) {
		t.Errorf("asked %v", stack.asked)
	}
	mustMerge(t, newRecordingGH(withBase(map[string]fakeGHResponse{}, "stack/root")), gate)
}

func TestMergePRSameParentFailsClosed(t *testing.T) {
	cases := map[string]struct {
		stack  MergeStackReader
		ident  string
		base   string
		prefix string
	}{
		"no parent": {stack: &fakeStack{family: MergeFamily{}}, ident: "ENG-3", base: "stack/root", prefix: MergePRReasonBaseOutsideParent},
		"no parent, yet branches": {stack: &fakeStack{family: MergeFamily{Branches: []string{"stack/root"}}}, ident: "ENG-3", base: "stack/root",
			prefix: MergePRReasonBaseOutsideParent},
		"family read":     {stack: &fakeStack{familyErr: errors.New("tracker down")}, ident: "ENG-3", base: "stack/root", prefix: MergePRReasonParentUnknown},
		"no stack reader": {stack: nil, ident: "ENG-3", base: "stack/root", prefix: MergePRReasonParentUnknown},
		"no issue":        {stack: &fakeStack{family: stackFamily}, ident: "", base: "stack/root", prefix: MergePRReasonParentUnknown},
		"unknown base":    {stack: &fakeStack{family: stackFamily}, ident: "ENG-3", base: "", prefix: MergePRReasonBaseOutsideParent},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			gate := MergePRGate{Policy: config.MergePRPolicy{SameParent: true}, Identifier: c.ident, Stack: c.stack}
			mustRefuse(t, newRecordingGH(withBase(map[string]fakeGHResponse{}, c.base)), gate, c.prefix)
		})
	}
}

// ── the pull request is the issue's ───────────────────────────────────

// The request names any PR number: with blockers_first or same_parent on,
// a pull request that is not the asking issue's is refused, since that
// issue's blockers and parent say nothing about it.
func TestMergePRStackConditionsNeedTheIssuesOwnPullRequest(t *testing.T) {
	for _, p := range []config.MergePRPolicy{{BlockersFirst: true}, {SameParent: true}} {
		other := &fakeStack{family: stackFamily, own: &MergeOwn{Branches: []string{"itervox/eng-4"}, PRs: []MergeRecordedPR{{URL: "https://github.com/o/r/pull/8", Head: "itervox/eng-3"}}}}
		gate := MergePRGate{Policy: p, Identifier: "ENG-4", Stack: other}
		mustRefuse(t, newRecordingGH(withBase(blockerLists(`[]`, `[]`), "stack/root")), gate, MergePRReasonNotIssuesPR)
		if len(other.asked) != 0 {
			t.Errorf("asked %v after refusing a foreign pull request", other.asked)
		}

		gate.Stack = &fakeStack{family: stackFamily, ownErr: errors.New("tracker down")}
		mustRefuse(t, newRecordingGH(withBase(blockerLists(`[]`, `[]`), "stack/root")), gate, MergePRReasonNotIssuesPR)

		gate.Stack = &fakeStack{family: stackFamily, own: &MergeOwn{}}
		mustRefuse(t, newRecordingGH(withBase(blockerLists(`[]`, `[]`), "stack/root")), gate, MergePRReasonNotIssuesPR)
		// No head, no branch: nothing matches.
		m := withBase(blockerLists(`[]`, `[]`), "stack/root")
		m[stackViewOwnKey] = fakeGHResponse{out: []byte(`{"labels":[],"mergeable":"MERGEABLE","mergeStateStatus":"CLEAN","state":"OPEN","baseRefName":"stack/root","headRefName":"","isCrossRepository":false}`)}
		mustRefuse(t, newRecordingGH(m), gate, MergePRReasonNotIssuesPR)
	}
	done := eng2
	done.Terminal = true
	policy := config.MergePRPolicy{BlockersFirst: true, SameParent: true}
	// Recorded by the issue's runs: its own, whatever its head.
	gate := MergePRGate{Policy: policy, Identifier: "ENG-3", Stack: &fakeStack{family: stackFamily, blockers: []MergeBlocker{done},
		own: &MergeOwn{Branches: []string{"itervox/eng-x"}, PRs: []MergeRecordedPR{{URL: "https://github.com/o/r/pull/7", Head: "itervox/eng-3"}}}}}
	mustMerge(t, newRecordingGH(withBase(blockerLists(`[]`, `[]`), "stack/root")), gate)
	// A stack split's lower branch is the issue's too.
	gate.Stack = &fakeStack{family: stackFamily, blockers: []MergeBlocker{done}, own: &MergeOwn{Branches: []string{"itervox/eng"}}}
	m := withBase(blockerLists(`[]`, `[]`), "stack/root")
	v := stackView("stack/root", "")
	m[stackViewOwnKey] = fakeGHResponse{out: []byte(strings.Replace(string(v.out), `"itervox/eng-3"`, `"itervox/eng-code"`, 1))}
	mustMerge(t, newRecordingGH(m), gate)
}

// S3: the branch match is for this repository's heads only. A fork's
// pull request whose head has the issue's branch name is not the issue's,
// nor is one whose repository gh did not report; a recorded URL still is.
func TestMergePROwnBranchMatchRefusesForkHeads(t *testing.T) {
	done := eng2
	done.Terminal = true
	gate := MergePRGate{Policy: config.MergePRPolicy{BlockersFirst: true}, Identifier: "ENG-3", Stack: &fakeStack{blockers: []MergeBlocker{done}}}
	for _, cross := range []string{`"isCrossRepository":true`, `"isCrossRepository":null`, `"x":1`} {
		m := withBase(blockerLists(`[]`, `[]`), "stack/root")
		m[stackViewOwnKey] = fakeGHResponse{out: []byte(`{"labels":[],"mergeable":"MERGEABLE","mergeStateStatus":"CLEAN","state":"OPEN","url":"https://github.com/o/r/pull/7","baseRefName":"stack/root","headRefName":"itervox/eng-3",` + cross + `}`)}
		mustRefuse(t, newRecordingGH(m), gate, MergePRReasonNotIssuesPR)
	}
	gate.Stack = &fakeStack{blockers: []MergeBlocker{done}, own: &MergeOwn{Branches: []string{"itervox/eng-3"}, PRs: []MergeRecordedPR{{URL: "https://github.com/o/r/pull/7", Head: "itervox/eng-3"}}}}
	m := withBase(blockerLists(`[]`, `[]`), "stack/root")
	// Item 3: a daemon-opened URL does not excuse a fork's head either.
	m[stackViewOwnKey] = fakeGHResponse{out: []byte(`{"labels":[],"mergeable":"MERGEABLE","mergeStateStatus":"CLEAN","state":"OPEN","url":"https://github.com/o/r/pull/7","baseRefName":"stack/root","headRefName":"itervox/eng-3","isCrossRepository":true}`)}
	mustRefuse(t, newRecordingGH(m), gate, MergePRReasonNotIssuesPR)
	// A daemon-opened URL whose head is no longer the one it was opened on is not.
	gate.Stack = &fakeStack{blockers: []MergeBlocker{done}, own: &MergeOwn{Branches: []string{"itervox/eng-x"},
		PRs: []MergeRecordedPR{{URL: "https://github.com/o/r/pull/7", Head: "itervox/eng-other"}}}}
	mustRefuse(t, newRecordingGH(withBase(blockerLists(`[]`, `[]`), "stack/root")), gate, MergePRReasonNotIssuesPR)
	// A daemon-opened URL on this repository's head of another name is the issue's.
	gate.Stack = &fakeStack{blockers: []MergeBlocker{done}, own: &MergeOwn{Branches: []string{"itervox/eng-x"}, PRs: []MergeRecordedPR{{URL: "https://github.com/o/r/pull/7", Head: "itervox/eng-3"}}}}
	m = withBase(blockerLists(`[]`, `[]`), "stack/root")
	mustMerge(t, newRecordingGH(m), gate)
}

// ── required_checks ────────────────────────────────────────────────────

func checkRunsKey(sha string, page int) string {
	return "api repos/{owner}/{repo}/commits/" + sha + "/check-runs?filter=latest&per_page=100&page=" + string(rune('0'+page))
}

func statusKey(sha string, page int) string {
	return "api repos/{owner}/{repo}/commits/" + sha + "/status?per_page=100&page=" + string(rune('0'+page))
}

func runsJSON(sha string, runs ...[3]string) fakeGHResponse {
	list := []map[string]any{}
	for _, r := range runs {
		list = append(list, map[string]any{"name": r[0], "status": r[1], "conclusion": r[2], "head_sha": sha})
	}
	b, _ := json.Marshal(map[string]any{"total_count": len(list), "check_runs": list})
	return fakeGHResponse{out: b}
}

func statusJSON(sha string, st ...[2]string) fakeGHResponse {
	list := []map[string]any{}
	for _, s := range st {
		list = append(list, map[string]any{"context": s[0], "state": s[1]})
	}
	b, _ := json.Marshal(map[string]any{"sha": sha, "total_count": len(list), "statuses": list})
	return fakeGHResponse{out: b}
}

// namedChecks is an unprotected base whose head is head, with the given
// check answers.
func namedChecks(head string, answers map[string]fakeGHResponse) map[string]fakeGHResponse {
	m := map[string]fakeGHResponse{
		stackViewHeadKey:         stackView("stack/root", head),
		stackViewHeadOwnKey:      stackView("stack/root", head),
		"pr checks 7 --required": checksUnprotectd,
		baseAgainKey:             baseAgain("stack/root"),
	}
	for k, v := range answers {
		m[k] = v
	}
	return mergeTail(m, "pr merge 7 --squash --match-head-commit "+head)
}

var buildLint = config.MergePRPolicy{RequiredChecks: []string{"build", "lint"}}

// Acceptance 4: with required_checks and an unprotected base, the merge
// waits for the named checks (pending or failing refuses) and merges when
// they pass, without allow_unchecked_merge.
func TestMergePRNamedChecksWaitAndThenMerge(t *testing.T) {
	gate := MergePRGate{Policy: buildLint}

	pending := namedChecks(stackHead, map[string]fakeGHResponse{
		checkRunsKey(stackHead, 1): runsJSON(stackHead, [3]string{"build", "in_progress", ""}),
		statusKey(stackHead, 1):    statusJSON(stackHead, [2]string{"lint", "success"}),
	})
	if r := mustRefuse(t, newRecordingGH(pending), gate, MergePRReasonChecksPending); !strings.Contains(r, "build") {
		t.Errorf("reason = %q; want it to name build", r)
	}

	failing := namedChecks(stackHead, map[string]fakeGHResponse{
		checkRunsKey(stackHead, 1): runsJSON(stackHead, [3]string{"build", "completed", "success"}, [3]string{"lint", "completed", "failure"}),
		statusKey(stackHead, 1):    statusJSON(stackHead),
	})
	if r := mustRefuse(t, newRecordingGH(failing), gate, MergePRReasonChecksFailed); !strings.Contains(r, "lint (failure)") {
		t.Errorf("reason = %q; want lint (failure)", r)
	}

	statusFailing := namedChecks(stackHead, map[string]fakeGHResponse{
		checkRunsKey(stackHead, 1): runsJSON(stackHead, [3]string{"build", "completed", "success"}),
		statusKey(stackHead, 1):    statusJSON(stackHead, [2]string{"lint", "error"}),
	})
	mustRefuse(t, newRecordingGH(statusFailing), gate, MergePRReasonChecksFailed)

	passing := namedChecks(stackHead, map[string]fakeGHResponse{
		checkRunsKey(stackHead, 1): runsJSON(stackHead, [3]string{"build", "completed", "success"}, [3]string{"other", "completed", "failure"}),
		statusKey(stackHead, 1):    statusJSON(stackHead, [2]string{"lint", "success"}),
	})
	gh := newRecordingGH(passing)
	mustMerge(t, gh, gate) // AllowUnchecked is false
	if !gh.called("pr merge 7 --squash --match-head-commit " + stackHead) {
		t.Errorf("the merge must insist on the head the checks were read for; calls %v", gh.calls)
	}
}

// A named check that was never reported has not passed.
func TestMergePRNamedCheckMissingIsNotPassed(t *testing.T) {
	m := namedChecks(stackHead, map[string]fakeGHResponse{
		checkRunsKey(stackHead, 1): runsJSON(stackHead, [3]string{"build", "completed", "success"}),
		statusKey(stackHead, 1):    statusJSON(stackHead),
	})
	r := mustRefuse(t, newRecordingGH(m), MergePRGate{Policy: buildLint}, MergePRReasonChecksPending)
	if !strings.Contains(r, "lint (not reported)") {
		t.Errorf("reason = %q; want lint (not reported)", r)
	}
}

// Stale head: the checks are read for the head the PR has now, never an
// earlier one. Passing results on the old head do not count.
func TestMergePRNamedChecksReadTheCurrentHead(t *testing.T) {
	m := namedChecks(stackHead, map[string]fakeGHResponse{
		checkRunsKey(stackStaleHead, 1): runsJSON(stackStaleHead, [3]string{"build", "completed", "success"}, [3]string{"lint", "completed", "success"}),
		statusKey(stackStaleHead, 1):    statusJSON(stackStaleHead),
		checkRunsKey(stackHead, 1):      runsJSON(stackHead),
		statusKey(stackHead, 1):         statusJSON(stackHead),
	})
	gh := newRecordingGH(m)
	mustRefuse(t, gh, MergePRGate{Policy: buildLint}, MergePRReasonChecksPending)
	if !gh.called(checkRunsKey(stackHead, 1)) || !gh.called(statusKey(stackHead, 1)) {
		t.Errorf("the checks were not read for the head the view returned; calls %v", gh.calls)
	}

	// The stale head reaching the gate (a lane pinned an earlier head):
	// refused before any check is read, so its passing results never count.
	gh = newRecordingGH(m)
	mustRefuse(t, gh, MergePRGate{Policy: buildLint, MatchHeadCommit: stackStaleHead}, MergePRReasonHeadMoved)
	if gh.called("api repos/") {
		t.Errorf("checks read for a stale head; calls %v", gh.calls)
	}

	// An answer about another commit (the head moved under the read) is
	// not an answer.
	m = namedChecks(stackHead, map[string]fakeGHResponse{
		checkRunsKey(stackHead, 1): runsJSON(stackStaleHead, [3]string{"build", "completed", "success"}, [3]string{"lint", "completed", "success"}),
		statusKey(stackHead, 1):    statusJSON(stackHead),
	})
	mustRefuse(t, newRecordingGH(m), MergePRGate{Policy: buildLint}, MergePRReasonChecksUnknown)
	m = namedChecks(stackHead, map[string]fakeGHResponse{
		checkRunsKey(stackHead, 1): runsJSON(stackHead, [3]string{"build", "completed", "success"}, [3]string{"lint", "completed", "success"}),
		statusKey(stackHead, 1):    statusJSON(stackStaleHead),
	})
	mustRefuse(t, newRecordingGH(m), MergePRGate{Policy: buildLint}, MergePRReasonChecksUnknown)
}

func TestMergePRNamedChecksFailClosed(t *testing.T) {
	ok := map[string]fakeGHResponse{
		checkRunsKey(stackHead, 1): runsJSON(stackHead, [3]string{"build", "completed", "success"}, [3]string{"lint", "completed", "success"}),
		statusKey(stackHead, 1):    statusJSON(stackHead),
	}
	with := func(k string, v fakeGHResponse) map[string]fakeGHResponse {
		m := map[string]fakeGHResponse{}
		for kk, vv := range ok {
			m[kk] = vv
		}
		m[k] = v
		return m
	}
	cases := map[string]struct {
		head    string
		answers map[string]fakeGHResponse
		prefix  string
	}{
		"no head": {head: "", answers: ok, prefix: MergePRReasonChecksUnknown},
		"odd head": {head: "abc/../x", answers: map[string]fakeGHResponse{
			checkRunsKey("abc/../x", 1): runsJSON("abc/../x", [3]string{"build", "completed", "success"}, [3]string{"lint", "completed", "success"}),
			statusKey("abc/../x", 1):    statusJSON("abc/../x"),
		}, prefix: MergePRReasonChecksUnknown},
		"check runs fail":      {head: stackHead, answers: with(checkRunsKey(stackHead, 1), fakeGHResponse{err: errors.New("gh: 502")}), prefix: MergePRReasonChecksUnknown},
		"statuses fail":        {head: stackHead, answers: with(statusKey(stackHead, 1), fakeGHResponse{err: errors.New("gh: 502")}), prefix: MergePRReasonChecksUnknown},
		"check runs no total":  {head: stackHead, answers: with(checkRunsKey(stackHead, 1), fakeGHResponse{out: []byte(`{"check_runs":[]}`)}), prefix: MergePRReasonChecksUnknown},
		"statuses not json":    {head: stackHead, answers: with(statusKey(stackHead, 1), fakeGHResponse{out: []byte(`<html>`)}), prefix: MergePRReasonChecksUnknown},
		"check runs not json":  {head: stackHead, answers: with(checkRunsKey(stackHead, 1), fakeGHResponse{out: []byte(`<html>`)}), prefix: MergePRReasonChecksUnknown},
		"check runs truncated": {head: stackHead, answers: with(checkRunsKey(stackHead, 1), fakeGHResponse{out: []byte(`{"total_count":150,"check_runs":[]}`)}), prefix: MergePRReasonChecksUnknown},
		"no conclusion": {head: stackHead, answers: with(checkRunsKey(stackHead, 1),
			runsJSON(stackHead, [3]string{"build", "completed", ""}, [3]string{"lint", "completed", "success"})), prefix: MergePRReasonChecksFailed},
		"neutral is not success": {head: stackHead, answers: with(checkRunsKey(stackHead, 1),
			runsJSON(stackHead, [3]string{"build", "completed", "neutral"}, [3]string{"lint", "completed", "skipped"})), prefix: MergePRReasonChecksFailed},
		"status pending":   {head: stackHead, answers: with(statusKey(stackHead, 1), statusJSON(stackHead, [2]string{"build", "pending"})), prefix: MergePRReasonChecksPending},
		"odd status state": {head: stackHead, answers: with(statusKey(stackHead, 1), statusJSON(stackHead, [2]string{"build", ""})), prefix: MergePRReasonChecksFailed},
		"one of two runs failed": {head: stackHead, answers: with(checkRunsKey(stackHead, 1),
			runsJSON(stackHead, [3]string{"build", "completed", "success"}, [3]string{"build", "completed", "failure"}, [3]string{"lint", "completed", "success"})), prefix: MergePRReasonChecksFailed},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			r := mustRefuse(t, newRecordingGH(namedChecks(c.head, c.answers)), MergePRGate{Policy: buildLint}, c.prefix)
			switch {
			case strings.HasSuffix(name, "not json") && !strings.Contains(r, "invalid character"):
				t.Errorf("reason %q drops the decode error", r)
			case strings.HasSuffix(name, "no total") && !strings.Contains(r, "total_count"):
				t.Errorf("reason %q does not say total_count is missing", r)
			}
		})
	}
}

// The check-runs answer is read page by page until it holds total_count.
func TestMergePRNamedChecksReadEveryPage(t *testing.T) {
	first := []map[string]any{}
	for i := 0; i < 100; i++ {
		first = append(first, map[string]any{"name": "other", "status": "completed", "conclusion": "success", "head_sha": stackHead})
	}
	b1, _ := json.Marshal(map[string]any{"total_count": 102, "check_runs": first})
	b2, _ := json.Marshal(map[string]any{"total_count": 102, "check_runs": []map[string]any{
		{"name": "build", "status": "completed", "conclusion": "success", "head_sha": stackHead},
		{"name": "lint", "status": "completed", "conclusion": "success", "head_sha": stackHead},
	}})
	m := namedChecks(stackHead, map[string]fakeGHResponse{
		checkRunsKey(stackHead, 1): {out: b1},
		checkRunsKey(stackHead, 2): {out: b2},
		statusKey(stackHead, 1):    statusJSON(stackHead),
	})
	mustMerge(t, newRecordingGH(m), MergePRGate{Policy: buildLint})
}

// A base with branch-protection checks keeps today's behaviour: the named
// checks are not read, and the merge does not pin the head.
func TestMergePRNamedChecksOnlyStandInForMissingRequiredChecks(t *testing.T) {
	m := mergeTail(map[string]fakeGHResponse{
		stackViewHeadKey:         stackView("stack/root", stackHead),
		"pr checks 7 --required": checksPass,
	}, "pr merge 7 --squash")
	gh := newRecordingGH(m)
	mustMerge(t, gh, MergePRGate{Policy: buildLint})
	if gh.called("api repos/") {
		t.Errorf("named checks read on a protected base; calls %v", gh.calls)
	}

	// Failing required checks are still checks_failed.
	m = map[string]fakeGHResponse{
		stackViewHeadKey:         stackView("stack/root", stackHead),
		"pr checks 7 --required": {out: []byte("X build failing\n"), err: errors.New("exit status 8")},
	}
	mustRefuse(t, newRecordingGH(m), MergePRGate{Policy: buildLint}, MergePRReasonChecksFailed)
}

// An empty list keeps the unarmed_gate refusal.
func TestMergePRNoNamedChecksKeepsUnarmedGate(t *testing.T) {
	m := map[string]fakeGHResponse{
		stackViewKey:             stackView("stack/root", ""),
		"pr checks 7 --required": checksUnprotectd,
	}
	mustRefuse(t, newRecordingGH(m), MergePRGate{Policy: config.MergePRPolicy{AllowedBases: []string{"stack/*"}}}, MergePRReasonUnarmedGate)
}

// A lane-pinned head that the pull request has moved past is refused
// before any check is read.
func TestMergePRNamedChecksStaleLaneHeadIsRefused(t *testing.T) {
	gh := newRecordingGH(namedChecks(stackHead, map[string]fakeGHResponse{}))
	mustRefuse(t, gh, MergePRGate{Policy: buildLint, MatchHeadCommit: stackStaleHead}, MergePRReasonHeadMoved)
	if gh.called("api repos/") {
		t.Errorf("checks read for a moved head; calls %v", gh.calls)
	}
}

// A push after the checks were read: GitHub refuses the merge pinned to
// the checked head, and merge_pr reports the failure, never a merge.
func TestMergePRNamedChecksHeadMovedAfterTheRead(t *testing.T) {
	m := namedChecks(stackHead, map[string]fakeGHResponse{
		checkRunsKey(stackHead, 1): runsJSON(stackHead, [3]string{"build", "completed", "success"}, [3]string{"lint", "completed", "success"}),
		statusKey(stackHead, 1):    statusJSON(stackHead),
	})
	m["pr merge 7 --squash --match-head-commit "+stackHead] = fakeGHResponse{out: []byte("Head branch was modified"), err: errors.New("exit status 1")}
	gh := newRecordingGH(m)
	res, err := MergePRGate{Strategy: "squash", Policy: buildLint, GH: gh.run}.MergeResult(context.Background(), 7)
	if err == nil || res.Commit != "" {
		t.Fatalf("result %+v err %v; want the merge failure", res, err)
	}
	if gh.called("pr view 7 --json mergeCommit") {
		t.Errorf("read a merge commit after a refused merge; calls %v", gh.calls)
	}
}

// ── none set ───────────────────────────────────────────────────────────

// Acceptance 5: with none of the keys set, merge_pr makes exactly the
// calls it made before #398, and asks no stack reader.
func TestMergePRPolicyUnsetBehavesAsBefore(t *testing.T) {
	stack := &fakeStack{blockersErr: errors.New("must not be asked"), familyErr: errors.New("must not be asked"), ownErr: errors.New("must not be asked")}
	gh := newRecordingGH(mergeTail(map[string]fakeGHResponse{
		stackViewKey:             stackView("main", ""),
		"pr checks 7 --required": checksPass,
	}, "pr merge 7 --squash"))
	mustMerge(t, gh, MergePRGate{Identifier: "ENG-3", Stack: stack})
	want := []string{
		stackViewKey,
		"pr checks 7 --required",
		"pr merge 7 --squash",
		"pr view 7 --json mergeCommit",
		"pr view 7 --json headRefName",
		"api -X DELETE repos/{owner}/{repo}/git/refs/heads/itervox/eng-3",
	}
	if !slices.Equal(gh.calls, want) {
		t.Errorf("calls = %v\nwant    %v", gh.calls, want)
	}
	if len(stack.asked) != 0 || stack.ownAsked != 0 {
		t.Errorf("stack reader asked %v with no key set", stack.asked)
	}

	// The unarmed gate is unchanged too.
	m := map[string]fakeGHResponse{stackViewKey: stackView("main", ""), "pr checks 7 --required": checksUnprotectd}
	mustRefuse(t, newRecordingGH(m), MergePRGate{}, MergePRReasonUnarmedGate)
}

// ── through the route ──────────────────────────────────────────────────

// stackClient is a FuncClient that reads stacks.
type stackClient struct {
	*FuncClient
	*fakeStack
}

// The handler hands the issue and the client's stack reader to the gate:
// a layer whose blocker's pull request is open answers 409 merge_blocked.
func TestHandleAgentMergePRAppliesTheMergePRPolicy(t *testing.T) {
	store := agentactions.NewStore()
	token, err := store.Issue("ENG-3", "run-1", []string{config.AgentActionMergePR}, "", time.Minute)
	if err != nil {
		t.Fatalf("issue token: %v", err)
	}
	stack := &fakeStack{blockers: []MergeBlocker{eng2}, family: stackFamily}
	s := newMergeTestServer(t, Config{
		ActionTokenStore: store,
		Client:           stackClient{FuncClient: &FuncClient{}, fakeStack: stack},
		MergePR: config.MergePRPolicy{AllowedBases: []string{"stack/*"}, BlockersFirst: true, SameParent: true,
			RequiredChecks: []string{"build"}},
	})
	gh := newRecordingGH(namedChecks(stackHead, blockerLists(`[{"number":11,"state":"OPEN"}]`, `[]`)))
	s.ghRun = gh.run

	post := func() *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/agent-actions/ENG-3/merge_pr", strings.NewReader(`{"pr":7}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		s.ServeHTTP(w, req)
		return w
	}
	w := post()
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "blocker_open:ENG-2 #11") {
		t.Fatalf("status %d body %s; want 409 blocker_open", w.Code, w.Body.String())
	}
	if gh.merged() {
		t.Fatal("merged although refused")
	}
	if !slices.Equal(stack.asked, []string{"family:ENG-3", "blockers:ENG-3"}) {
		t.Errorf("asked %v", stack.asked)
	}

	// Blocker merged, build passed on the head: the layer merges.
	answers := blockerLists(`[]`, `[{"number":11,"state":"MERGED","isCrossRepository":false}]`)
	answers[checkRunsKey(stackHead, 1)] = runsJSON(stackHead, [3]string{"build", "completed", "success"})
	answers[statusKey(stackHead, 1)] = statusJSON(stackHead)
	gh = newRecordingGH(namedChecks(stackHead, answers))
	s.ghRun = gh.run
	if w := post(); w.Code != http.StatusOK {
		t.Fatalf("status %d body %s; want 200", w.Code, w.Body.String())
	}
	if !gh.called("pr merge 7 --squash --match-head-commit " + stackHead) {
		t.Errorf("calls %v", gh.calls)
	}
}
