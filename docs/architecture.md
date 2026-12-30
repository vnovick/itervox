# Architecture Overview

```
┌──────────────────────────────────────────────────────────────┐
│                          itervox                             │
│                                                              │
│  ┌──────────┐   poll    ┌────────────────┐                   │
│  │ Tracker  │◄─────────│  Orchestrator  │                    │
│  │ (Linear/ │           │   event loop   │                   │
│  │  GitHub/ │           │  (1 goroutine  │                   │
│  │  memory) │           │   owns state)  │                   │
│  └──────────┘           └───────┬────────┘                   │
│                                 │ dispatch                   │
│                          ┌──────▼──────────┐                 │
│                          │     Workers     │ (N goroutines)  │
│                          │  agent.Runner   │                 │
│                          │  claude / codex │                 │
│                          │  / fake (tests) │                 │
│                          └─────────────────┘                 │
│                                                              │
│  ┌──────────┐  HTTP/SSE  ┌────────────────┐                  │
│  │  Web UI  │◄──────────│   HTTP server  │                   │
│  │ (React)  │           │   /api/v1/...  │                   │
│  └──────────┘           └────────────────┘                   │
│                                                              │
│  ┌──────────┐                                                │
│  │ CLI      │  itervox watch & quick actions, via the API    │
│  └──────────┘                                                │
└──────────────────────────────────────────────────────────────┘
```

## Key design principles

### Single-goroutine event loop

`Orchestrator.Run()` owns all dispatch state (running, paused, retrying,
input-required) in a single goroutine. Every mutation flows through a buffered
`o.events` channel of `OrchestratorEvent` values. This eliminates locks on the
core state machine and makes state transitions easy to reason about.

Worker goroutines (one per running issue) send `EventWorkerExited` back through
the channel when done. HTTP handler goroutines send events such as
`EventResumeIssue` and `EventTerminatePaused`. Workers must never mutate
`State` directly.

### `cfgMu` field guards

A small subset of `config.Config` fields can be mutated at runtime by the web
dashboard. `Orchestrator.cfgMu` (`sync.RWMutex`) guards exactly these:

- `cfg.Agent.MaxConcurrentAgents`
- `cfg.Agent.MaxRetries`
- `cfg.Agent.MaxSwitchesPerIssuePerWindow`
- `cfg.Agent.SwitchWindowHours`
- `cfg.Agent.SwitchRevertHours`
- `cfg.Agent.RateLimitErrorPatterns`
- `cfg.Agent.Profiles`
- `cfg.Agent.SSHHosts`
- `cfg.Agent.SSHHostDescriptions`
- `cfg.Agent.DepsAnalyzerProfile`
- `cfg.Agent.DispatchStrategy`
- `cfg.Agent.ReviewerProfile`
- `cfg.Agent.AutoReview`
- `cfg.Agent.InlineInput`
- `cfg.Tracker.ActiveStates`
- `cfg.Tracker.TerminalStates`
- `cfg.Tracker.CompletionState`
- `cfg.Tracker.FailedState`
- `cfg.Workspace.AutoClearWorkspace`
- `cfg.Automations`

All other `cfg` fields are read-only after startup. The single source of truth
is the cfgMu list in the project root `CLAUDE.md`.

### Snapshot access

`Snapshot()` acquires `snapMu.RLock` and returns a copy of `lastSnap`. HTTP
handlers consume the snapshot; they never read raw `State`. The
snapshot is rebuilt on the event loop after each state transition, then
broadcast to SSE subscribers via `OnStateChange`.

### Workspace isolation

Each issue gets a workspace under `~/.itervox/workspaces/<identifier>/` (or
`os.TempDir()/itervox_workspaces/...` if `$HOME` is unset). `workspace.Manager`
provisions directories; `workspace.Safety` enforces that agents cannot escape
to parent paths. `workspace.Worktree` and `workspace.Bare` support
git-worktree-based isolation, and `workspace.PR` / `workspace.Hooks` cover PR
branch and lifecycle hook execution.

### Per-run log isolation

Every daemon invocation generates a unique `AppSessionID` (16-byte
`crypto/rand` hex token), stamped on every `CompletedRun` and exposed as
`StateSnapshot.CurrentAppSessionID`. The Timeline page uses it to identify the
runs that belong to the current daemon session.

Within a run, each agent subprocess emits a `session_id`. The pipeline
(`formatBufLine` → `BufLogEntry.SessionID` → `IssueLogEntry.SessionID`)
preserves it so the Timeline's `extractSubagents` can filter the log down to a
single run when expanded.

### Input-required sentinel

WORKFLOW.md instructs the agent to emit the sentinel
`<!-- itervox:needs-input -->` on its own line when it needs human input.
`agent.IsSentinelInputRequired` (in `internal/agent/events.go`) detects it, and
`agent.FinalizeResult` (in `internal/agent/runner.go`) calls it to set
`TurnResult.InputRequired`. A 1-line wrapper `agent.IsContentInputRequired` is
kept as an alias for callers that don't go through `FinalizeResult`. The worker forwards
this to the orchestrator, which records the issue in
`State.InputRequiredIssues`. The dashboard's `ReviewQueueSection` surfaces
those issues so the user can supply guidance and resume. The parsers also
set `InputRequired` directly when an error result event reads as an input
request (a Claude `result` with `is_error`, a Codex `turn.failed`, matched by
`isInputRequiredMsg`). Such a turn is also `Failed`; the worker checks
`InputRequired` before `Failed`, so it exits `TerminalInputRequired`, and
builds the question from agent-written text, never from stderr (CORE-164).

### Configuration hot-reload

`workflow.Watch` (in `internal/workflow/watcher.go`) polls `WORKFLOW.md` once
per second (stamp: mtime, size, sha256) and waits for the file to stay
unchanged for 2 s before acting. When it settles it invokes the supplied
callback, which `cmd/itervox` wires to a run-context cancel and a full reload
of the orchestrator generation — which cancels in-flight agent turns.

Settings saves from the dashboard do **not** reload (CORE-116). They
apply the new value in memory under `cfgMu` and write `WORKFLOW.md` through
the locked patchers in `internal/workflow`, which register each write's
(pre, post) content hashes in a small process-local registry
(`internal/workflow/selfwrite.go`). At settle time the watcher skips the
reload only if the file moved from the content it last settled on to the
current content purely through that chain of this process's own writes.
An operator edit, a write by another `itervox` process, or an operator edit
mixed into the same window as a save still reloads. Settings whose consumer
only refreshes on reload (tracker active/terminal/completion states and the
project filter, which the tracker client copies per generation, and the
dashboard model refresh, which has no in-memory setter) write through
`workflow.WriteAndReload` and keep reloading.

Every `WORKFLOW.md` read-modify-write holds an in-process mutex and then an
`flock` on the sidecar `.WORKFLOW.md.lock` (CORE-149), so `itervox init
--update` and `itervox models refresh` — separate processes — cannot lose
updates against a running daemon. The sidecar is transient and gitignored by
`itervox init --update`; on Windows the same lock is a `LockFileEx` lock
(`internal/winflock`).

### Tracker abstraction

Linear, GitHub, and an in-memory backend all implement `tracker.Tracker`. The
orchestrator works exclusively with `domain.Issue` values, so the dispatch
logic is backend-agnostic.

## v0.2.0 Automation Queue And Dependency Surfaces

Automation dispatch keeps retryable runtime failures in event-loop-owned queue
state. If an automation trigger cannot start because there are no slots, a
per-state cap is full, the issue is already running/claimed, input is pending,
or blockers are unresolved, the event loop records an `AutomationQueueEntry`
instead of dropping the trigger attempt. Queue entries drain when worker
capacity and eligibility allow.

The queue is capped by `agent.max_automation_queue_length` (default `100`).
When the cap is reached, `AutomationQueueBackpressure` marks producers as
paused. New automation trigger intake stops, rejected one-shot attempts are
counted for audit, and existing queued work continues draining until the queue
falls below the low-water mark.

Dependency audit normalizes `issue.BlockedBy` into observable `blocked`,
`unknown`, and `unblocked` states. Linear blockers come from native relations
and sub-issues (children block their parent); GitHub blockers come from
issue-body phrases (`blocked by`/`blocked on`/`depends on`/`depends upon`/
`requires`/`waiting on`/`waiting for` + `#123` reference lists). Unknown
blocker state remains unresolved. A PR merge does not unblock dependents until
the tracker later reports the blocking issue as terminal/closed/done.

Core dependency audit is read-only. It can emit a `blockers_resolved`
automation event when all blockers become terminal, but it does not mutate
Linear or GitHub state directly. Tracker state changes remain explicit
dashboard actions or opt-in automations with profile permissions.

The dashboard Deps tab is a display-only React Flow graph of issue dependency
relationships. Edge direction is blocker -> blocked issue. Nodes show tracker,
running, queued, terminal, blocked, unblocked, and unknown badges. Clicking a
node reuses the existing issue-detail panel path.

The full editable Trigger -> Automation -> Profile -> Worker canvas remains a
v0.2.1+ concern; the v0.2.0 Deps graph is only an issue dependency
visualization.

## v0.2.0 Track B — Schema 2, file-backed profiles, and HEARTBEAT.md

### Schema 2 startup validation

Itervox runs on **schema 2** WORKFLOW.md files exclusively.
`internal/config/validate.go` requires `itervox_schema_version: 2` at the top
of every `WORKFLOW.md`. The daemon emits `MissingWorkflowSchemaMessage` and
refuses to start when the marker is absent or set to an unsupported version.
Migration is non-destructive: `itervox init --update --workflow WORKFLOW.md`
extracts inline `agent.profiles.<name>.prompt` content into per-profile
`INSTRUCTIONS.md` files, generates starter `SOUL.md` files, writes a
`WORKFLOW.md.bak`, patches the root `.gitignore` so `.itervox/agents/**` is
committable, and stamps `itervox_schema_version: 2` on the migrated file.
The rewrite edits the YAML node tree (`yaml.v3` `Node`) rather than
re-marshalling a map, so comments, key order, scalar styles and the file's
indent width are preserved; `itervox_schema_version: 2` is inserted as the
first key and only the migrated keys change (#71).

### Built-in profile registry

In addition to operator-authored profiles on disk, Itervox ships built-in
profiles embedded into the binary via `internal/profiles/registry.go`. The
first built-in is **`merge-bot`** at `internal/profiles/builtin/merge-bot/`.
Operators reference a built-in by name (`agent.profiles.merge-bot: {}` in
`WORKFLOW.md`) and the loader resolves SOUL/INSTRUCTIONS content from the
embedded `embed.FS`. File-on-disk content always wins — copying
`.itervox/agents/merge-bot/SOUL.md` to disk lets the operator customise
tone while still getting the embedded defaults for unset files. The
default `command`, `backend`, and `allowed_actions` for built-ins live in
`builtinDefaults` and apply only when the operator does not override them.
`itervox init` and `itervox init --update` scaffold built-in files to
disk; `itervox doctor` enumerates the shipped built-in profile list.

### SOUL.md / INSTRUCTIONS.md prompt assembly

Profile content lives in `.itervox/agents/<name>/` and is referenced from
the profile (`agent.profiles` in `.itervox/settings.jsonc`, or in
`WORKFLOW.md`'s front matter) via `agent.profiles.<name>.soul_file` and
`instructions_file`.

Assembly order at dispatch time (from `internal/orchestrator/worker.go`):

1. **Per-issue Liquid template** — rendered with `domain.Issue` fields by
   `internal/prompt`. The strict-variables engine rejects undefined references.
2. **`## Prior Agent Handoffs`** block (if any) — file-backed agent handoff
   content read from `<workspace>/.itervox/handoff/*.md` in chronological
   order, budget-truncated. See **Agent handoff** below.
3. **`## Run Context`** block — `run.timestamp` and `run.handoff_path` for
   this dispatch. The agent uses these to write its own deliverable.
4. **`## Rules`** block (#157) — the layered rules in scope for the run's
   project, profile and backend, must rules first. `internal/rules` reads
   `~/.itervox/rules.json`, `.itervox/rules.json` and
   `.itervox/rules.local.json` again at every dispatch (`startRun`), so an
   edit applies to the next run; the run records the set's hash and ids.
   Omitted when a template prints `{{ rules }}` (or a field of it) itself.
   The dependency analyzer gets the same block at the top of its prompt.
5. **`## Memory`** block (#202) — managed memory: `internal/memory` reads
   `~/.itervox/memory.json` (private) and `.itervox/memory.json` (project
   shared) again at every dispatch (`startRun` → `runHandle.memory`), keeps
   the active entries whose profiles match, always includes the pinned ones
   and adds the rest ranked by lexical overlap with the issue within
   `memory.token_budget` (and what the rules leave of
   `memory.prompt_share_tokens`). The run records the entry ids
   (`CompletedRun.MemoryIDs`) and the selection is a prompt-digest
   component. The worker's `EventMemoryUsed` makes the event loop hand the
   `lastUsed`/`useCount` rewrite to a goroutine joined by `Run` (`memoryWg`).
   Lessons (#203) are proposed entries (never in this block until approved):
   the event loop detects corrections (input replies, steering) and
   failed-then-succeeded runs, rate-limits per issue in `State`, and a
   `lessonWg` goroutine drafts them (a budgeted `agent.Runner` call to the
   lesson profile's backend, or `memory.TemplateDraft`) and writes the
   proposal, reporting back with `EventLessonDrafted`.
6. **SOUL.md** — compact identity ("who you are"), appended via
   `renderProfilePromptBlocks`.
7. **INSTRUCTIONS.md** — operational rules, checklists, including the
   "Handoff Protocol" section that points at `run.handoff_path`.
8. Optional appends: automation instructions, action context, sub-agent
   roster, first-turn PR context.

The concatenated result is passed to the agent subprocess. Inline `prompt:`
fields are rejected at config load; this is enforced by validation tests, not
silent fallback.

### Agent handoff (`.itervox/handoff/`)

`internal/orchestrator/handoff.go` implements file-backed handoff for chained
profiles. Each worker run writes a Markdown deliverable to
`.itervox/handoff/<ISO8601-timestamp>_<profile-name>.md` on the issue's
worktree branch; subsequent workers see all prior deliverables prerendered
into their prompt.

**Key functions:**

- `handoffRunTimestamp(t time.Time)` returns an ISO8601 timestamp with `:`
  replaced by `-` so the value is filename-safe and lexicographically equal
  to chronological order. The orchestrator generates one timestamp per worker
  dispatch and exposes it as `run.timestamp`.
- `handoffPathFor(timestamp, profileName)` builds the canonical handoff path.
  Profile names are slugified (spaces → hyphens); empty names fall back to
  `agent`.
- `buildHandoffContextBlock(wsPath, budget)` reads every `.md` file in
  `<wsPath>/.itervox/handoff/`, sorts by filename (chronological), applies the
  budget (`agent.handoff_budget_bytes`, default 30 KB; the first handoff and
  the newest are kept, the ones between dropped from the oldest with a
  truncation marker, #369), and
  returns a `## Prior Agent Handoffs` Markdown block. Files with the
  `.partial.md` suffix are included and explicitly marked.
- `buildRunContextBlock(timestamp, handoffPath)` builds the `## Run Context`
  block agents read to know where to write.
- `markHandoffPartial(wsPath, handoffRelPath)` renames a specific in-flight
  file to `<basename>.partial.md`. No-op when the file does not exist.
- `markLatestHandoffPartial(wsPath, profileName)` finds the most recent
  matching `<*>_<profile>.md` by mtime and renames it. Filesystem-driven so
  the orchestrator does not need to remember each worker's run timestamp.

**Partial rename hooks** live in `event_loop.go`. The orchestrator's
`markFailedHandoffPartial` runs on the `TerminalFailed` branch (excluding
`context.Canceled` orchestrator-initiated stops). `markStalledHandoffPartial`
runs on the `TerminalStalled` branch. `TerminalSucceeded` and
`TerminalInputRequired` do not rename — success is a clean handoff,
input-required is a pause that will resume.

**Workspace clear under handoff:** the orchestrator now treats workspace
cleanup as terminal-state-only. `cfg.Workspace.AutoClearWorkspace` fires when:

- A worker exits `TerminalSucceeded` AND no auto-review is queued. If
  `cfg.Agent.AutoReview` + `cfg.Agent.ReviewerProfile` are set, the clear is
  deferred to the reviewer's own `TerminalSucceeded` handler.
- A worker exits `TerminalFailed`, retries are exhausted, no rate-limited
  recovery is queued, and the issue moves to `cfg.Tracker.FailedState`.

Workspace is preserved across retries, input-required pauses, stalls, and any
mid-pipeline state transitions so handoff files accumulate across the chain.

### IssueStatusHistory ledger

`internal/orchestrator/status_history.go` keeps a per-issue ledger of state
transitions sourced from tracker observation, dashboard actions, worker
lifecycle moves, automation moves, and system cleanup. The per-issue slice is
capped at `maxIssueStatusHistory = 50`. The outer map is bounded by an
event-loop janitor (`pruneIssueStatusHistory`) that drops entries whose
identifier is absent from the candidate set AND whose most-recent change is
older than `issueStatusHistoryRetention` (default 7 days). Live issues are
preserved regardless of age. Janitor runs at the tail of every `onTick`.

The latest finished review shown in issue detail (`ReviewVerdicts` and
`ReviewOutcomes`, #135) shares this retention: `pruneReviewLedgers` keeps an
untracked issue's verdicts and outcome while it still has a status-history
entry, and drops them with it. `ReviewChainIndex`, the in-flight marker, is
not retained that way, so an abandoned chain's marker is still pruned as soon
as the issue is untracked and no review is mid-chain.

The ledger is session-local in v0.2.0. Cross-restart persistence is gated on
the queue-persistence v2 envelope described in the next section.

### v2 envelope queue persistence (todolist4 A.2)

Automation queue writes are wrapped in a versioned envelope:

```
{
  "schema_version": 2,
  "daemon_instance_id": "itervox-<pid>-<bootns>",
  "payload": { ... automationQueueStateDisk ... },
  "payload_sha256": "<hex>"
}
```

`EncodeQueueEnvelope` / `DecodeQueueEnvelope` (`internal/orchestrator/queue_persistence_envelope.go`)
own the serialisation. The reader peeks the top-level `schema_version` via
`IsQueueEnvelopeShape` — when absent, the file is treated as a legacy v1 raw
payload for back-compat. Mismatched `schema_version`, mismatched `payload_sha256`,
or a corrupt envelope move the file to `<path>.quarantine` instead of being
silently consumed. A mismatched `daemon_instance_id` is logged as a warning
but still loads, since the persistence file is local to a single repo and
not synchronised across processes.

### `pr_merged` automation trigger (P1)

Sibling of `pr_opened`. Compiled into `compiledAutomationSet.prMerged` by
`cmd/itervox/automations.go::compileAutomations` and installed via
`Orchestrator.SetPRMergedAutomations`. The daemon-side `merge_pr` action's
success path emits the trigger through `orchestratorAdapter.EmitPRMerged →
Orchestrator.DispatchPRMergedAutomations`. Per-(issue, PR URL, automation ID)
dedup ledger on `State.PRMergedDispatched`; `AutomationDispatchesPRMergedTotal`
and `AutomationDroppedPRMergedDedupTotal` counters surface dispatch
telemetry.

### PR-event triggers (#173)

`pr_check_completed`, `pr_synchronized`, `pr_review_submitted` and
`pr_mergeable_changed` fire on GitHub activity on a **managed** PR: one whose
URL a run's exit carried (`RunEntry.PRURL`, plus `RunEntry.HeadSHA`, the
remote-tracking head the run left). The event loop records it in
`State.ManagedPRs` (`recordManagedPR`, on `EventWorkerExited`).

```
 GitHub webhook (POST /api/v1/webhooks/pr-events)   poll of open managed PRs
        │ prwatch.Handler (HMAC check)                 │ prwatch.Watcher.Poll (ETag/304)
        └───────────────► prwatch.Event ◄──────────────┘
                              │ cmd/itervox prEventSink: issue by identifier
                              ▼
        Orchestrator.DispatchPREventAutomations (off-loop: rule + PR filters)
                              │ EventDispatchAutomation (one per matching rule)
                              ▼
        event loop: dispatchOrQueueAutomation → claimPREventDedup
          managed for this issue? predates the recording run? head/mergeable
          changed for this rule (State.PREventBaselines)? key already in
          State.PREventDispatched? → start / queue / drop
```

`internal/prwatch` imports only stdlib, `metrics` and `tracker` (for the
rate-limit snapshot type); it never decides dispatch. `ManagedPRs`,
`PREventDispatched` and `PREventBaselines` are event-loop state, persisted
together to `pr_events.json` by the ledger writer from `storeSnap`, and pruned
by `pruneTerminalRuntimeLedgers` when the issue turns terminal. The watcher
reads the managed PRs from the last snapshot (`Orchestrator.ManagedPRs`), never
from live state.

### `itervox doctor` (P0-D / P0-G)

A preflight subcommand that runs WORKFLOW.md schema validation + dispatch
checks without starting the daemon and reports binary-resolution drift
between the running daemon's binary (`os.Executable()`) and whatever
`which itervox` resolves on the daemon's PATH. The report also lists the
shipped built-in profile names (`profiles.Names()`) and surfaces any
existing `.itervox/STARTUP_ERROR.md`. Exits non-zero on schema failure,
binary drift, version mismatch, or a present startup-error marker.

On a GitHub tracker it also lists the repository's labels through the
tracker client and reports every configured state label that is missing
(`cmd/itervox/doctor_labels.go`, #75), because a state whose label does not
exist matches no issue and fails silently. Missing labels exit `1`; an API
error is reported and never fails doctor. `itervox doctor --fix` creates the
missing labels after a `[y/N]` prompt (`--yes` for non-interactive runs).

On startup config-load failure the daemon writes
`.itervox/STARTUP_ERROR.md` (timestamp, workflow path, YAML/schema diagnostic,
suggested fix) before exiting via `fatalExit(1)`, then clears the file on
the next healthy boot. Operators running the daemon under nohup / launchd
get a durable record of what broke.

### `cmd/itervox/heartbeat.go` — `.itervox/HEARTBEAT.md`

A human-readable daemon liveness file. Written on startup and refreshed after
state changes at a bounded interval (default 15 s) via
`atomicfs.WriteFile(path, content, 0o644)`. The file records:

- active workflow path and `itervox_schema_version`
- dashboard URL and tracker/project
- tracker sync status (`## Sync`, #117): mode, last pull, lag and its warn
  threshold, pending writes, next push, last sync error. Also rewritten when
  the sync status changes, so `itervox doctor` reads a current last pull
- the off-loop tracker poll (`- Poll:` under `## Tracker`, #187): ok with the
  last duration, running for Xs, slow, or degraded by the tracker breaker
- agent capacity (running / max)
- automation queue pressure (length / max, paused producers, recent rejects)
- dependency audit summary (blocked / unknown / unblocked counts)
- input-required count and retry count
- last notable error

The file is gitignored as transient runtime state. Do NOT commit. Operators
typically wire it into `tail -f` or a monitoring dashboard for ops visibility
without needing to scrape `/api/v1/state`.

## Request flow (web dashboard → agent dispatch)

```
Browser POST /api/v1/issues/:id/resume
  → server.Handler (HTTP goroutine)
  → orch.ResumeIssue()
  → o.events <- EventResumeIssue          (non-blocking send)
  → Orchestrator event loop receives
  → removes issue from PausedIdentifiers / InputRequiredIssues
  → next reconcile dispatches the issue
  → go runWorker(workerCtx, issue, ...)
  → agent.Runner.RunTurn() spawns claude or codex subprocess
  → streams parsed events (text, tool_use, session_id, ...) back
  → FinalizeResult applies the input-required sentinel check
  → EventWorkerExited sent to o.events
  → state updated, snapshot rebuilt
  → OnStateChange → SSE broadcast → React store patch
```

## Packages

| Package | Responsibility |
|---|---|
| `cmd/itervox` | Entry point; loads WORKFLOW.md, wires orchestrator, server and `workflow.Watch`; the terminal client commands (`itervox watch`, quick actions) talk to a running daemon over its API |
| `internal/orchestrator` | Single-goroutine event loop, dispatch, reconcile, state machine, reviewer, retries |
| `internal/agent` | `Runner` interface, claude and codex subprocess runners, stream parsing, sentinel detection, log tailer, fake runner for tests |
| `internal/tracker` | `Tracker` interface plus normalize helpers and an in-memory backend |
| `internal/tracker/linear` | Linear GraphQL client |
| `internal/tracker/github` | GitHub REST client |
| `internal/domain` | Shared value types (Issue, TurnResult, etc.) |
| `internal/config` | WORKFLOW.md config struct, validation, env-var resolution, defaults (incl. workspace root) |
| `internal/workflow` | WORKFLOW.md loader and content-hash file watcher |
| `internal/workspace` | Workspace provisioning, path safety, git worktree / bare-clone helpers, PR branches, lifecycle hooks |
| `internal/prompt` | Liquid template rendering for agent prompts |
| `internal/rules` | Layered JSONC rules (#157): read, merge (user `must` rules locked), scope filter, `## Rules` block and `{{ rules }}` binding, comment-preserving saves for the Rules editor |
| `internal/logbuffer` | Per-issue ring buffer for live log streaming |
| `internal/prdetector` | Detects PR URLs in agent output |
| `internal/app` | Cross-cutting business logic (e.g. `EnrichIssue`) |
| `internal/server` | chi-based HTTP API, SSE broadcaster, embedded web assets |
| `internal/templates` | WORKFLOW.md scaffolding and human-input template |
| `internal/templates/scaffold` | Registry of `itervox init --template` starter templates (`minimal`, `full`, `rate-limit-fallback`, `pr-review`, `daily-qa`) and their one-line summaries; `cmd/itervox/init_templates.go` renders each template's profiles, review settings, backend fallback and automations |
| `internal/logging` | slog setup and shared logging helpers |
| `internal/profiles` | Built-in profile registry: `embed.FS` of `builtin/<name>/{SOUL,INSTRUCTIONS}.md` plus per-profile `Default{Command,Backend,Actions}` |
| `internal/depsanalysis` | Dependency analyzer sidecar — async job that runs an analyzer profile over the snapshot graph and caches results |
| `internal/evals` | Profile evaluation suite (`Scenario`, `Recording`, `Judge`, `Report`). Recorded mode replays `internal/evals/fixtures/<profile>/<scenario>/recording.jsonl` in `make evals-fast`; live mode (`RunLive`, #189) runs each scenario against a real agent CLI with the prompt from `orchestrator.ComposeEvalPrompt` inside a `gh`/`itervox` shim sandbox, behind `ITERVOX_EVALS_LIVE=1` and a per-run budget. See [evals.md](evals.md) |
| `internal/evals/cli` | The evals command line (`recorded`, `live`, `record`, `promote`) shared by `itervox evals` (released binary; scenarios from `-fixtures`, `.itervox/evals/fixtures` or the built-in fixtures embedded in `internal/evals`) and `cmd/itervox-evals` |
| `cmd/itervox-evals` | Developer CLI for evals (a thin wrapper over `internal/evals/cli` with the repository's paths as defaults): `recorded`, `live`, `record` (writes `recording.candidate.jsonl`) and `promote`; driven by `make evals` / `evals-live` / `evals-record` / `evals-promote` and `.github/workflows/evals-live.yml`. `recorded`, `live` and `record` save the judged report to `.itervox/evals/<ISO8601>.json` (#201), which the daemon serves read-only at `GET /api/v1/repo/evals`. Not part of the released binary; release users run `itervox evals` |
| `internal/agentactions` | Short-lived per-run bearer grant store for the `/api/v1/agent-actions/*` routes |
| `internal/atomicfs` | Tmp-file + fsync + rename helpers; used for every WORKFLOW.md mutation, scaffold write, pidfile, and queue persistence file |
| `internal/automationconfig` / `internal/automationdef` | Helper packages for automation YAML parsing and rule definitions |
| `internal/schedule` | Cron parsing for the `cron` automation trigger and the legacy `schedules:` block |
| `internal/skills` | Capability inventory scanner for the Repo Analysis → Capabilities surface |
| `web/` | React 19 + Vite + TypeScript dashboard, embedded into the binary via `internal/server/embed.go` (`go:embed web/dist`) |
