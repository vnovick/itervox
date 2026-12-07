package agent

import (
	"bytes"
	"cmp"
	"encoding/json"
	"math"
	"strconv"
)

// Spend by omp's subagents (its `task` tool).
//
// Ground truth: oh-my-pi 19.4.2. A subagent is its own agent session; its
// assistant messages never reach the parent's print-mode stream. What does
// reach it is the task tool's result details (TaskToolDetails,
// packages/coding-agent/src/task/task-details.ts):
//
//   - tool_execution_end {toolName: "task", result: {details}} — a call
//     whose spawns ran inline (async.enabled off, or a `blocking` agent):
//     details.results[] are SingleResults, each with the subagent's id and
//     usage summed from its own assistant message_end events
//     (task/executor.ts accumulatedUsage, monitor.accumulatedUsage), and
//     details.usage is the sum of those results (task/index.ts
//     mergeSyncPayloads, #buildResultPayload). A subagent's own task calls
//     are not in its usage: their details are kept in its
//     extractedToolData.task (task/index.ts subprocessToolRegistry "task").
//   - tool_execution_update {toolName: "task", partialResult: {details}} —
//     progress of a call's spawns, also after the call returned for
//     background spawns (async.enabled, the default: the loop forwards a
//     detached update through onDetachedToolUpdate). details.progress[] are
//     AgentProgress rows (packages/wire/src/index.ts): id, status and cost;
//     once a background job settles its row's cost is its usage.cost.total
//     and its extractedToolData the subagent's (task/index.ts job body).
//     Running rows are live estimates and are not read. Rows carry no
//     token breakdown, so a background subagent adds cost only.
//
// Each subagent (by id) is counted once per turn: from the call's end
// when its results carry usage, else from its settled progress row. The
// advisor, omp's side model calls (model_usage session entries) and a
// background agent's later turns are not in the stream and not counted.

// ompSubagentMaxDepth bounds the walk into nested task details.
const ompSubagentMaxDepth = 8

// ompSubagentSpend is spend read from task details: cost in USD and,
// where omp reports the breakdown, tokens.
type ompSubagentSpend struct {
	cost      float64
	costKnown bool
	usage     UsageSnapshot
}

func (a *ompSubagentSpend) add(b ompSubagentSpend) {
	if b.costKnown {
		a.cost += b.cost
		a.costKnown = true
	}
	a.usage.InputTokens += b.usage.InputTokens
	a.usage.CachedInputTokens += b.usage.CachedInputTokens
	a.usage.OutputTokens += b.usage.OutputTokens
}

func (a ompSubagentSpend) empty() bool {
	return !a.costKnown && a.usage == (UsageSnapshot{})
}

// ompTaskDetails is the part of TaskToolDetails read here. Every list
// element is decoded on its own, so one malformed entry is skipped alone.
type ompTaskDetails struct {
	Results  []json.RawMessage `json:"results"`
	Usage    json.RawMessage   `json:"usage"`
	Progress []json.RawMessage `json:"progress"`
}

// ompTaskEntry is a SingleResult or an AgentProgress row.
type ompTaskEntry struct {
	ID                string          `json:"id"`
	Index             json.RawMessage `json:"index"`
	Status            string          `json:"status"`
	Usage             json.RawMessage `json:"usage"`
	Cost              json.RawMessage `json:"cost"`
	ExtractedToolData struct {
		Task []json.RawMessage `json:"task"`
	} `json:"extractedToolData"`
}

// key names the subagent: its id, else the call and its index.
func (e ompTaskEntry) key(toolCallID string) string {
	if e.ID != "" {
		return e.ID
	}
	return toolCallID + "#" + string(e.Index)
}

// settled reports whether a progress row's run is over (its cost final).
func (e ompTaskEntry) settled() bool {
	switch e.Status {
	case "completed", "failed", "aborted":
		return true
	}
	return false
}

// ompUsageSpend reads a catalog Usage object; nil when it is absent or
// malformed (a negative, non-finite or non-number field).
func ompUsageSpend(raw json.RawMessage) *ompSubagentSpend {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	var u struct {
		Input     *float64 `json:"input"`
		Output    *float64 `json:"output"`
		CacheRead *float64 `json:"cacheRead"`
		Cost      *struct {
			Total *float64 `json:"total"`
		} `json:"cost"`
	}
	if json.Unmarshal(raw, &u) != nil {
		return nil
	}
	tokens := func(p *float64) (int, bool) {
		if p == nil {
			return 0, true
		}
		if !validSpend(*p) || *p > math.MaxInt32 {
			return 0, false
		}
		return int(*p), true
	}
	in, ok1 := tokens(u.Input)
	out, ok2 := tokens(u.Output)
	cached, ok3 := tokens(u.CacheRead)
	if !ok1 || !ok2 || !ok3 {
		return nil
	}
	s := &ompSubagentSpend{usage: UsageSnapshot{InputTokens: in, CachedInputTokens: cached, OutputTokens: out}}
	if u.Cost != nil && u.Cost.Total != nil {
		if !validSpend(*u.Cost.Total) {
			return nil
		}
		s.cost, s.costKnown = *u.Cost.Total, true
	}
	return s
}

// ompCostSpend reads a progress row's cost (a number); nil when malformed.
func ompCostSpend(raw json.RawMessage) *ompSubagentSpend {
	if len(raw) == 0 {
		return nil
	}
	c, err := strconv.ParseFloat(string(raw), 64)
	if err != nil || !validSpend(c) {
		return nil
	}
	return &ompSubagentSpend{cost: c, costKnown: true}
}

func validSpend(v float64) bool {
	return v >= 0 && !math.IsNaN(v) && !math.IsInf(v, 0)
}

// nestedSpend is the spend of the task calls a subagent made itself.
func (e ompTaskEntry) nestedSpend(depth int) ompSubagentSpend {
	var s ompSubagentSpend
	for _, d := range e.ExtractedToolData.Task {
		s.add(ompSettledDetailsSpend(d, depth+1))
	}
	return s
}

// ompSettledResults is a settled call's per-subagent spend: each result's
// usage plus its nested task calls, or — when no result carries usage —
// details.usage, which is their sum (never both). An id-less result is
// keyed by toolCallID and its index, as its progress rows are; a nested
// call's (toolCallID "") by its position, its keys only telling its results
// apart.
func ompSettledResults(raw json.RawMessage, toolCallID string, depth int) (map[string]ompSubagentSpend, []string, ompSubagentSpend) {
	var d ompTaskDetails
	if depth > ompSubagentMaxDepth || len(raw) == 0 || json.Unmarshal(raw, &d) != nil {
		return nil, nil, ompSubagentSpend{}
	}
	per := map[string]ompSubagentSpend{}
	var order, all []string
	for i, r := range d.Results {
		var e ompTaskEntry
		if json.Unmarshal(r, &e) != nil {
			continue
		}
		k := e.key(cmp.Or(toolCallID, "r"+strconv.Itoa(i)))
		all = append(all, k)
		var s ompSubagentSpend
		if u := ompUsageSpend(e.Usage); u != nil {
			s.add(*u)
		}
		s.add(e.nestedSpend(depth))
		if s.empty() {
			continue
		}
		if _, dup := per[k]; !dup {
			order = append(order, k)
		}
		per[k] = s
	}
	if len(per) > 0 {
		return per, order, ompSubagentSpend{}
	}
	var total ompSubagentSpend
	if u := ompUsageSpend(d.Usage); u != nil {
		total = *u
	}
	if total.empty() {
		return nil, nil, ompSubagentSpend{}
	}
	return nil, all, total
}

// ompSettledDetailsSpend is the whole spend of one settled call's details.
func ompSettledDetailsSpend(raw json.RawMessage, depth int) ompSubagentSpend {
	per, _, total := ompSettledResults(raw, "", depth)
	for _, s := range per {
		total.add(s)
	}
	return total
}

// observeTaskEnd adds the spend of a task call's inline subagents, then
// that of rows that settled while the call ran and are not among them.
// The tokens go on the event (ApplyEvent sums them), the cost to the turn.
func (s *ompStream) observeTaskEnd(line []byte, ev *StreamEvent) {
	var end struct {
		ToolCallID string `json:"toolCallId"`
		Result     struct {
			Details json.RawMessage `json:"details"`
		} `json:"result"`
	}
	if json.Unmarshal(line, &end) != nil {
		return
	}
	pending := s.subPending[end.ToolCallID]
	delete(s.subPending, end.ToolCallID)
	var spend ompSubagentSpend
	per, keys, total := ompSettledResults(end.Result.Details, end.ToolCallID, 0)
	if per == nil {
		// A summed usage (or none): every listed subagent is covered by it.
		for _, k := range keys {
			s.markSubagent(k)
		}
		if !total.empty() {
			spend.add(total)
		}
	}
	for _, k := range keys {
		if sp, ok := per[k]; ok && s.markSubagent(k) {
			spend.add(sp)
		}
	}
	if pending != nil {
		for _, k := range pending.order {
			if s.markSubagent(k) {
				spend.add(pending.spend[k])
			}
		}
	}
	s.addSubagentSpend(spend, ev)
}

// observeTaskUpdate reads a task call's progress rows: a settled row is
// counted now when the call has already returned (a background job), else
// held for the call's end, whose results carry the token breakdown.
func (s *ompStream) observeTaskUpdate(line []byte) {
	if !bytes.Contains(line, []byte(`"tool_execution_update"`)) || !bytes.Contains(line, []byte(`"task"`)) {
		return // the cheap check first: streaming deltas are most lines
	}
	var upd struct {
		Type          string `json:"type"`
		ToolCallID    string `json:"toolCallId"`
		ToolName      string `json:"toolName"`
		PartialResult struct {
			Details json.RawMessage `json:"details"`
		} `json:"partialResult"`
	}
	if json.Unmarshal(line, &upd) != nil || upd.Type != "tool_execution_update" || upd.ToolName != "task" {
		return
	}
	var d ompTaskDetails
	if len(upd.PartialResult.Details) == 0 || json.Unmarshal(upd.PartialResult.Details, &d) != nil {
		return
	}
	_, running := s.toolArgs[upd.ToolCallID]
	var spend ompSubagentSpend
	for _, p := range d.Progress {
		var e ompTaskEntry
		if json.Unmarshal(p, &e) != nil || !e.settled() {
			continue
		}
		k := e.key(upd.ToolCallID)
		if s.subCounted[k] {
			continue
		}
		var row ompSubagentSpend
		if c := ompCostSpend(e.Cost); c != nil {
			row.add(*c)
		}
		row.add(e.nestedSpend(0))
		if row.empty() {
			continue
		}
		if running {
			s.holdSubagent(upd.ToolCallID, k, row)
			continue
		}
		s.markSubagent(k)
		spend.add(row)
	}
	s.addSubagentSpend(spend, nil)
}

// ompPendingRows are settled progress rows of a call still running.
type ompPendingRows struct {
	order []string
	spend map[string]ompSubagentSpend
}

func (s *ompStream) holdSubagent(toolCallID, key string, row ompSubagentSpend) {
	if s.subPending == nil {
		s.subPending = map[string]*ompPendingRows{}
	}
	p := s.subPending[toolCallID]
	if p == nil {
		p = &ompPendingRows{spend: map[string]ompSubagentSpend{}}
		s.subPending[toolCallID] = p
	}
	if _, seen := p.spend[key]; !seen {
		p.order = append(p.order, key)
	}
	p.spend[key] = row
}

// markSubagent records a subagent as counted; false when it already was.
func (s *ompStream) markSubagent(key string) bool {
	if s.subCounted == nil {
		s.subCounted = map[string]bool{}
	}
	if s.subCounted[key] {
		return false
	}
	s.subCounted[key] = true
	return true
}

func (s *ompStream) addSubagentSpend(spend ompSubagentSpend, ev *StreamEvent) {
	if spend.costKnown {
		s.cost += spend.cost
		s.costKnown = true
	}
	if ev != nil {
		ev.Usage.InputTokens += spend.usage.InputTokens
		ev.Usage.CachedInputTokens += spend.usage.CachedInputTokens
		ev.Usage.OutputTokens += spend.usage.OutputTokens
	}
}
