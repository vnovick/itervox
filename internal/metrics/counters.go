package metrics

import (
	"slices"
	"strings"
	"sync"
	"sync/atomic"
)

// Tracker request outcomes for TrackerRequest.
const (
	// TrackerOutcomeOK is an HTTP response that was not a rate limit (any
	// status: a 4xx/5xx is the adapter's to interpret).
	TrackerOutcomeOK = "ok"
	// TrackerOutcomeRateLimited is a call that ended in a typed rate-limit
	// error (in-call retries exhausted or the wait budget exceeded).
	TrackerOutcomeRateLimited = "rate_limited"
	// TrackerOutcomeError is a transport failure (no usable response).
	TrackerOutcomeError = "error"
)

// counterVec is a counter family keyed by a small, bounded set of label
// values. Label values must come from constants (reasons, adapters,
// outcomes) — never issue identifiers.
type counterVec struct {
	mu     sync.Mutex
	labels []string
	vals   map[string]*atomic.Uint64 // key: label values joined by \x00
}

func newCounterVec(labels ...string) *counterVec {
	return &counterVec{labels: labels, vals: map[string]*atomic.Uint64{}}
}

func (c *counterVec) get(values ...string) *atomic.Uint64 {
	key := strings.Join(values, "\x00")
	c.mu.Lock()
	defer c.mu.Unlock()
	v, ok := c.vals[key]
	if !ok {
		v = &atomic.Uint64{}
		c.vals[key] = v
	}
	return v
}

type counterSample struct {
	values []string
	value  uint64
}

// samples returns every series sorted by label values, for stable output.
func (c *counterVec) samples() []counterSample {
	c.mu.Lock()
	out := make([]counterSample, 0, len(c.vals))
	for k, v := range c.vals {
		out = append(out, counterSample{values: strings.Split(k, "\x00"), value: v.Load()})
	}
	c.mu.Unlock()
	slices.SortFunc(out, func(a, b counterSample) int {
		return slices.Compare(a.values, b.values)
	})
	return out
}

// Client error report outcomes for ClientError (CORE-048).
const (
	// ClientErrorOutcomeAccepted — the report was handed to the event loop.
	ClientErrorOutcomeAccepted = "accepted"
	// ClientErrorOutcomeRateLimited — refused by the route's rate limit.
	ClientErrorOutcomeRateLimited = "rate_limited"
	// ClientErrorOutcomeDropped — the event channel was full (503).
	ClientErrorOutcomeDropped = "dropped"
)

// ClientErrorKinds is the bounded label set for ClientError: anything else a
// client sends is counted (and reported) as "other".
var ClientErrorKinds = []string{"render", "error", "unhandledrejection", "schema", "other"}

var (
	clientErrors    = newCounterVec("kind", "outcome")
	workerExits     = newCounterVec("reason")
	trackerRequests = newCounterVec("adapter", "outcome")
	webhooks        = newCounterVec("tracker", "result")
	storePulls      = newCounterVec("trigger")
	tmuxSends       = newCounterVec("kind")
	guardrailBlocks = newCounterVec("kind")
	memoryFallbacks = newCounterVec("reason")
	relatedFallback = newCounterVec("reason")
	runTokens       = newCounterVec("kind")
	prOutcomes      = newCounterVec("outcome")
	egressDecisions = newCounterVec("outcome")
	goroutinePanics atomic.Uint64
	eventsDropped   atomic.Uint64
)

// Token kinds for RunTokens.
const (
	TokensInput      = "input"
	TokensOutput     = "output"
	TokensCacheRead  = "cache_read"
	TokensCacheWrite = "cache_write"
)

// RunTokens adds one finished run's tokens, by kind (Tokens*), to
// itervox_agent_tokens_total. Called once per run the event loop records in
// history; a kind the backend did not report adds 0.
func RunTokens(input, output, cacheRead, cacheWrite int) {
	for kind, n := range map[string]int{TokensInput: input, TokensOutput: output, TokensCacheRead: cacheRead, TokensCacheWrite: cacheWrite} {
		c := runTokens.get(kind) // every kind is exported, at 0 until reported
		if n > 0 {
			c.Add(uint64(n))
		}
	}
}

// PROutcome counts one pull request outcome transition the event loop
// recorded, by the state it reached: "open" (reopened), "merged",
// "closed" (unmerged) or "reverted".
func PROutcome(outcome string) {
	prOutcomes.get(outcome).Add(1)
}

// RunTokensCount / PROutcomeCount read one counter. Cross-package test
// readers; kept in production code (deadcode allowlist).
func RunTokensCount(kind string) uint64 { return runTokens.get(kind).Load() }

// PROutcomeCount reads one PR outcome counter (see RunTokensCount).
func PROutcomeCount(outcome string) uint64 { return prOutcomes.get(outcome).Load() }

// WorkerExit counts one worker exit processed by the event loop, labelled by
// its terminal reason (succeeded, failed, stalled, input_required, …).
func WorkerExit(reason string) {
	if reason == "" {
		reason = "unknown"
	}
	workerExits.get(reason).Add(1)
}

// TrackerRequest counts one tracker HTTP call (after its in-call retries)
// by adapter ("linear", "github") and outcome (TrackerOutcome*).
func TrackerRequest(adapter, outcome string) {
	trackerRequests.get(adapter, outcome).Add(1)
}

// Tracker webhook delivery results for Webhook (#131).
const (
	// WebhookAccepted — signed, parsed, and its issues queued for a refresh.
	WebhookAccepted = "accepted"
	// WebhookIgnored — signed but about nothing the store tracks (another
	// repository, a pull request, an event type it does not use).
	WebhookIgnored = "ignored"
	// WebhookBadSignature — missing or wrong signature; dropped.
	WebhookBadSignature = "bad_signature"
	// WebhookStale — Linear delivery outside the replay window; dropped.
	WebhookStale = "stale"
	// WebhookMalformed — signed but not a payload it can read; dropped.
	WebhookMalformed = "malformed"
)

// Tracker store pull triggers for StorePull (#131).
const (
	// StorePullCold — the first pull of a store with no data.
	StorePullCold = "cold"
	// StorePullInterval — the periodic pull (the safety net with webhooks).
	StorePullInterval = "interval"
	// StorePullWebhook — a pull a webhook asked for (an issue it could not
	// place by ID, or a refresh that failed).
	StorePullWebhook = "webhook"
	// StorePullView — one list read for a state set the store had no view
	// for yet.
	StorePullView = "view"
)

// Webhook counts one tracker webhook delivery by tracker ("linear",
// "github") and result (Webhook*).
func Webhook(tracker, result string) {
	webhooks.get(tracker, result).Add(1)
}

// StorePull counts one full list pull of the tracker store by trigger
// (StorePull*).
func StorePull(trigger string) {
	storePulls.get(trigger).Add(1)
}

// PreinitWebhooks exports tracker's delivery series at 0 for every result,
// and the store pull series.
func PreinitWebhooks(tracker string) {
	for _, r := range []string{WebhookAccepted, WebhookIgnored, WebhookBadSignature, WebhookStale, WebhookMalformed} {
		webhooks.get(tracker, r)
	}
	for _, t := range []string{StorePullCold, StorePullInterval, StorePullWebhook, StorePullView} {
		storePulls.get(t)
	}
}

// WebhookCount reads one webhook counter. A cross-package test reader;
// kept in production code (deadcode allowlist).
func WebhookCount(tracker, result string) uint64 { return webhooks.get(tracker, result).Load() }

// StorePullCount reads one store pull counter. A cross-package test reader;
// kept in production code (deadcode allowlist).
func StorePullCount(trigger string) uint64 { return storePulls.get(trigger).Load() }

// TmuxSend counts one write the Sessions panel made into a tmux pane (#178)
// by kind: "text" (a paste, with or without Enter) or "key".
func TmuxSend(kind string) {
	tmuxSends.get(kind).Add(1)
}

// GuardrailBlock counts one agent operation a guardrail refused (#204) by
// kind (internal/guardrails Kinds: branch, force_push, delete, tag,
// hook_bypass, self_merge, approval_rejected, approval_unavailable,
// lane_human, lane_rejected, patch_out). The caller passes only known kinds.
func GuardrailBlock(kind string) {
	guardrailBlocks.get(kind).Add(1)
}

// PreinitGuardrailBlocks exports kinds at 0.
func PreinitGuardrailBlocks(kinds ...string) {
	for _, k := range kinds {
		guardrailBlocks.get(k)
	}
}

// GuardrailBlockCount reads one guardrail block counter. A cross-package
// test reader; kept in production code (deadcode allowlist).
func GuardrailBlockCount(kind string) uint64 { return guardrailBlocks.get(kind).Load() }

// MemoryEmbeddingFallback counts one time memory search fell back to BM25
// because embeddings were not available: "timeout" or "error" (the
// embeddings request failed), "not_ready" (a run was selected before its
// query vector was warmed).
func MemoryEmbeddingFallback(reason string) { memoryFallbacks.get(reason).Add(1) }

// MemoryEmbeddingFallbackCount reads one fallback counter. A cross-package
// test reader.
func MemoryEmbeddingFallbackCount(reason string) uint64 { return memoryFallbacks.get(reason).Load() }

// RelatedEmbeddingFallback counts one time related work's text matching
// used BM25 where it fuses embeddings (docs/design/manager.md §3.2):
// "not_ready" (a selection whose issue, or an issue it matched, had no
// vector yet) or "timeout" / "error" (an embeddings request of an index
// build failed).
func RelatedEmbeddingFallback(reason string) { relatedFallback.get(reason).Add(1) }

// RelatedEmbeddingFallbackCount reads one related-work fallback counter. A
// cross-package test reader.
func RelatedEmbeddingFallbackCount(reason string) uint64 { return relatedFallback.get(reason).Load() }

// Egress decision outcomes for EgressDecision.
const (
	// EgressAllowed is a proxied connection to an allowlisted host.
	EgressAllowed = "allowed"
	// EgressRefused is a connection the egress proxy refused.
	EgressRefused = "refused"
)

// EgressDecision counts one decision of a sandboxed run's egress proxy
// (agent.egress) by outcome: EgressAllowed or EgressRefused. Never the host:
// label values stay bounded.
func EgressDecision(outcome string) {
	egressDecisions.get(outcome).Add(1)
}

// EgressDecisionCount reads one egress decision counter. A cross-package
// test reader; kept in production code (deadcode allowlist).
func EgressDecisionCount(outcome string) uint64 { return egressDecisions.get(outcome).Load() }

// GoroutinePanic counts one panic recovered on a daemon goroutine. The site
// is in the panic's own log line; the counter is unlabelled so an alert can
// fire on any increase without knowing every site in advance.
func GoroutinePanic() { goroutinePanics.Add(1) }

// EventDropped counts one orchestrator event that could not be delivered to
// the event loop (a full channel on a non-blocking send, or a bounded send
// that timed out). Unlabelled for the same reason as GoroutinePanic; the
// dropping site logs which event it was.
func EventDropped() { eventsDropped.Add(1) }

// ClientError counts one web client error report (CORE-048) by kind (one
// of ClientErrorKinds) and outcome (ClientErrorOutcome*).
func ClientError(kind, outcome string) {
	clientErrors.get(kind, outcome).Add(1)
}

// PreinitClientErrors exports every kind × outcome series at 0.
func PreinitClientErrors() {
	for _, k := range ClientErrorKinds {
		for _, o := range []string{ClientErrorOutcomeAccepted, ClientErrorOutcomeDropped, ClientErrorOutcomeRateLimited} {
			clientErrors.get(k, o)
		}
	}
}

// PreinitWorkerExitReasons exports reasons at 0 before the first exit, so a
// rate() over the family works from the first scrape.
func PreinitWorkerExitReasons(reasons ...string) {
	for _, r := range reasons {
		workerExits.get(r)
	}
}

// PreinitTrackerAdapter exports adapter's request series at 0 for every
// outcome.
func PreinitTrackerAdapter(adapter string) {
	if adapter == "" {
		return
	}
	for _, o := range []string{TrackerOutcomeOK, TrackerOutcomeRateLimited, TrackerOutcomeError} {
		trackerRequests.get(adapter, o)
	}
}

// TrackerRequestCount reads one tracker-request counter. A cross-package
// test reader (tracker tests); kept in production code (deadcode allowlist).
func TrackerRequestCount(adapter, outcome string) uint64 {
	return trackerRequests.get(adapter, outcome).Load()
}

// EventsDroppedCount reads the dropped-event counter. A cross-package test
// reader (orchestrator tests); kept in production code (deadcode allowlist).
func EventsDroppedCount() uint64 { return eventsDropped.Load() }

// ClientErrorCount reads one client-error counter. A cross-package test
// reader (server tests); kept in production code (deadcode allowlist).
func ClientErrorCount(kind, outcome string) uint64 { return clientErrors.get(kind, outcome).Load() }
