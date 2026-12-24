package orchestrator

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/vnovick/itervox/internal/agent"
	"github.com/vnovick/itervox/internal/logging"
	"github.com/vnovick/itervox/internal/metrics"
	"github.com/vnovick/itervox/internal/tracker"
)

// Needs-person items (#389, #387): something that waits on a person
// without pausing its issue. The issue stays eligible to run; dispatch never
// reads these items. Two sources: a PR lane's round cap
// (needsPersonSourcePRLaneCap), with a sentence the daemon writes itself;
// and a run's output (needsPersonSourceRunOutput, #387), the
// <!-- itervox:needs-person kind="..." --> marker parsed strictly by
// agent.ParseNeedsPersonMarkers on the worker (kind checked against
// needs_person.kinds, text bounded and redacted) and carried by the run's
// exit (RunEntry.NeedsPerson). State.NeedsPerson is event-loop state:
// raised by raiseNeedsPerson (deduplicated by key), cleared by a new head
// on the pull request (a PR lane's, a later run's exit, a pr_synchronized
// event) or the issue turning terminal; bounded (maxNeedsPersonItems) and
// persisted to needs_person.json by the ledger writer. A dismissal
// (EventDismissNeedsPerson) or an answer (EventAnswerNeedsPerson, which
// also posts the answer on the issue) hides the item but keeps it
// (DismissedAt / AnsweredAt), so the same item is not raised again for that
// head.

// EventDismissNeedsPerson clears one needs-person item: Identifier is the
// issue, Message the item's key. Sent by DismissNeedsPerson.
const EventDismissNeedsPerson EventType = "DismissNeedsPerson"

// EventAnswerNeedsPerson answers one needs-person item (#387): Identifier
// is the issue, NeedsPersonKey the item's key, Message the answer. Sent by
// AnswerNeedsPerson.
const EventAnswerNeedsPerson EventType = "AnswerNeedsPerson"

// EventNeedsPersonAnswerPosted nudges the loop to settle the direct sink's
// answer outcomes waiting in its mailbox (#387). An event that names an
// item (NeedsPersonKey, Message the answer, Error the post's failure) is
// settled as such too.
const EventNeedsPersonAnswerPosted EventType = "NeedsPersonAnswerPosted"

// FeedNeedsPerson is the feed event of a new needs-person item: the issue,
// the run, the item's kind, pull request and whom the kind is for
// (needs_person.kinds). Never the item's text.
const FeedNeedsPerson = "needs_person"

// needsPersonSourcePRLaneCap marks an item a PR lane's round cap raised.
const needsPersonSourcePRLaneCap = "pr_lane_cap"

// needsPersonSourceRunOutput marks an item a run's output raised with the
// needs-person marker (#387).
const needsPersonSourceRunOutput = "run_output"

// needsPersonAnswerMaxBytes bounds an answer to a needs-person item.
const needsPersonAnswerMaxBytes = 8000

// needsPersonQuoteMaxRunes bounds the item's text quoted above an answer.
const needsPersonQuoteMaxRunes = 500

// maxNeedsPersonItems bounds State.NeedsPerson; past it the oldest go.
const maxNeedsPersonItems = 200

// needsPersonKindMaxRunes caps an item's kind (a check name can be long).
const needsPersonKindMaxRunes = 64

// ErrNeedsPersonNotFound is returned by DismissNeedsPerson when the issue
// has no needs-person item with that key.
var ErrNeedsPersonNotFound = errors.New("orchestrator: no such needs-person item")

// ErrNeedsPersonAnswerPending is returned by AnswerNeedsPerson while the
// item's previous answer is being posted.
var ErrNeedsPersonAnswerPending = errors.New("orchestrator: the needs-person item's answer is being posted")

// ErrNeedsPersonAnswer is returned by AnswerNeedsPerson for an empty answer
// or one longer than needsPersonAnswerMaxBytes.
var ErrNeedsPersonAnswer = fmt.Errorf("orchestrator: a needs-person answer must be 1 to %d bytes", needsPersonAnswerMaxBytes)

// NeedsPersonItem is one item that waits on a person (State.NeedsPerson).
type NeedsPersonItem struct {
	// Key is needsPersonKey(Identifier, Kind, Text, HeadSHA): the item's
	// identity and its dismiss handle.
	Key        string `json:"key"`
	IssueID    string `json:"issue_id,omitempty"`
	Identifier string `json:"identifier"`
	// Kind is what the item is about: for a round cap, the capped kind;
	// for a run's marker, its kind (#387).
	Kind string `json:"kind"`
	// Text is the daemon's sentence for a person, or the run's marker text
	// (bounded, redacted).
	Text string `json:"text"`
	// RunID is the run whose output raised the item (#387); empty for a
	// round cap.
	RunID string `json:"run_id,omitempty"`
	// PRURL / HeadSHA name the pull request and head the item is about.
	PRURL    string    `json:"pr_url,omitempty"`
	HeadSHA  string    `json:"head_sha,omitempty"`
	RaisedAt time.Time `json:"raised_at"`
	// Source is what raised the item ("pr_lane_cap", "run_output").
	Source string `json:"source"`
	// DismissedAt is when a person dismissed the item. A dismissed item is
	// shown nowhere, but stays until a new head or the issue's terminal
	// state clears it, so raising it again adds nothing.
	DismissedAt time.Time `json:"dismissed_at,omitzero"`
	// AnsweredAt is when a person's answer was posted on the issue (#387);
	// like a dismissed item, an answered one is shown nowhere but still
	// dedupes.
	AnsweredAt time.Time `json:"answered_at,omitzero"`
	// Answer is a person's answer not posted yet (AnswerPending: being
	// posted) or whose post failed (AnswerError says why); kept, and
	// persisted, so it is never lost and can be sent again.
	Answer        string `json:"answer,omitempty"`
	AnswerPending bool   `json:"answer_pending,omitempty"`
	AnswerError   string `json:"answer_error,omitempty"`
}

// dismissed reports whether a person dismissed the item.
func (it NeedsPersonItem) dismissed() bool { return !it.DismissedAt.IsZero() }

// Hidden reports whether a person dismissed or answered the item: it is
// shown nowhere.
func (it NeedsPersonItem) Hidden() bool { return it.dismissed() || !it.AnsweredAt.IsZero() }

// needsPersonKey is an item's key: a digest of (issue, kind, text hash,
// head), so the same item raised again is the same key.
func needsPersonKey(identifier, kind, text, head string) string {
	textSum := sha256.Sum256([]byte(text))
	sum := sha256.Sum256([]byte(strings.Join([]string{identifier, kind, hex.EncodeToString(textSum[:]), head}, "\x00")))
	return hex.EncodeToString(sum[:12])
}

// shortHead is a head SHA as people read it.
func shortHead(head string) string {
	if head == "" {
		return "an unknown head"
	}
	if len(head) > 8 {
		return head[:8]
	}
	return head
}

// needsPersonKindLabel makes a kind safe for the daemon's sentence and the
// feed: lower case, printable, at most needsPersonKindMaxRunes runes.
func needsPersonKindLabel(kind string) string {
	kind = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, strings.ToLower(strings.TrimSpace(kind)))
	if r := []rune(kind); len(r) > needsPersonKindMaxRunes {
		kind = string(r[:needsPersonKindMaxRunes])
	}
	return kind
}

// prLaneCapItem is the needs-person item a lane raises when kind reached
// its round cap on the lane's pull request at head.
func prLaneCapItem(l PRLane, kind, head string, now time.Time) NeedsPersonItem {
	kind = needsPersonKindLabel(kind)
	return NeedsPersonItem{
		IssueID: l.IssueID, Identifier: l.Identifier, Kind: kind,
		Text:  fmt.Sprintf("PR %s reached its round cap for %s at %s: a person needs to look.", l.PRURL, kind, shortHead(head)),
		PRURL: l.PRURL, HeadSHA: head, RaisedAt: now, Source: needsPersonSourcePRLaneCap,
	}
}

// raiseNeedsPerson records item unless an item with its key is there
// already, dismissed or not (raising the same item again adds nothing), and
// emits the needs_person feed event for a new one. Past the bound, dismissed
// items go first, then the oldest. Reports whether item was new. Event loop
// only.
func (o *Orchestrator) raiseNeedsPerson(state *State, item NeedsPersonItem) bool {
	item.Key = needsPersonKey(item.Identifier, item.Kind, item.Text, item.HeadSHA)
	if _, ok := state.NeedsPerson[item.Key]; ok {
		return false
	}
	if state.NeedsPerson == nil {
		state.NeedsPerson = make(map[string]NeedsPersonItem)
	}
	state.NeedsPerson[item.Key] = item
	for len(state.NeedsPerson) > maxNeedsPersonItems {
		oldest := slices.MinFunc(slices.Collect(maps.Values(state.NeedsPerson)), func(a, b NeedsPersonItem) int {
			return cmp.Or(boolOrder(b.Hidden(), a.Hidden()), a.RaisedAt.Compare(b.RaisedAt), strings.Compare(a.Key, b.Key))
		})
		delete(state.NeedsPerson, oldest.Key)
	}
	o.emitFeed(state, FeedNeedsPerson, item.Identifier, FeedPayload{Kind: item.Kind, PRURL: item.PRURL, RunID: item.RunID,
		Mention: o.needsPersonMention(item.Kind)})
	return true
}

// needsPersonMention is whom needs_person.kinds names for kind ("" when
// nobody). needs_person is load-time config: read without cfgMu.
func (o *Orchestrator) needsPersonMention(kind string) string {
	if o.cfg == nil {
		return ""
	}
	return o.cfg.NeedsPerson.Mention(kind)
}

// parseRunNeedsPerson is the needs-person items (#387) a turn's final
// output raised (its result text, else its last assistant text): parsed
// strictly by agent.ParseNeedsPersonMarkers, each kind as
// needs_person.kinds records it, each text redacted. Worker goroutine;
// needs_person is load-time config.
func (o *Orchestrator) parseRunNeedsPerson(result agent.TurnResult) []agent.NeedsPersonMarker {
	text := result.ResultText
	if strings.TrimSpace(text) == "" {
		text = result.LastText
	}
	var out []agent.NeedsPersonMarker
	for _, m := range agent.ParseNeedsPersonMarkers(text) {
		if o.cfg != nil {
			m.Kind = o.cfg.NeedsPerson.NeedsPersonKind(m.Kind)
		}
		m.Text = strings.TrimSpace(logging.RedactString(m.Text))
		if m.Text != "" && !slices.Contains(out, m) {
			out = append(out, m)
		}
	}
	return out
}

// raiseRunNeedsPerson raises the needs-person items a run's exit carries
// (#387), keyed to the pull request and head the worker measured at the
// exit, when it did. A head the exit names clears the run-output items
// raised for the pull request's other heads first: the new head replaced
// the one they name. Event loop only.
func (o *Orchestrator) raiseRunNeedsPerson(state *State, exit *RunEntry, runID string, now time.Time) {
	if exit == nil {
		return
	}
	prURL := cmp.Or(exit.HeadPRURL, exit.PRURL)
	head := ""
	if prURL != "" {
		head = exit.HeadSHA
	}
	if prURL != "" && head != "" {
		o.clearRunNeedsPersonForPR(state, prURL, head)
	}
	for _, m := range exit.NeedsPerson {
		if m.Kind == "" || m.Text == "" {
			continue
		}
		if o.raiseNeedsPerson(state, NeedsPersonItem{
			IssueID: exit.Issue.ID, Identifier: exit.Issue.Identifier, Kind: needsPersonKindLabel(m.Kind), Text: m.Text,
			RunID: runID, PRURL: prURL, HeadSHA: head, RaisedAt: now, Source: needsPersonSourceRunOutput,
		}) {
			slog.Info("orchestrator: needs-person item raised by a run",
				"identifier", exit.Issue.Identifier, "kind", m.Kind, "run_id", runID, "pr_url", prURL, "head_sha", head)
		}
	}
}

// clearRunNeedsPersonForPR drops the run-output needs-person items (#387)
// about prURL raised for another head than head. Event loop only.
func (o *Orchestrator) clearRunNeedsPersonForPR(state *State, prURL, head string) {
	if prURL == "" || head == "" {
		return
	}
	for key, item := range state.NeedsPerson {
		if item.Source == needsPersonSourceRunOutput && item.PRURL == prURL && item.HeadSHA != "" && item.HeadSHA != head {
			delete(state.NeedsPerson, key)
			slog.Info("orchestrator: needs-person item cleared by a new head",
				"identifier", item.Identifier, "kind", item.Kind, "pr_url", prURL, "head_sha", head)
		}
	}
}

// clearNeedsPersonForPR drops the needs-person items about prURL raised for
// another head than head: a new head replaced the one they name. Event loop
// only.
func (o *Orchestrator) clearNeedsPersonForPR(state *State, prURL, head string) {
	for key, item := range state.NeedsPerson {
		if item.PRURL == prURL && item.HeadSHA != head {
			delete(state.NeedsPerson, key)
			slog.Info("orchestrator: needs-person item cleared by a new head",
				"identifier", item.Identifier, "kind", item.Kind, "pr_url", prURL, "head_sha", head)
		}
	}
}

// pruneNeedsPerson drops the items of the issues keep rejects. Event loop
// only.
func pruneNeedsPerson(state *State, keep func(ident string) bool) {
	for key, item := range state.NeedsPerson {
		if !keep(item.Identifier) {
			delete(state.NeedsPerson, key)
		}
	}
}

// DismissNeedsPerson dismisses identifier's needs-person item key. It
// checks the published snapshot (never State) for the item, then hands the
// dismissal to the event loop; a full event channel is ErrBusy. An item
// dismissed already is not found. Safe from any goroutine.
func (o *Orchestrator) DismissNeedsPerson(identifier, key string) error {
	item, ok := o.publishedNeedsPerson(identifier, key)
	if !ok {
		return ErrNeedsPersonNotFound
	}
	select {
	case o.events <- OrchestratorEvent{Type: EventDismissNeedsPerson, Identifier: item.Identifier, Message: key}:
		return nil
	default:
		metrics.EventDropped() // CORE-045
		slog.Warn("orchestrator: needs-person dismiss event channel full", "identifier", identifier)
		return ErrBusy
	}
}

// publishedNeedsPerson is identifier's shown needs-person item key in the
// published snapshot (never State). Safe from any goroutine.
func (o *Orchestrator) publishedNeedsPerson(identifier, key string) (NeedsPersonItem, bool) {
	o.snapMu.RLock()
	item, ok := o.lastSnap.NeedsPerson[key]
	o.snapMu.RUnlock()
	if !ok || item.Hidden() || !strings.EqualFold(item.Identifier, identifier) {
		return NeedsPersonItem{}, false
	}
	return item, true
}

// AnswerNeedsPerson answers identifier's needs-person item key (#387): the
// event loop keeps the answer on the item and posts it on the issue, under
// the item's text, as an itervox comment (where the issue's next run reads
// it); only a post that succeeded hides the item (AnsweredAt). A failed post
// leaves the item shown with the error and the answer (AnswerError,
// Answer), to be answered again. An empty answer or one past
// needsPersonAnswerMaxBytes is ErrNeedsPersonAnswer; an unknown, hidden or
// another issue's item is ErrNeedsPersonNotFound; an item whose answer is
// being posted is ErrNeedsPersonAnswerPending; a full event channel is
// ErrBusy. Safe from any goroutine.
func (o *Orchestrator) AnswerNeedsPerson(identifier, key, answer string) error {
	answer = strings.TrimSpace(answer)
	if answer == "" || len(answer) > needsPersonAnswerMaxBytes {
		return ErrNeedsPersonAnswer
	}
	item, ok := o.publishedNeedsPerson(identifier, key)
	if !ok {
		return ErrNeedsPersonNotFound
	}
	if item.AnswerPending {
		return ErrNeedsPersonAnswerPending
	}
	select {
	case o.events <- OrchestratorEvent{Type: EventAnswerNeedsPerson, Identifier: item.Identifier, NeedsPersonKey: key, Message: answer}:
		return nil
	default:
		metrics.EventDropped() // CORE-045
		slog.Warn("orchestrator: needs-person answer event channel full", "identifier", identifier)
		return ErrBusy
	}
}

// applyAnswerNeedsPerson handles EventAnswerNeedsPerson: it keeps the
// answer on the item (Answer, persisted, so a failed post or a restart never
// loses it) and posts it on the issue as an itervox comment, so it never
// reads as a reply to an input-required question. A sink that enqueues to
// the local outbox answers at once; the direct sink posts off the loop and
// hands its outcome to the loop (handOverNeedsPersonOutcome), the item
// pending (AnswerPending) meanwhile. Event loop only.
func (o *Orchestrator) applyAnswerNeedsPerson(state *State, ev OrchestratorEvent, now time.Time) {
	key := ev.NeedsPersonKey
	item, ok := state.NeedsPerson[key]
	if !ok || item.Hidden() || item.AnswerPending || !strings.EqualFold(item.Identifier, ev.Identifier) {
		return
	}
	item.Answer, item.AnswerError = ev.Message, ""
	if item.IssueID == "" {
		slog.Warn("orchestrator: needs-person answer not posted: the item names no tracker issue", "identifier", item.Identifier)
		item.AnswerError = "the item names no tracker issue to post the answer on"
		state.NeedsPerson[key] = item
		return
	}
	body := tracker.MarkManagedComment(needsPersonAnswerComment(item, ev.Message))
	commentKey := o.newInputRequiredCommentKey(item.Identifier)
	if o.sinkEnqueuesLocally() {
		err := o.writeSink().CreateKeyedComment(urgentWrite(context.Background()), item.IssueID, item.Identifier, commentKey, body)
		state.NeedsPerson[key] = item
		settleNeedsPersonAnswer(state, key, ev.Message, err, now)
		return
	}
	item.AnswerPending = true
	state.NeedsPerson[key] = item
	issueID, identifier, answer := item.IssueID, item.Identifier, ev.Message
	goSafe(&o.needsPersonPostsWg, "needs-person-answer", identifier, func() {
		postCtx, cancel := context.WithTimeout(context.Background(), postRunTimeout)
		err := o.writeSink().CreateKeyedComment(postCtx, issueID, identifier, commentKey, body)
		cancel()
		o.handOverNeedsPersonOutcome(needsPersonOutcome{key: key, answer: answer, err: err})
	}, func() {
		o.handOverNeedsPersonOutcome(needsPersonOutcome{key: key, answer: answer, err: errors.New("posting the answer panicked")})
	})
}

// needsPersonOutcome is a direct-sink answer post's outcome (#387).
type needsPersonOutcome struct {
	key, answer string
	err         error
}

// Exactly-once delivery of a direct-sink answer post's outcome (#387).
// The posting goroutine never races a channel send against shutdown: it
// appends the outcome to a mailbox under needsPersonMu while the event loop
// still owns the ledger (needsPersonLoopGone false), and only nudges the
// loop with a best-effort EventNeedsPersonAnswerPosted (a lost nudge loses
// nothing: the loop also drains the mailbox on every tick, in startTick). Run, after the
// exit collection and before its final flush, waits (within the shutdown
// grace) for the posts in flight, takes what is left in the mailbox and sets
// needsPersonLoopGone under the same lock (settleNeedsPersonAnswersAtStop),
// so each outcome is either the loop's (and in its final flush) or, for a
// post that outlived the grace, written to the ledger by its goroutine after
// that flush (settleNeedsPersonAnswerOnDisk), serialized by needsPersonMu.

// handOverNeedsPersonOutcome gives out to the event loop's mailbox, or,
// once Run stopped owning the ledger, settles it in the ledger on disk.
// Posting goroutine only.
func (o *Orchestrator) handOverNeedsPersonOutcome(out needsPersonOutcome) {
	o.needsPersonMu.Lock()
	if !o.needsPersonLoopGone {
		o.needsPersonOutcomes = append(o.needsPersonOutcomes, out)
		o.needsPersonMu.Unlock()
		select { // a nudge; the mailbox is the delivery
		case o.events <- OrchestratorEvent{Type: EventNeedsPersonAnswerPosted}:
		default:
		}
		return
	}
	o.needsPersonMu.Unlock()
	if p := o.loopExited.Load(); p != nil {
		<-*p // Run's final flush wrote the loop's last version first
	}
	o.settleNeedsPersonAnswerOnDisk(out)
}

// takeNeedsPersonOutcomes empties the mailbox. Event loop only.
func (o *Orchestrator) takeNeedsPersonOutcomes() []needsPersonOutcome {
	o.needsPersonMu.Lock()
	defer o.needsPersonMu.Unlock()
	outs := o.needsPersonOutcomes
	o.needsPersonOutcomes = nil
	return outs
}

// applyNeedsPersonOutcomes settles every outcome in the mailbox. Event
// loop only.
func (o *Orchestrator) applyNeedsPersonOutcomes(state *State, now time.Time) {
	for _, out := range o.takeNeedsPersonOutcomes() {
		settleNeedsPersonAnswer(state, out.key, out.answer, out.err, now)
	}
}

// settleNeedsPersonAnswersAtStop runs in Run after the exit collection and
// before the final flush: it waits for the answer posts in flight until
// deadline, then takes the mailbox and hands the ledger over to the posting
// goroutines (needsPersonLoopGone) in one step, and settles what it took.
func (o *Orchestrator) settleNeedsPersonAnswersAtStop(state State, deadline time.Time) State {
	done := make(chan struct{})
	var waiter sync.WaitGroup // a bounded wait on the posts; the goroutine ends when they do
	goSafe(&waiter, "needs-person-posts-wait", "", func() {
		o.needsPersonPostsWg.Wait()
		close(done)
	}, nil)
	timer := time.NewTimer(max(time.Until(deadline), 0))
	select {
	case <-done:
	case <-timer.C:
		slog.Warn("orchestrator: stopping with needs-person answers still being posted; their outcome is written to the ledger when they finish")
	}
	timer.Stop()
	o.needsPersonMu.Lock()
	outs := o.needsPersonOutcomes
	o.needsPersonOutcomes = nil
	o.needsPersonLoopGone = true
	o.needsPersonMu.Unlock()
	now := time.Now()
	for _, out := range outs {
		settleNeedsPersonAnswer(&state, out.key, out.answer, out.err, now)
	}
	return state
}

// settleNeedsPersonAnswerOnDisk settles out in the persisted needs_person
// ledger, for a post that finished after Run's final flush. The whole
// read-modify-write holds needsPersonMu, so concurrent ones never overwrite
// each other.
func (o *Orchestrator) settleNeedsPersonAnswerOnDisk(out needsPersonOutcome) {
	path := o.needsPersonFile
	if path == "" {
		return
	}
	o.needsPersonMu.Lock()
	defer o.needsPersonMu.Unlock()
	w := o.ledger(ledgerNeedsPerson)
	data := w.lastData()
	if data == nil {
		raw, err := os.ReadFile(path)
		if err != nil {
			slog.Error("orchestrator: needs-person answer outcome arrived after shutdown but the ledger could not be read",
				"key", out.key, "posted", out.err == nil, "error", err)
			return
		}
		data = raw
	}
	var disk needsPersonDisk
	if err := json.Unmarshal(data, &disk); err != nil {
		slog.Error("orchestrator: needs-person answer outcome arrived after shutdown but the ledger is unreadable",
			"key", out.key, "posted", out.err == nil, "error", err)
		return
	}
	state := State{NeedsPerson: disk.Items}
	settleNeedsPersonAnswer(&state, out.key, out.answer, out.err, time.Now())
	data, err := json.Marshal(needsPersonDisk{Version: 1, Items: state.NeedsPerson})
	if err != nil {
		return
	}
	if w.submit(path, data, 0o600) {
		if err := w.drain(); err != nil {
			slog.Error("orchestrator: needs-person answer outcome arrived after shutdown but the ledger could not be written",
				"key", out.key, "posted", out.err == nil, "error", err)
			return
		}
	}
	slog.Warn("orchestrator: needs-person answer outcome arrived after shutdown; ledger settled",
		"key", out.key, "posted", out.err == nil)
}

// settleNeedsPersonAnswer applies a post's outcome to the item key
// answered with answer: success hides it (AnsweredAt) and drops the kept
// answer; a failure shows it again with the error and keeps the answer.
// An item dismissed or cleared while its answer was being posted only
// loses its pending answer; an outcome for another answer than the item
// keeps changes nothing. Every outcome is logged. Event loop only (or the
// ledger at shutdown).
func settleNeedsPersonAnswer(state *State, key, answer string, err error, now time.Time) {
	item, ok := state.NeedsPerson[key]
	switch {
	case !ok:
		slog.Warn("orchestrator: needs-person answer outcome for an item no longer kept (a new head or a terminal issue cleared it)",
			"key", key, "posted", err == nil, "error", err)
		return
	case item.Hidden():
		item.AnswerPending, item.Answer, item.AnswerError = false, "", ""
		state.NeedsPerson[key] = item
		slog.Warn("orchestrator: needs-person answer outcome for an item dismissed meanwhile",
			"identifier", item.Identifier, "kind", item.Kind, "posted", err == nil, "error", err)
		return
	case item.Answer != answer:
		slog.Warn("orchestrator: needs-person answer outcome for an older answer; ignored",
			"identifier", item.Identifier, "kind", item.Kind, "posted", err == nil, "error", err)
		return
	}
	item.AnswerPending = false
	if err != nil {
		item.AnswerError = "the answer was not posted on the issue: " + logging.RedactString(err.Error())
		state.NeedsPerson[key] = item
		slog.Warn("orchestrator: needs-person answer not posted; the item stays to be answered again",
			"identifier", item.Identifier, "kind", item.Kind, "error", err)
		return
	}
	item.AnsweredAt, item.Answer, item.AnswerError = now, "", ""
	state.NeedsPerson[key] = item
	slog.Info("orchestrator: needs-person item answered", "identifier", item.Identifier, "kind", item.Kind)
}

// needsPersonAnswerComment is the tracker comment of an answer: the item's
// kind and text (quoted, bounded), then the answer.
func needsPersonAnswerComment(item NeedsPersonItem, answer string) string {
	quote := item.Text
	if r := []rune(quote); len(r) > needsPersonQuoteMaxRunes {
		quote = string(r[:needsPersonQuoteMaxRunes-1]) + "…"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "**Answer to a needs-person item** (%s)\n\n", item.Kind)
	for line := range strings.SplitSeq(quote, "\n") {
		b.WriteString("> " + line + "\n")
	}
	b.WriteString("\n" + strings.TrimSpace(answer))
	return b.String()
}

// applyDismissNeedsPerson handles EventDismissNeedsPerson: it marks the
// item dismissed (hidden, still deduplicating). Event loop only.
func applyDismissNeedsPerson(state *State, ev OrchestratorEvent, now time.Time) {
	item, ok := state.NeedsPerson[ev.Message]
	if !ok || item.Hidden() || !strings.EqualFold(item.Identifier, ev.Identifier) {
		return
	}
	item.DismissedAt = now
	state.NeedsPerson[ev.Message] = item
	slog.Info("orchestrator: needs-person item dismissed", "identifier", item.Identifier, "kind", item.Kind)
}

// boolOrder orders false before true.
func boolOrder(a, b bool) int {
	switch {
	case a == b:
		return 0
	case !a:
		return -1
	default:
		return 1
	}
}

// needsPersonDisk is the needs_person.json shape.
type needsPersonDisk struct {
	Version int                        `json:"version"`
	Items   map[string]NeedsPersonItem `json:"items,omitempty"`
}

// SetNeedsPersonFile sets the path that persists State.NeedsPerson
// (needs_person.json). Must be called before Run.
func (o *Orchestrator) SetNeedsPersonFile(path string) { o.needsPersonFile = path }

// loadNeedsPersonFromDisk restores the needs-person items at startup. A
// missing file is normal; an unreadable one is quarantined and the daemon
// starts with none.
func (o *Orchestrator) loadNeedsPersonFromDisk(state State) State {
	path := o.needsPersonFile
	if path == "" {
		return state
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			slog.Warn("orchestrator: failed to read needs-person items", "path", path, "error", err)
		}
		return state
	}
	var disk needsPersonDisk
	if err := json.Unmarshal(data, &disk); err != nil {
		o.quarantineLedgerFile(path, data, err)
		return state
	}
	if state.NeedsPerson == nil {
		state.NeedsPerson = make(map[string]NeedsPersonItem, len(disk.Items))
	}
	for _, item := range disk.Items {
		if item.Identifier == "" || item.Kind == "" {
			continue
		}
		// The key is the item's content: recomputed, never trusted.
		item.Key = needsPersonKey(item.Identifier, item.Kind, item.Text, item.HeadSHA)
		if item.AnswerPending { // #387: the post's outcome died with the last process
			item.AnswerPending = false
			item.AnswerError = "the daemon stopped before the answer was posted; send it again"
			if item.Hidden() {
				item.Answer, item.AnswerError = "", ""
			}
		}
		state.NeedsPerson[item.Key] = item
	}
	return state
}

// saveNeedsPersonToDisk persists the needs-person items from a snapshot
// clone. The ledger writer's dirty check makes an unchanged ledger free.
func (o *Orchestrator) saveNeedsPersonToDisk(snap State) {
	path := o.needsPersonFile
	if path == "" {
		return
	}
	data, err := json.Marshal(needsPersonDisk{Version: 1, Items: snap.NeedsPerson})
	if err != nil {
		slog.Warn("orchestrator: failed to marshal needs-person items", "error", err)
		return
	}
	o.persistLedger(ledgerNeedsPerson, path, data, 0o600)
}
