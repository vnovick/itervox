package orchestrator

import (
	"cmp"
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
	"time"
	"unicode"

	"github.com/vnovick/itervox/internal/metrics"
)

// Needs-person items (#389): something that waits on a person without
// pausing its issue. The issue stays eligible to run; dispatch never reads
// these items. Their only source is a PR lane's round cap
// (needsPersonSourcePRLaneCap), with a sentence the daemon writes itself,
// never agent output: an agent's run cannot raise one (the run-output
// marker proposed in #387 is not implemented). State.NeedsPerson is
// event-loop state: raised by raiseNeedsPerson (deduplicated by key),
// cleared by a new head on the pull request or the issue turning terminal;
// bounded (maxNeedsPersonItems) and persisted to needs_person.json by the
// ledger writer. A dismissal (EventDismissNeedsPerson) hides the item but
// keeps it (DismissedAt), so the same item is not raised again for that
// head.

// EventDismissNeedsPerson clears one needs-person item: Identifier is the
// issue, Message the item's key. Sent by DismissNeedsPerson.
const EventDismissNeedsPerson EventType = "DismissNeedsPerson"

// FeedNeedsPerson is the feed event of a new needs-person item: the issue,
// the item's kind and pull request. Never more text than the daemon's own
// sentence.
const FeedNeedsPerson = "needs_person"

// needsPersonSourcePRLaneCap marks an item a PR lane's round cap raised.
const needsPersonSourcePRLaneCap = "pr_lane_cap"

// maxNeedsPersonItems bounds State.NeedsPerson; past it the oldest go.
const maxNeedsPersonItems = 200

// needsPersonKindMaxRunes caps an item's kind (a check name can be long).
const needsPersonKindMaxRunes = 64

// ErrNeedsPersonNotFound is returned by DismissNeedsPerson when the issue
// has no needs-person item with that key.
var ErrNeedsPersonNotFound = errors.New("orchestrator: no such needs-person item")

// NeedsPersonItem is one item that waits on a person (State.NeedsPerson).
type NeedsPersonItem struct {
	// Key is needsPersonKey(Identifier, Kind, Text, HeadSHA): the item's
	// identity and its dismiss handle.
	Key        string `json:"key"`
	IssueID    string `json:"issue_id,omitempty"`
	Identifier string `json:"identifier"`
	// Kind is what the item is about: for a round cap, the capped kind.
	Kind string `json:"kind"`
	// Text is the daemon's sentence for a person.
	Text string `json:"text"`
	// PRURL / HeadSHA name the pull request and head the item is about.
	PRURL    string    `json:"pr_url,omitempty"`
	HeadSHA  string    `json:"head_sha,omitempty"`
	RaisedAt time.Time `json:"raised_at"`
	// Source is what raised the item ("pr_lane_cap").
	Source string `json:"source"`
	// DismissedAt is when a person dismissed the item. A dismissed item is
	// shown nowhere, but stays until a new head or the issue's terminal
	// state clears it, so raising it again adds nothing.
	DismissedAt time.Time `json:"dismissed_at,omitzero"`
}

// dismissed reports whether a person dismissed the item.
func (it NeedsPersonItem) dismissed() bool { return !it.DismissedAt.IsZero() }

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
			return cmp.Or(boolOrder(b.dismissed(), a.dismissed()), a.RaisedAt.Compare(b.RaisedAt), strings.Compare(a.Key, b.Key))
		})
		delete(state.NeedsPerson, oldest.Key)
	}
	o.emitFeed(state, FeedNeedsPerson, item.Identifier, FeedPayload{Kind: item.Kind, PRURL: item.PRURL})
	return true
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
	o.snapMu.RLock()
	item, ok := o.lastSnap.NeedsPerson[key]
	o.snapMu.RUnlock()
	if !ok || item.dismissed() || !strings.EqualFold(item.Identifier, identifier) {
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

// applyDismissNeedsPerson handles EventDismissNeedsPerson: it marks the
// item dismissed (hidden, still deduplicating). Event loop only.
func applyDismissNeedsPerson(state *State, ev OrchestratorEvent, now time.Time) {
	item, ok := state.NeedsPerson[ev.Message]
	if !ok || item.dismissed() || !strings.EqualFold(item.Identifier, ev.Identifier) {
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
