package github

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/vnovick/itervox/internal/domain"
	"github.com/vnovick/itervox/internal/tracker"
)

// Project mode (tracker.github_project): an issue's state is the option of
// a GitHub Projects (v2) board's single-select status field, read and
// written through GitHub's REST projectsV2 endpoints, instead of a state
// label. Everything else (comments, labels, sub-issues, the managed
// "Blocked by" line, pull requests) stays on the issue as in label mode.
// Only this repository's issues on the board count; draft items, pull
// requests and other repositories' issues are skipped. An issue that is not
// on the board has no state, and a closed issue is terminal whatever its
// card says (as in label mode). GitHub sends project webhooks only to
// organizations, so the board is polled; and a status change does not
// change the issue's update time, so there are no incremental reads.

// ProjectConfig is ClientConfig.Project (tracker.github_project).
type ProjectConfig struct {
	// Owner is the user or organization that owns the project; empty is the
	// repository's owner.
	Owner string
	// Number is the project's number.
	Number int
	// StatusField names the single-select field whose options are the
	// states; empty is "Status".
	StatusField string
	// Query filters the items on GitHub's side (the project filter syntax),
	// sent as q; empty lists every item.
	Query string
}

// projectState is what project mode learns about the board: where it is,
// its status field and options, the item of each issue on it, and the last
// listing of the board.
type projectState struct {
	mu      sync.Mutex
	base    string // {endpoint}/users|orgs/{owner}/projectsV2/{number}
	fieldID int64
	options []projectOption
	items   map[string]int64 // issue number → item id
	// listed is the last listing, taken at listedAt; zero once Itervox
	// moved or added an item since (it no longer says what the board holds).
	listed   []projectItem
	listedAt time.Time
	// writes counts Itervox's moves and adds, and the items it forgot (a
	// 404): a listing taken across one is returned to its callers but
	// neither kept nor merged into items (it may hold a forgotten item);
	// a read may still remember the one item it looked up in it
	// (rememberListedItem).
	writes uint64
	// listing is the listing being taken, which every caller that needs one
	// meanwhile waits for instead of listing the board again; listSeq
	// numbers the listings, so a fresh read can tell one that started
	// before it asked.
	listing *projectListing
	listSeq uint64
	// waitHook, when set (tests), is called as a read starts waiting for
	// the listing another read is taking.
	waitHook func()
	// forgets counts the items forgotten after a 404, and forgotAt holds
	// the count at which each item that answered 404 was last forgotten. A
	// listing records the count when it starts, and an item found in it is
	// remembered unless that item was forgotten since (rememberListedItem,
	// under mu): a listing taken before its 404 may still hold it. One
	// entry per item id that answered 404 (GitHub never reuses one).
	forgets  uint64
	forgotAt map[int64]uint64
}

// projectListing is one listing of the board, shared by its callers.
type projectListing struct {
	done  chan struct{}
	seq   uint64
	items []projectItem
	err   error
	// gaveUp: the caller that listed had its own request end (cancelled or
	// past its deadline), so err is not GitHub's answer.
	gaveUp bool
	// forgetsAtStart is projectState.forgets when the listing started.
	forgetsAtStart uint64
}

// errListingAborted is a listing's error when the caller listing it did not
// return (a panic): its waiters list again rather than wait forever.
var errListingAborted = errors.New("github_project: the board listing was aborted")

// projectListMaxAge is how long a listing is reused: by the list reads (the
// candidates and the board's columns, which the store reads one by one),
// and to take an issue missing from it as not on the board. Reads by ID still
// ask the item for its status now (the claim check before a dispatch must
// see a card someone just moved).
const projectListMaxAge = 15 * time.Second

// projectPageSize is the items listing's page size (GitHub's maximum).
const projectPageSize = 100

type projectOption struct {
	id   string
	name string
}

// projectItem is one issue on the board, as listed.
type projectItem struct {
	itemID  int64
	number  string
	status  string // the option's name, "" without one
	updated string // the item's updated_at: a card moved is an update
	content map[string]any
}

// laterUpdatedAt sets raw's updated_at to itemUpdated when that is later. A
// card moved on the board changes its item, not the issue: without this a
// person's move would not count as an update where UpdatedAt decides (the
// outbox's superseded_by_tracker rule, the store keeping the newer copy).
// raw must be the caller's own map.
func laterUpdatedAt(raw map[string]any, itemUpdated string) {
	at := tracker.ParseTime(itemUpdated)
	if at == nil {
		return
	}
	if cur := tracker.ParseTime(raw["updated_at"]); cur == nil || at.After(*cur) {
		raw["updated_at"] = itemUpdated
	}
}

func (c *Client) projectOwner() string {
	if o := strings.TrimSpace(c.cfg.Project.Owner); o != "" {
		return o
	}
	return c.owner
}

func (c *Client) statusFieldName() string {
	if f := strings.TrimSpace(c.cfg.Project.StatusField); f != "" {
		return f
	}
	return "Status"
}

// projectReadErr describes a failed read of the project itself (its owner,
// fields or items). A 404 there means the project, or its owner, is gone or
// the token cannot read it: never tracker.ErrNotFound, which callers read as
// the ISSUE being gone (a deleted issue's worker is stopped).
func (c *Client) projectReadErr(what string, err error) error {
	if errors.Is(err, tracker.ErrNotFound) {
		return fmt.Errorf("github_project: %s of project %d: not found, or this token cannot read it (GitHub answers 404 for both)",
			what, c.cfg.Project.Number)
	}
	return fmt.Errorf("github_project: %s of project %d: %w", what, c.cfg.Project.Number, err)
}

// projectBase returns the project's REST path, finding once whether its
// owner is a user or an organization.
func (c *Client) projectBase(ctx context.Context) (string, error) {
	c.proj.mu.Lock()
	base := c.proj.base
	c.proj.mu.Unlock()
	if base != "" {
		return base, nil
	}
	owner := c.projectOwner()
	body, _, err := c.get(ctx, fmt.Sprintf("%s/users/%s", c.cfg.Endpoint, url.PathEscape(owner)))
	if err != nil {
		return "", c.projectReadErr("read the owner "+owner, err)
	}
	kind := "users"
	if raw, _ := body.(map[string]any); raw != nil {
		if t, _ := raw["type"].(string); strings.EqualFold(t, "Organization") {
			kind = "orgs"
		}
	}
	base = fmt.Sprintf("%s/%s/%s/projectsV2/%d", c.cfg.Endpoint, kind, url.PathEscape(owner), c.cfg.Project.Number)
	c.proj.mu.Lock()
	c.proj.base = base
	c.proj.mu.Unlock()
	return base, nil
}

// statusField returns the status field's id and options, read from the
// project the first time, and again when refresh is set (an option was
// added or renamed on the board).
func (c *Client) statusField(ctx context.Context, refresh bool) (int64, []projectOption, error) {
	c.proj.mu.Lock()
	id, opts := c.proj.fieldID, c.proj.options
	c.proj.mu.Unlock()
	if id != 0 && !refresh {
		return id, opts, nil
	}
	base, err := c.projectBase(ctx)
	if err != nil {
		return 0, nil, err
	}
	want := c.statusFieldName()
	next := base + "/fields?per_page=100"
	for next != "" {
		body, link, err := c.get(ctx, next)
		if err != nil {
			return 0, nil, c.projectReadErr("read the fields", err)
		}
		fields, _ := body.([]any)
		for _, f := range fields {
			raw, _ := f.(map[string]any)
			name, _ := raw["name"].(string)
			if raw == nil || !strings.EqualFold(strings.TrimSpace(name), want) {
				continue
			}
			if dt, _ := raw["data_type"].(string); dt != "single_select" {
				return 0, nil, fmt.Errorf("github_project: field %q of project %d is %s, not a single select", name, c.cfg.Project.Number, dt)
			}
			fid, ok := tracker.ToIntVal(raw["id"])
			if !ok {
				return 0, nil, fmt.Errorf("github_project: field %q has no id", name)
			}
			var options []projectOption
			list, _ := raw["options"].([]any)
			for _, o := range list {
				om, _ := o.(map[string]any)
				oid, _ := om["id"].(string)
				if on := optionName(om["name"]); oid != "" && on != "" {
					options = append(options, projectOption{id: oid, name: on})
				}
			}
			c.proj.mu.Lock()
			c.proj.fieldID, c.proj.options = int64(fid), options
			c.proj.mu.Unlock()
			return int64(fid), options, nil
		}
		next, err = ParseNextLink(link)
		if err != nil {
			break // no rel="next": the last page
		}
	}
	return 0, nil, fmt.Errorf("github_project: project %d has no single-select field named %q (tracker.github_project.status_field)",
		c.cfg.Project.Number, want)
}

// optionName reads an option's or a value's name: {raw, html}, or a string.
func optionName(v any) string {
	switch n := v.(type) {
	case string:
		return strings.TrimSpace(n)
	case map[string]any:
		raw, _ := n["raw"].(string)
		return strings.TrimSpace(raw)
	}
	return ""
}

// optionFor returns the option named state (ignoring case), reading the
// field again once when the board may have gained it.
func (c *Client) optionFor(ctx context.Context, state string) (int64, projectOption, error) {
	for _, refresh := range []bool{false, true} {
		fieldID, options, err := c.statusField(ctx, refresh)
		if err != nil {
			return 0, projectOption{}, err
		}
		for _, o := range options {
			if strings.EqualFold(o.name, strings.TrimSpace(state)) {
				return fieldID, o, nil
			}
		}
	}
	return 0, projectOption{}, fmt.Errorf("github_project: %q is not an option of the %q field of project %d",
		state, c.statusFieldName(), c.cfg.Project.Number)
}

// itemStatus reads the status of one item answer: the value of the status
// field, by the field's id.
func itemStatus(item map[string]any, fieldID int64, options []projectOption) string {
	values, _ := item["fields"].([]any)
	for _, v := range values {
		fv, _ := v.(map[string]any)
		if id, ok := tracker.ToIntVal(fv["id"]); !ok || int64(id) != fieldID {
			continue
		}
		val, _ := fv["value"].(map[string]any)
		if oid, _ := val["id"].(string); oid != "" {
			for _, o := range options {
				if o.id == oid {
					return o.name
				}
			}
		}
		return optionName(val["name"])
	}
	return ""
}

// projectItems returns this repository's issues on the board: the last
// listing when it is younger than maxAge (0: always list), else a new
// listing, which callers that need one while it is taken share.
func (c *Client) projectItems(ctx context.Context, maxAge time.Duration) ([]projectItem, error) {
	items, _, err := c.projectItemsSince(ctx, maxAge)
	return items, err
}

// projectItemsSince is projectItems, also returning the forget count when
// the listing it hands out started (for rememberListedItem).
func (c *Client) projectItemsSince(ctx context.Context, maxAge time.Duration) ([]projectItem, uint64, error) {
	c.proj.mu.Lock()
	// A fresh read (maxAge 0) takes only a listing that started after it
	// asked: one already under way may predate what the caller is looking
	// for (a card removed from the board, which a 404 just told it).
	need := c.proj.listSeq + 1
	for {
		if maxAge > 0 && !c.proj.listedAt.IsZero() && time.Since(c.proj.listedAt) < maxAge {
			// Kept only when nothing was written while it was taken, and
			// dropped by every write since (a forget too): it spans no forget.
			items, since := c.proj.listed, c.proj.forgets
			c.proj.mu.Unlock()
			return items, since, nil
		}
		call := c.proj.listing
		if call == nil {
			break
		}
		hook := c.proj.waitHook
		c.proj.mu.Unlock()
		if hook != nil {
			hook()
		}
		select {
		case <-call.done:
		case <-ctx.Done():
			return nil, 0, ctx.Err()
		}
		retry := call.err != nil && ctx.Err() == nil && (call.gaveUp || errors.Is(call.err, errListingAborted))
		if (maxAge > 0 || call.seq >= need) && !retry {
			return call.items, call.forgetsAtStart, call.err
		}
		// Too old for a fresh read, or the caller that listed gave up (its
		// own request ended, not GitHub): list for this one.
		c.proj.mu.Lock()
	}
	c.proj.listSeq++
	call := &projectListing{done: make(chan struct{}), seq: c.proj.listSeq, forgetsAtStart: c.proj.forgets}
	c.proj.listing = call
	writes := c.proj.writes
	c.proj.mu.Unlock()

	items, err := []projectItem(nil), errListingAborted
	defer func() {
		c.proj.mu.Lock()
		c.proj.listing = nil
		if err == nil && c.proj.writes == writes {
			// Nothing moved, added or forgotten meanwhile: this is what the
			// board holds. Its items are added to the map, never removed from
			// it: a listing can miss a card a person moved between two of
			// its pages, and a running issue whose card it missed must still
			// be read from its item, not taken as off the board (and
			// stopped). An item that is gone answers 404, and
			// forgetProjectItem drops it then.
			if c.proj.items == nil {
				c.proj.items = make(map[string]int64, len(items))
			}
			for _, pi := range items {
				c.proj.items[pi.number] = pi.itemID
			}
			c.proj.listed, c.proj.listedAt = items, time.Now()
		}
		c.proj.mu.Unlock()
		call.items, call.err, call.gaveUp = items, err, err != nil && ctx.Err() != nil
		close(call.done)
	}()
	items, err = c.listProjectItems(ctx)
	return items, call.forgetsAtStart, err
}

// noteProjectWrite drops the last listing after Itervox moved or added an
// item: it no longer says what the board holds.
func (c *Client) noteProjectWrite() {
	c.proj.mu.Lock()
	c.proj.writes++
	c.proj.listed, c.proj.listedAt = nil, time.Time{}
	c.proj.mu.Unlock()
}

// forgetProjectItem drops issue number's item itemID, which the board
// answered 404 for (removed from the board since, or the board unreadable
// for a while: a later listing or move learns it again if it is alive),
// and the listing that holds it. It counts as a write, and the item's
// forget is recorded: a listing under way may still hold the item, so that
// listing is not merged and the item is not remembered from it
// (rememberListedItem).
func (c *Client) forgetProjectItem(number string, itemID int64) {
	c.proj.mu.Lock()
	if c.proj.items[number] == itemID {
		delete(c.proj.items, number)
	}
	c.proj.forgets++
	if c.proj.forgotAt == nil {
		c.proj.forgotAt = map[int64]uint64{}
	}
	c.proj.forgotAt[itemID] = c.proj.forgets
	c.proj.writes++
	c.proj.listed, c.proj.listedAt = nil, time.Time{}
	c.proj.mu.Unlock()
}

// listProjectItems lists this repository's issues on the board with their
// status, every page. projectItems is the caller: it shares and keeps it.
func (c *Client) listProjectItems(ctx context.Context) ([]projectItem, error) {
	base, err := c.projectBase(ctx)
	if err != nil {
		return nil, err
	}
	fieldID, options, err := c.statusField(ctx, false)
	if err != nil {
		return nil, err
	}
	q := url.Values{}
	q.Set("per_page", strconv.Itoa(projectPageSize))
	q.Set("fields", strconv.FormatInt(fieldID, 10))
	if query := strings.TrimSpace(c.cfg.Project.Query); query != "" {
		q.Set("q", query)
	}
	var out []projectItem
	next := base + "/items?" + q.Encode()
	for next != "" {
		body, link, err := c.get(ctx, next)
		if err != nil {
			return nil, c.projectReadErr("list the items", err)
		}
		items, ok := body.([]any)
		if !ok {
			return nil, errors.New("github_project: list items: expected an array")
		}
		for _, it := range items {
			if pi, ok := c.ownProjectItem(it, fieldID, options); ok {
				out = append(out, pi)
			}
		}
		next, err = ParseNextLink(link)
		if err != nil {
			break // no rel="next": the last page
		}
	}
	return out, nil
}

// ownProjectItem reads an item answer as one of this repository's issues.
func (c *Client) ownProjectItem(v any, fieldID int64, options []projectOption) (projectItem, bool) {
	item, _ := v.(map[string]any)
	if item == nil {
		return projectItem{}, false
	}
	if ct, _ := item["content_type"].(string); ct != "Issue" {
		return projectItem{}, false // a draft or a pull request
	}
	content, _ := item["content"].(map[string]any)
	itemID, okID := tracker.ToIntVal(item["id"])
	n, okN := tracker.ToIntVal(content["number"])
	if content == nil || !okID || !okN || !c.isOwnIssue(content, strconv.Itoa(n)) {
		return projectItem{}, false
	}
	updated, _ := item["updated_at"].(string)
	return projectItem{itemID: int64(itemID), number: strconv.Itoa(n), status: itemStatus(item, fieldID, options),
		updated: updated, content: content}, true
}

// findProjectItem returns issue number's item in items.
func findProjectItem(items []projectItem, number string) (projectItem, bool) {
	for _, it := range items {
		if it.number == number {
			return it, true
		}
	}
	return projectItem{}, false
}

// projectStatus reads the status of issue number on the board now ("" when
// the issue is not on it or has no status) and its item's updated_at. A
// known item is asked for its status; an issue with no known item is looked
// up in a listing (a recent one serves, so a blocker that is not on the
// board costs no listing per read).
func (c *Client) projectStatus(ctx context.Context, number string) (status, updated string, err error) {
	c.proj.mu.Lock()
	itemID, known := c.proj.items[number]
	c.proj.mu.Unlock()
	if !known {
		items, since, err := c.projectItemsSince(ctx, projectListMaxAge)
		if err != nil {
			return "", "", err
		}
		it, ok := findProjectItem(items, number)
		if ok {
			c.rememberListedItem(number, it.itemID, since)
		}
		return it.status, it.updated, nil
	}
	base, err := c.projectBase(ctx)
	if err != nil {
		return "", "", err
	}
	fieldID, options, err := c.statusField(ctx, false)
	if err != nil {
		return "", "", err
	}
	body, _, err := c.get(ctx, fmt.Sprintf("%s/items/%d?fields=%d", base, itemID, fieldID))
	if errors.Is(err, tracker.ErrNotFound) {
		// The item is gone: removed from the board, or the board itself is
		// gone or unreadable. A new listing tells which (it fails for the
		// latter, which must not read as the issue being off the board).
		c.forgetProjectItem(number, itemID)
		items, since, err := c.projectItemsSince(ctx, 0) // started after the forget
		if err != nil {
			return "", "", err
		}
		it, ok := findProjectItem(items, number)
		if ok { // a 404 that was no removal: the listing has the live item
			c.rememberListedItem(number, it.itemID, since)
		}
		return it.status, it.updated, nil
	}
	if err != nil {
		return "", "", fmt.Errorf("github_project: read the item of #%s: %w", number, err)
	}
	item, _ := body.(map[string]any)
	updated, _ = item["updated_at"].(string)
	return itemStatus(item, fieldID, options), updated, nil
}

// projectIssueState is the state of raw (an issue answer, or an item's
// content) whose board status is status: the configured spelling of the
// status, except that a closed issue is terminal whatever its card says, as
// in label mode (the board's "item closed" workflow may be off, or move the
// card to an option that is no terminal state; a closed blocker may not be
// on the board at all).
func (c *Client) projectIssueState(raw map[string]any, status string) string {
	state := c.configuredSpelling(status)
	if ghState, _ := raw["state"].(string); strings.EqualFold(ghState, "closed") && !containsFold(c.terminalStates(), state) {
		if terminal := c.terminalStates(); len(terminal) > 0 {
			return terminal[0]
		}
		return "closed"
	}
	return state
}

// stateOf returns the state of raw, an issue answer: its status on the board
// in project mode, else what its labels (and open or closed) say. A status
// named like a configured state takes that state's spelling.
func (c *Client) stateOf(ctx context.Context, raw map[string]any) (string, error) {
	if c.proj == nil {
		derived := deriveState(raw, c.activeStates(), c.terminalStates())
		if derived == "" {
			derived = matchStateLabel(raw, c.otherStateLabels())
		}
		return derived, nil
	}
	n, ok := tracker.ToIntVal(raw["number"])
	if !ok {
		return "", nil
	}
	status, updated, err := c.projectStatus(ctx, strconv.Itoa(n))
	if err != nil {
		return "", err
	}
	laterUpdatedAt(raw, updated) // raw is the caller's fresh read
	return c.projectIssueState(raw, status), nil
}

// configuredSpelling returns the configured state named status (ignoring
// case), else status as the board spells it.
func (c *Client) configuredSpelling(status string) string {
	if status == "" {
		return ""
	}
	for _, list := range [][]string{c.activeStates(), c.terminalStates(), c.otherStateLabels()} {
		for _, s := range list {
			if strings.EqualFold(strings.TrimSpace(s), status) {
				return s
			}
		}
	}
	return status
}

// projectIssues lists the board's issues whose status is one of states.
// An issue in an active state is read in full when the listing left out its
// body, so its blockers (the managed "Blocked by" line) are never missed.
func (c *Client) projectIssues(ctx context.Context, states []string) ([]domain.Issue, error) {
	items, err := c.projectItems(ctx, projectListMaxAge)
	if err != nil {
		return nil, err
	}
	type pick struct {
		raw     map[string]any
		state   string
		updated string
		err     error
	}
	var picks []pick
	var full []int // picks whose body the listing left out
	for _, it := range items {
		state := c.projectIssueState(it.content, it.status)
		if state == "" || !containsFold(states, state) {
			continue
		}
		if _, hasBody := it.content["body"]; !hasBody && containsFold(c.activeStates(), state) {
			full = append(full, len(picks))
		}
		picks = append(picks, pick{raw: it.content, state: state, updated: it.updated})
	}
	boundedDo(ctx, full, func(ctx context.Context, _ int, idx int) {
		n, _ := tracker.ToIntVal(picks[idx].raw["number"])
		body, _, err := c.get(ctx, c.issuesURL(strconv.Itoa(n)))
		if err != nil && !errors.Is(err, tracker.ErrNotFound) {
			picks[idx].err = err
			return
		}
		if fm, _ := body.(map[string]any); fm != nil {
			picks[idx].raw = fm
		}
	})
	var out []domain.Issue
	for _, p := range picks {
		if p.err != nil {
			return nil, fmt.Errorf("github_project: read an issue in full: %w", p.err)
		}
		raw := maps.Clone(p.raw) // the listing's maps are shared by its callers
		laterUpdatedAt(raw, p.updated)
		if issue := normalizeIssue(raw, p.state); issue != nil {
			out = append(out, *issue)
		}
	}
	return c.populateBlockerStates(ctx, out), nil
}

func containsFold(list []string, s string) bool {
	for _, v := range list {
		if strings.EqualFold(strings.TrimSpace(v), strings.TrimSpace(s)) {
			return true
		}
	}
	return false
}

// setProjectStatus moves issue number to state on the board, adding the
// issue to the board first when it is not on it. newIssueID is the REST id
// of an issue Itervox has just created (0 otherwise): it cannot be on the
// board yet, so it is added without listing the board first.
func (c *Client) setProjectStatus(ctx context.Context, number, state string, newIssueID int) error {
	fieldID, option, err := c.optionFor(ctx, state)
	if err != nil {
		return err
	}
	base, err := c.projectBase(ctx)
	if err != nil {
		return err
	}
	payload := map[string]any{"fields": []map[string]any{{"id": fieldID, "value": option.id}}}
	for again := false; ; again = true {
		itemID, err := c.itemForWrite(ctx, base, number, newIssueID, again)
		if err != nil {
			return err
		}
		_, err = c.sendJSON(ctx, http.MethodPatch, fmt.Sprintf("%s/items/%d", base, itemID), payload, http.StatusOK)
		var status *tracker.APIStatusError
		if !again && errors.As(err, &status) && status.Status == http.StatusNotFound {
			// Removed from the board since it was listed: find or add it
			// again, once.
			c.forgetProjectItem(number, itemID)
			newIssueID = 0
			continue
		}
		if err != nil {
			return fmt.Errorf("github_project: set #%s to %q: %w", number, option.name, err)
		}
		c.noteProjectWrite()
		c.rememberProjectItem(number, itemID)
		return nil
	}
}

// rememberListedItem records issue number's item, found in a listing that
// started at forget count since, unless that item answered 404 since then:
// the listing may hold it still (checked under mu, so no forget slips in
// between). Another item's 404 does not keep it out.
func (c *Client) rememberListedItem(number string, itemID int64, since uint64) {
	c.proj.mu.Lock()
	defer c.proj.mu.Unlock()
	if c.proj.forgotAt[itemID] > since {
		return
	}
	c.rememberLocked(number, itemID)
}

// rememberProjectItem records issue number's item, just moved (so alive),
// so its later reads ask the item even when a listing misses its card (a
// listing only adds to the map, and one taken across a write adds nothing).
func (c *Client) rememberProjectItem(number string, itemID int64) {
	c.proj.mu.Lock()
	defer c.proj.mu.Unlock()
	c.rememberLocked(number, itemID)
}

func (c *Client) rememberLocked(number string, itemID int64) {
	if c.proj.items == nil {
		c.proj.items = map[string]int64{}
	}
	c.proj.items[number] = itemID
}

// itemForWrite returns issue number's item on the board, adding the issue
// when it is not on it. A known item serves (unless fresh). An issue just
// created (newIssueID) is added at once, and looked up only when the add
// fails (an auto-add workflow may have put it there); any other issue is
// looked up first (a recent listing serves, unless fresh) so it is never
// added twice.
func (c *Client) itemForWrite(ctx context.Context, base, number string, newIssueID int, fresh bool) (int64, error) {
	if !fresh {
		c.proj.mu.Lock()
		id, ok := c.proj.items[number]
		c.proj.mu.Unlock()
		if ok {
			return id, nil
		}
	}
	lookup := func() (int64, bool, error) {
		maxAge := projectListMaxAge
		if fresh {
			maxAge = 0
		}
		items, err := c.projectItems(ctx, maxAge)
		if err != nil {
			return 0, false, err
		}
		it, ok := findProjectItem(items, number)
		return it.itemID, ok, nil
	}
	if newIssueID == 0 {
		if id, ok, err := lookup(); err != nil || ok {
			return id, err
		}
	}
	id, err := c.addToProject(ctx, base, number, newIssueID)
	if err != nil && newIssueID != 0 {
		fresh = true
		if found, ok, lerr := lookup(); lerr == nil && ok {
			return found, nil
		}
	}
	return id, err
}

// addToProject adds issue number to the board and returns its item. issueID
// is its REST id when known (0: read from the issue).
func (c *Client) addToProject(ctx context.Context, base, number string, issueID int) (int64, error) {
	if issueID == 0 {
		body, _, err := c.get(ctx, c.issuesURL(number))
		if err != nil {
			return 0, fmt.Errorf("github_project: read #%s to add it to the project: %w", number, err)
		}
		raw, _ := body.(map[string]any)
		id, ok := tracker.ToIntVal(raw["id"])
		if !ok {
			return 0, fmt.Errorf("github_project: #%s has no id", number)
		}
		issueID = id
	}
	// 201 for a new item; an issue already on the board may answer with
	// its existing item.
	item, err := c.sendJSON(ctx, http.MethodPost, base+"/items", map[string]any{"type": "Issue", "id": issueID}, http.StatusCreated, http.StatusOK)
	if err != nil {
		return 0, fmt.Errorf("github_project: add #%s to project %d: %w", number, c.cfg.Project.Number, err)
	}
	itemID, ok := tracker.ToIntVal(item["id"])
	if !ok {
		return 0, fmt.Errorf("github_project: adding #%s answered no item id", number)
	}
	c.noteProjectWrite()
	c.proj.mu.Lock()
	if c.proj.items == nil {
		c.proj.items = map[string]int64{}
	}
	c.proj.items[number] = int64(itemID)
	c.proj.mu.Unlock()
	return int64(itemID), nil
}

// ProjectCheck is what itervox doctor reports about a project board.
type ProjectCheck struct {
	Field   string   // the status field's name
	Options []string // its options
	Missing []string // configured states that are not options
}

// CheckProject reads the board's status field and names the configured
// states (active, terminal, backlog, completion, and extra: the working and
// failed states) it has no option for. Project mode only.
func (c *Client) CheckProject(ctx context.Context, extra ...string) (ProjectCheck, error) {
	if c.proj == nil {
		return ProjectCheck{}, errors.New("github_project: not in project mode")
	}
	_, options, err := c.statusField(ctx, true)
	if err != nil {
		return ProjectCheck{}, err
	}
	out := ProjectCheck{Field: c.statusFieldName()}
	for _, o := range options {
		out.Options = append(out.Options, o.name)
	}
	seen := map[string]bool{}
	for _, list := range [][]string{c.activeStates(), c.terminalStates(), c.otherStateLabels(), extra} {
		for _, s := range list {
			s = strings.TrimSpace(s)
			if s == "" || seen[strings.ToLower(s)] || containsFold(out.Options, s) {
				continue
			}
			seen[strings.ToLower(s)] = true
			out.Missing = append(out.Missing, s)
		}
	}
	return out, nil
}

// IncrementalAvailable implements tracker.IncrementalAvailability: a
// project status change does not change the issue's update time, so in
// project mode every pull is a full one.
func (c *Client) IncrementalAvailable() bool { return c.proj == nil }
