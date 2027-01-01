# CLAUDE.md — itervox

## What this project is

**Itervox** is a long-running daemon (Go 1.26.9) that implements the
[OpenAI Symphony spec](https://github.com/openai/symphony/blob/main/SPEC.md).
It polls Linear, GitHub Issues or local Markdown issue files (`tracker.kind: local`), spawns Claude Code or Codex agents per issue, and
provides a live Kanban web dashboard (React/Vite) and terminal client commands
(`itervox watch`, a read-only live panel, and the quick actions) over its API.

Config lives in JSONC settings layers (`~/.itervox/settings.jsonc` <
`WORKFLOW.md` front matter < `.itervox/settings.jsonc` <
`.itervox/settings.local.jsonc`), merged in `config.Load`
(`internal/config/layers.go`), plus a Liquid prompt template: `WORKFLOW.md`'s
body, or the Markdown file `agent.prompt_file` names. Every section is a
settings section; `WORKFLOW.md` (the format Itervox started from, OpenAI
Symphony's) still holds the schema line and is read when present
(docs/design/settings-only.md plans making it optional). `itervox config show`
explains where each value came from. The binary is a single static Go
executable.

---

## Build and test

```bash
# Full build (web → Go binary)
make build

# All checks (mirrors CI): fmt + vet + lint + Go race tests + web coverage/build
make verify

# Go tests only (always run with -race)
go test -race ./cmd/... ./internal/...

# Single package
go test -race ./internal/orchestrator/...

# Orchestrator + tracker tests repeated under CPU saturation (#126; slow,
# not part of verify; CI runs it nightly and on the `ci:chaos` label)
make chaos   # CHAOS_COUNT / CHAOS_RUN / CHAOS_PACKAGES / CHAOS_CPU to narrow

# Frontend
cd web && pnpm install --frozen-lockfile && pnpm test:coverage
pnpm build   # production bundle

# Dev workflow: Go binary (in a project directory with WORKFLOW.md) + Vite
go build -o itervox ./cmd/itervox
cd web && pnpm dev   # HMR at localhost:5173, proxies /api/* to localhost:8090
```

Git hooks (lefthook) run `go vet`, `golangci-lint`, `tsc --noEmit`, ESLint,
Prettier on pre-commit; full test + build suites on pre-push.

Testing specifics not obvious from the commands above:
- **Terminal command tests** (`itervox watch`, quick actions) run against a
  fake daemon (`newFakeDaemon`, `fakeFeed`) and assert on printed text or JSON
  lines; there are no golden files. The terminal UI (`internal/statusui`,
  `--tui`, `make tui-golden`) was removed in #240: `--tui` prints a pointer to
  `itervox watch` and exits 2. `TestWatchNeverChangesTerminalMode` (Linux,
  real pseudo-terminal) fails if watch changes the terminal mode or reads stdin.
- **Integration tests** that hit a real tracker API are gated behind a build
  tag; they are NOT run by default with `go test ./...`.
- **Frontend tests** use Vitest + Testing Library. Coverage gates live in
  `web/vitest.config.ts`; `pnpm test:coverage` is the canonical entry point.

---

## Architecture — critical invariants

### Orchestrator is a single-goroutine state machine

All state mutations happen in ONE goroutine — the `select` loop inside `Run()`.
Workers communicate back via `o.events chan OrchestratorEvent`.

**Key rule: never mutate `State` from a worker goroutine.** Only send events.

```
  tick / HTTP / ctx.Done
          ↓
  ┌── orchestrator event loop (single goroutine) ──┐
  │   select { case ev := <-o.events: ...  }        │
  └────────────────────────────────────────────────┘
              ↑ OrchestratorEvent
  ┌── worker goroutine (one per issue) ──────────────┐
  │   runs claude/codex subprocess                   │
  │   sends EventWorkerExited on completion          │
  └──────────────────────────────────────────────────┘
```

### Runs have an ID and a lifecycle (#125)

Every dispatch calls `startRun` (`internal/orchestrator/run.go`), which gives the
Running entry a `RunID` (also its log `SessionID`) and puts the run handle in the
worker's context. Every `EventWorkerUpdate`/`EventWorkerExited` the worker sends,
and every synthetic exit reconcile or stall detection sends, carries that
`RunID`. The loop applies an event only to the run it names: an exit or update
from a superseded run (stopped, then the issue dispatched again) changes nothing.
`State.LatestRun` keeps a `RunRecord` of each issue's most recently dispatched
run after its Running entry is gone, so a late exit is still recognised as
superseded once its replacement has itself exited (and left a retry behind).
`RunEntry.Phase` (`dispatched → running → finishing → exited`) is event-loop
state. The worker reports `finishing` through its run handle (`markFinishing`)
before it moves the issue to `completion_state` and before it sends its exit;
reconcile and stall detection fold that in with `observeFinishing` and leave a
finishing run to its own exit. Do not key new run bookkeeping by issue ID alone.

The exit handler identifies the finishing run with `finishedRun`: the live
entry, else the run's record (#127). The record carries its kind, profile (a
reviewer's chain step), whether reconcile or stall detection stopped it
(`markRunStopped`; a stopped run's late success starts no review), and whether
its own exit was handled. A run that continues a reviewer carries the reviewer
itself: `RetryEntry.ReviewerProfile`, `PausedSessionInfo.Reviewer`, and
`Reviewer` on the input-required entries (persisted), which `dispatchRun` and
the input resume turn back into a reviewer `RunEntry`. A reviewer never writes
the operator's per-issue profile override (`issueProfiles`). Do not add a
per-issue side map to recover what a run was; put it on the run or on the
entry that continues it.

### The hub runs outside the event loop

The itervox hub (`internal/hub`, #228) runs inside a daemon process on its own
goroutines and listener, never inside the orchestrator event loop, and never
reads or mutates the hosting project's `State` or `cfg`. It reaches its own
project only over that project's HTTP API, exactly like any other member
(`cmd/itervox/hub_wiring.go` starts it once, after the first config load;
`hub.*` settings are load-time and NOT in the cfgMu allowlist). Its proxy
checks a hub token against the member's own route scope table
(`GET /api/v1/route-scopes`), so a new daemon route needs nothing in the hub —
but an access class other than the four scopes, `public` and `agent_grant`
is refused by the proxy (fail closed). Hub goroutines defer
`recoverHubGoroutine` (`make no-bare-go` accepts it): a hub panic ends that
goroutine, never the daemon. Notification routing (#229) is hub state too:
`~/.itervox/hub/notifications.json` routes each kind per project to the
`push`/`slack`/`desktop` channels; a channel implements `hub.Channel`
(delivery only) and is registered through `hub.Config.Channels` — it never
re-implements routing, snooze or digests (`NotificationSettings.Route`).
Slack (#230, `internal/hub/slack`) is a channel that is also a
`hub.InteractiveChannel`: the hub runs it only while serving (it holds the
workspace's single Socket Mode connection) and hands it `hub.MemberActions`,
which call a member's own API with the hub's member token behind the member's
route table (viewer/operator routes only — fail closed). Every Slack action
needs an allow-listed Slack user (`hub.slack.allowed_users`, empty = nobody),
a value the hub signed (HMAC binding project, member, issue, run, kind), a
still-pending request and a first use; a reply is provide-input with
`via: "slack"`, never `fromAgent`. A plan's questions (`plan_questions`,
#409, `internal/hub/slack/plan.go`) get a reply box signed as `kindPlan`
for the plan's revision; its reply is read by `internal/planreply` and
sent to the member's `POST .../plan/continue` with that `revision` and
`via: "slack"` after the same checks and a re-read of the plan
(`GET .../plan`) — never approve or split, which stay on the Plan tab.
The channel remembers each plan post (`planRef`, hub-side like the request
refs: bounded, expiring with the action TTL, a newer post of the issue in
the same thread replacing the older): with `drafts: personal` the first
allowed person's message in its thread answers the plan the same way
(`planFromThread`; a thread holding a waiting question too is refused as
ambiguous), and a `plan_answered` notification (Slack-only by default)
marks the posts whose revision the re-read plan no longer asks and posts
nothing (`closePlanPosts`). `/itervox stop` and `/itervox halt`
(#375) need only the allow-listed user (no signed value: like `steer`, the
target resolves to a current member) and reach the member's operator
cancel and halt routes with `hub.WithCaller` naming the Slack user, which
`MemberActions.Call` sends in the hub caller header (dropped when the
member would not accept it); a member trusts that header only from a
`KindHub` token. A drafted answer (`input_suggested`, a
notification kind routed to Slack by default) is posted in its question's
thread with a box that opens with the draft (`internal/hub/slack/drafts.go`);
the box is signed like any reply box, and the channel's per-request message
refs (bounded, expiring with the action TTL) are hub-side state used only to
thread the draft and mark both messages answered. With `hub.slack.drafts:
personal` (load-time, not in the cfgMu allowlist) the draft goes instead to
each signed-in allowed person's own message box, through Slack's MCP server
with that person's user token (`personal.go`, `mcp.go`: the tool is found
with `tools/list`, bounded timeouts, and any failure posts the ready-to-send
reply), and the first message an allowed person writes in a pending,
non-approval question's thread is the answer (`thread.go`): bound by the
request refs (posted channel, question ts and the question's digest) instead
of a signed value, claimed once per question message, and sent as
provide-input with `via: "slack"`. Message events are filtered on the Socket
Mode reader before any goroutine is taken, and their text is never logged.
Slack tokens live in `~/.itervox/hub/.env`, never in settings or logs: the
app and bot tokens, and for personal drafts the app's client ID and secret
and each person's user token, `ITERVOX_SLACK_USER_TOKEN_<user ID>`, written
by `itervox hub slack connect` (`cmd/itervox/hub_slack_connect.go`: OAuth
with PKCE and the app's credentials, endpoints from the MCP server's metadata
and on slack.com only, allow-listed users only; `disconnect` removes and
revokes) and re-read by the hub for each draft.

### `orchestrator.State` is a value type

`State` is a plain struct passed by value into reconcile/dispatch functions.
No mutex is needed for `State` fields — only the event loop writes them.

### Queue, dependency audit, and status ledgers are event-loop state

`AutomationQueue`, `AutomationQueueOrder`, `AutomationQueueBackpressure`,
`DependencyAudit`, `DispatchPressure`, and `IssueStatusHistory` are normal
`orchestrator.State` fields. They follow the same rule as `Running`, `RetryQueue`, and other state:
only the event loop mutates them.

- Automation producers send `EventDispatchAutomation`; the event loop decides
  whether to start immediately, enqueue, coalesce, drop, or record backpressure.
- Queue persistence is local runtime state under `.itervox/`; do not persist it
  through tracker comments or the dashboard store.
- Dependency audit is read-only with respect to Linear/GitHub. It can emit the
  `blockers_resolved` automation trigger when blockers transition to terminal,
  but tracker state moves require explicit automation policy plus a profile with
  `move_state`.
- Inferred (LLM-detected) edges soft-gate dispatch: a confidence threshold,
  a staleness window, and a per-issue operator override (`State.DepsOverrides`)
  all factor into `InferredDepEntry.Gating`; tracker-declared blockers
  (`DependencyAudit`) stay hard blocks regardless. The dependency graph is
  derived solely from `orchestrator.State.InferredDeps` (event-loop
  reconciled) plus `DependencyAudit` — `cmd/itervox` no longer reads the
  deps-analyzer sidecar for the dashboard graph.
- The dashboard Deps tab derives from snapshot dependency graph rows, not a
  parallel frontend dependency store. Its only mutation surface is the
  per-issue inferred-blockers override, which goes through the documented
  `POST`/`DELETE /api/v1/issues/{identifier}/deps-override` endpoints →
  `SetDepsOverride` → `EventSetDepsOverride` in the event loop; the tab never
  mutates dependency state directly.
- Issue status history is bounded runtime-session history unless future work
  explicitly adds restart durability.
- `RecentFailures` (CORE-046) is a bounded (100) event-loop ring. Off-loop
  producers (ledger writer, outbox flusher, recovered panics, the
  `/api/v1/client-errors` handler, a worker whose shared bare-clone fetch
  failed — #195, deduplicated in `internal/workspace` until a fetch
  succeeds) call `Orchestrator.RecordFailure`, a
  NON-blocking send of `EventFailureRecorded`; a dropped failure is counted,
  never re-sent. Messages come from classified errors only (never agent
  output or prompt text) and are redacted before truncation. Not persisted;
  `cmd/itervox` carries it across `WORKFLOW.md` reloads via
  `SeedRecentFailures`.
- `BackendHealth` (CORE-053) is the per-(backend, worker host) circuit
  breaker and `BackendLimitedHolds` the issues it refused (`backend_limited`).
  Both are event-loop state; the gate (`gateDispatch`) runs after the
  CORE-115 resolver in every admission path (dispatch, fireRetries, reviewer,
  automation, pending-input resume). Open breakers persist to
  `backend_health.json` via the ledger writer. `agent.backend_fallback` is
  load-time config, NOT in the cfgMu allowlist.
- `PendingReviews` (M4-close BH-M4-2) holds reviewer dispatches refused while
  draining. It is event-loop state persisted to `pending_reviews.json` (ledger
  writer) and re-dispatched by `resumePendingReviews` once admission reopens;
  the marker is cleared when any reviewer for that issue starts.
- `ReviewContinuations` holds operator reviews sent from the Changes tab while
  no run was live (`POST /api/v1/issues/{identifier}/review-continue` →
  `QueueReviewContinuation` → `EventReviewContinue`). It is event-loop state
  persisted to `review_continuations.json` (ledger writer). The issue's next
  worker run writes it as `.itervox/handoff/<ISO8601>_operator-review.md` before
  its first prompt and only then deletes it; reviewer and automation runs never
  take it. Without the tracker move, `resumeReviewContinuations` starts the
  issue in place once every admission gate except "in an active state" allows.
  An approved plan (`internal/issueplan`, `POST .../plan/approve`) rides the
  same record as `ReviewContinuation.Plan` (rendered Markdown): the run
  writes it as `.itervox/handoff/<ISO8601>_plan.md` ahead of the review
  file. The plans themselves are NOT `State`: one file per issue under
  `.itervox/plans/` (`issueplan.Store`, its own mutex), drafted by
  `cmd/itervox/plan_service.go` on its own goroutine in a throwaway detached
  checkout (`issueplan.TempCheckout`), never in an issue's workspace.
  `agent.planner_profile` and `agent.plan_max_questions` (#411, the
  planner's questions per round, 0 to 6) are load-time config, NOT in the
  cfgMu allowlist.
  The plan gate (`agent.plan_required_labels`, `agent.plan_auto_draft`,
  load-time) is event-loop state: `State.PlanApprovals` (approved/split
  plans and a split's sub-issues; seeded before Run from the plan files by
  `SeedPlanApprovals`, then changed only by `EventPlanApproval`, which the
  plan service sends through `SetPlanApproval`; not persisted) and
  `State.PlanDraftsRequested` (session-scoped). `IneligibleReason` holds a
  labelled issue as `plan_required`; `notePlanRequiredCandidates` runs
  ahead of the slot gate and hands each held issue once to the
  plan-required hook, which drafts off the loop. An approved plan's checks
  ride the continuation (`ReviewContinuation.PlanChecks`) and are written
  as `.itervox/handoff/plan-checks.json` for the agent to read; every later
  worker run requires them as evidence (`plan-<n>`), taking them from the
  approved plan in the plan store (`SetPlanChecksSource`, wired by
  cmd/itervox's `planChecksSource`), never from that file, which the agent
  can delete or edit. The planner's prompt gets the brief,
  memory and playbook from `Orchestrator.PlannerContextFor` (caller's
  goroutine; memory use is not recorded), a task's instructions and
  files from the task book (`TaskSpec`, `TaskAttachments`), and (#412) the
  earlier-work block: the research action's own search
  (`server.WorkResearcher`, bounded by `server.BoundWorkSearch`, the
  issue's own records left out), rendered as untrusted data by
  cmd/itervox/plan_research.go. Each planner turn also gets a research-only
  action grant (`orchestrator.PrepareAgentActionRuntime`, revoked when the
  turn ends; `orchestrator.AllowDaemonAPI` for its egress).
  The approvals are seeded and synced whatever the labels say: a task
  created with "Create and plan" (`TaskRequest.Plan`) is held too. It is
  created in the first of `tracker.backlog_states` when there is one (the
  plan's approval moves it to an active state, `SkipTaskPlan` moves it
  before releasing it, off the loop), else in the first active state.
  `State.PlanFirstTasks` is the gate's copy of the task specs' `PlanFirst`
  (the record, persisted with the specs): seeded at Run start, set by
  `CreateTask` and cleared by `SkipTaskPlan` only through
  `EventTaskPlanFirst` (a blocking send before the create ends, so no tick
  starts the task first), and cleared by `startRun` when the task's first
  worker run starts. A plan is a conversation (`Plan.Rounds`, the plan
  file is the record): `ContinuePlan` appends the operator's answers,
  message and files as a round and drafts the next revision off the loop
  with the plan so far and every round; nothing of it is `State`. Plan
  questions outside the dashboard (#409, `cmd/itervox/plan_questions.go`):
  a draft with open questions sends `plan_questions` through
  `RecordFeedEvent` (count only) and, with `agent.inline_input` (read with
  `InlineInputCfg`, under cfgMu), asks them in a managed tracker comment
  carrying `planreply.Marker` (never the worker question prefix; the
  planner never reads it back), recorded on the plan as `QuestionsPost`.
  The plan service's own watcher goroutine (`repliesWg`, started when a
  comment is posted or at startup for a saved one) continues the plan with
  the first person's reply through `ContinuePlan` (`Revision` bound, `Via:
  tracker`), never while the issue waits on a worker's question, and
  answers it in the tracker; answering elsewhere, approve, split,
  redraft and discard close it with a note. A reply never approves. Each
  of those closings of a draft that asked something also sends
  `plan_answered` through `RecordFeedEvent` (outcome and via only), which
  the hub uses to mark its Slack posts.
- `StackOnReviewState` (tick snapshot of `tracker.completion_state` when
  `dependencies.stacked_prs` is on) and `StackUnavailable` are event-loop
  state. An issue whose only unresolved blocker is in review is admitted
  (`reviewStackAdmits`) and stacked on the blocker's branch; a fresh worktree
  that could not be stacked exits `TerminalStackUnavailable` before any agent
  runs, and the event loop records the blocker so the issue waits for it.
  `pruneStackUnavailable` drops a record each tick once it no longer
  matches the candidate's blocker. Session-scoped, not persisted.
- `OutOfScope` (#182) marks running issues the scoped candidate poll no
  longer offers while they are still active (reassigned away, a matching
  label removed, moved out of the project). Derived by `observeOutOfScope`
  on each successful poll; the run finishes (never cancelled), and
  `fireRetries` releases a retry for a marked issue because its by-ID read is
  unscoped. Event-loop state, session-scoped, not persisted. The tracker
  scope itself (projects AND assignee AND labels) lives in the Linear
  client under its own `projectFilterMu`, not `cfg`:
  `tracker.assignee`/`team`/`labels` are load-time fields, and the dashboard
  scope card changes the client's runtime scope
  (`SetScope`/`SetProjectFilter`), so there is no new `cfgMu` field.
- **GitHub project mode** (`tracker.github_project`, load-time, NOT in the
  cfgMu allowlist) is tracker adapter state, not `State`: the GitHub client
  (`internal/tracker/github/project.go`) reads and writes states as a
  Projects v2 board's single-select status through the REST projectsV2
  endpoints, keeps the board's field, issue→item map and last listing under
  its own lock (the listing is reused 15 s by list reads, dropped by its own
  writes, and one listing in flight is shared; reads by ID ask the item
  now), reports an issue's UpdatedAt as the later of the issue's and its
  item's updated_at (a card move is an update: the outbox's
  superseded_by_tracker rule and the store compare it), offers no filter
  conditions (a saved filter is refused) and refuses CreateScopedIssue,
  treats a closed issue as terminal whatever its card says, never
  returns tracker.ErrNotFound for a 404 from the project's own endpoints
  (that reads as the issue being deleted), and reports
  `tracker.IncrementalAvailability` false, so the tracker store and the
  local issue sync (`tracker.IncrementalOn`) do full reads.
- `CronCursors` (#176) is the per-cron-rule `filter.limit` rotation cursor
  (automation ID → last identifier served). A limited cron tick is handed to
  the loop whole (`EventDispatchCronBatch`); the loop selects, skips issues
  already running/queued for that rule, dispatches and advances the cursor.
  Persisted as `cron_cursors` in `automation_queue.json`.
- `DeferredStateMoves` (#177) holds itervox-originated state moves (an
  agent's `move_state`, offered via `DeferAgentStateMove` from the adapter)
  that would make reconciliation stop the issue's running worker. They are
  deferred until that run's exit, then applied off-loop through the write
  sink only while the tracker still shows the move's `FromState`. Event-loop
  state persisted to `deferred_state_moves.json` (ledger writer); while one is
  pending, dispatch and retries hold the issue (`state_move_pending`). A
  person's move (dashboard/tracker) is never deferred and still stops the
  worker.
- `LessonCorrections` / `LessonProposals` (#203) are the lesson detector's
  per-issue ledgers: the human corrections since the issue's last successful
  worker run (bounded, redacted) and the rate-limit stamps. Event-loop state,
  session-scoped, not persisted; a proposal that wrote nothing new gives its
  stamp back through `EventLessonDrafted`.
- `PlaybookOverrides` (#218) holds the operator's per-issue playbook choice
  (a name or `none`). Event-loop state set only through
  `SetPlaybookOverride` → `EventSetPlaybookOverride`, persisted to
  `.itervox/playbook_overrides.json` by the ledger writer.
- The operator's per-issue profile overrides (`issueProfiles`, set by
  `SetIssueProfile`) are NOT `State`: an `issueProfilesMu`-guarded map with
  each override's set time, persisted to `.itervox/issue_profiles.json` by
  the ledger writer (`ledgerIssueProfiles`) and loaded by
  `SetIssueProfilesFile` in every generation, so they survive a reload and a
  restart. An automatic switch in `State.IssueProfiles`/`IssueBackends`
  (`rate_limited` `switch_to_profile`, `backend_fallback`) recorded after
  the override supersedes it until reverted (`autoSwitchSupersedes`, used by
  `issueProfileForDispatch` and `Snapshot`); the switch never writes
  `issueProfiles`.
- `DismissedInputQuestions` records the question (tracker comment id/key,
  else a context digest) each dismiss-input dismissed, so `admitClaimRead`
  does not rehydrate an input-required entry from that same comment again; a
  new question still blocks. Event-loop state, persisted as `dismissed` in
  `input_required.json`, pruned when the issue turns terminal, bounded (500).
- `InputRequiredEntry.Suggestion` is a waiting question's drafted answer
  (`suggest_input`, docs/design/manager.md §4.4): event-loop state, set only
  by `EventInputSuggested`, which `SuggestInput` sends without blocking from
  the agent-grant route (`POST /api/v1/agent-actions/{identifier}/suggest-input`,
  action `suggest_input`); persisted with the entry in `input_required.json`
  and gone when the question is answered or dismissed. The loop refuses a
  draft for an issue that waits on nothing, for a guardrail approval, and a
  second draft; `SuggestInput` also refuses a second draft the published
  snapshot shows (`ErrSuggestionExists`, a 409), so the agent is told. A
  question with a draft does not start an `input_required` automation whose
  profile holds `suggest_input` again (`redraftSkipped`, in
  `dispatchOrQueueAutomation` and the queue drain): a restart or a reload
  replays the rules for every waiting question. A draft never answers:
  every surface sends it as a person's ordinary provide-input. Its feed
  event (`input_suggested`) carries the drafting profile only, never the
  text.
- The **answers log** (`internal/answers`, `answers.jsonl` in the daemon's
  log directory, bounded 1000 entries / 180 days, redacted, its own lock) is
  NOT `State`: the `EventProvideInput` handler and the tracker-reply path
  hand each answer to `recordAnswer`, which writes it on a `goSafe`
  goroutine joined by `answersWg`. An entry records the draft's sources
  (`Sources`, when the question had a draft) and the issue's tracker
  project (`Project`, from `InputRequiredEntry.ProjectSlug`, which the
  worker, tracker rehydration and restack conflicts set from the issue and
  `input_required.json` persists). On that goroutine, first, a person's
  answer that sent a draft citing an earlier answer
  (`answer:<answers.EntryID>`, research's id for it) on the
  `answers.RepeatIssues`-th issue (`answers.FindNeededFacts`: drafts sent as
  is or edited only, an issue once, never an agent's answer) proposes that
  answer for the brief of each project with that many of the issues
  (`knowledge.Store.ProposeFact`, `knowledge.enabled` on), else as a
  `manager_fact` lesson (`answers_facts.go`, manager.md §5). Then a
  person's answer that repeats the answer given to the same question on
  `answers.RepeatIssues` issues (negation kept, `answers.FindRepeat`)
  proposes a `repeated_answer` lesson through `memory.Store.ProposeLesson`
  (rejections and duplicates as for any lesson). One place per answer: the
  first check defers to a lesson memory holds already
  (`memory.Store.PrecheckEntry`), and the second skips an answer the first
  counted or the issue's brief holds or proposes
  (`knowledge.Store.AnswerTexts`). Both tell the loop only through
  `RecordFeedEvent` (`brief_proposed`, `lesson_proposed`: hub
  notification kinds of the same names, off by default), never the text,
  and `RecordFailure` when the log write, its read or a proposal fails.
- `PendingRestacks` holds dependents whose blockers landed while they were
  running: the restack is never run under an agent, so it is deferred to the
  first dependency audit that finds the issue idle (dropped if it is blocked
  again). Event-loop state, session-scoped, not persisted.
- **Attachments** (`internal/attachments`, files attached to a task or a
  plan round) are NOT `State`: a store under
  `.itervox/runtime/attachments/` with its own lock, one instance shared by
  the server, the plan service and the orchestrator
  (`SetAttachmentStore`). An upload is staged (`POST /api/v1/attachments`,
  type from the bytes) and claimed by the request that names it
  (`CreateTask` checks every id before the issue exists). The worker
  (`deliverAttachments`, worker goroutine) and the planner copy the
  issue's files into `.itervox/attachments/` of their directory through an
  `os.Root` (`attachments.Store.Deliver` → `atomicfs.WriteFileInRoot`,
  which `writeWorktreeFile` uses too) and add it to `.git/info/exclude`.
- **Patches only (`push: daemon`)** is worker-side, not State: `daemonPush`
  (internal/orchestrator/patch_out.go) runs on the worker after the verify
  gate, pushes by SHA through `workspace.PushRef` (gitexec), and reaches the
  event loop only via `RequestGuardrailApproval` (EventGuardrailApproval),
  `GuardrailLane` (EventGuardrailLane) and the worker's exit event.
  `agent.push` / `AgentProfile.Push` are load-time config (Push is read via
  the cfgMu Profiles snapshot); not in the cfgMu allowlist.
- `SessionMessages` (#178) holds the operator messages sent from the Sessions
  panel, per issue identifier (bounded, 20). `SendSessionMessage` (HTTP
  goroutine) only classifies the target against `Snapshot()` and sends
  `EventSessionMessage`; the loop records the message and hands it to the run
  through `runHandle.steer` (non-blocking). The worker reports deliveries with
  `EventSessionMessageDelivered` — live (only with `agent.live_steering` and
  only into a process itervox started: a local Claude turn's stream-json
  stdin, or a local omp turn's RPC `steer` command, `internal/agent/omp_rpc.go`)
  or on resume (the next turn's
  prompt, `--resume` / `exec resume`) — and the run's exit marks whatever it
  did not deliver `dropped`. Session-scoped, not persisted. Invariant:
  itervox writes only to agent processes it started (no TTY injection, no
  Accessibility/AppleScript automation) — with ONE narrow exception,
  `internal/tmuxctl`, which types into a CLI in a tmux pane through tmux's
  paste buffer and key events, or (#298, the live terminal) through a
  `tmux attach-session` client it starts in a PTY it owns (hand-started
  sessions only with `sessions.tmux_control`, plus the tmux sessions
  itervox started). Enforced by
  `internal/agent/no_foreign_writes_test.go::TestNoWritesToProcessesItervoxDidNotStart`:
  no other package may run `tmux`, name its write commands
  (`send-keys`, `paste-buffer`, `load-buffer`, `attach-session`) or import
  the PTY package (`creack/pty`); tmuxctl runs nothing but a literal `tmux`,
  names `attach-session` exactly once (`AttachArgs`: exactly
  `attach-session [-r] -t <target>`, preceded by `-S <socket>` for a
  private server: `PrivateSocket`, a configured socket or the daemon's own
  `$TMUX` server when it is not the default one, since the attach client
  drops `$TMUX`) and starts exactly one PTY, on its own
  `tmux` command. `os.Pipe` is allowed only for the live-steering stdin
  (the test's `osPipeAllowed`): `internal/agent/steer.go` (Claude) and
  `internal/agent/omp_rpc.go` (omp RPC), each a pipe to a process itervox
  started.
- **Live terminal (#298)** is not `State`: `internal/server/terminal*.go`
  mints a single-use, 30 s ticket (`POST /api/v1/sessions/{id}/terminal/ticket`,
  operator; mode `write` also needs admin AND `sessions.terminal_write`,
  load-time, NOT in the cfgMu allowlist) bound to the session, mode and
  principal (re-checked on redemption), and the socket
  (`GET /api/v1/sessions/{id}/terminal`, route class `ticket`, Origin
  checked by `cors.WebSocketOriginAllowed`) runs on HTTP goroutines,
  never the loop. cmd/itervox/sessions_terminal.go reaches the same panes as
  screen/keys (`tmuxSessions.target`), drops nothing into the loop but
  `RecordFeedEvent` (`terminal_attached` / `terminal_detached`, never
  terminal bytes). A read-only attach is `tmux attach-session -r` AND the
  daemon writes nothing to it. Through the hub the terminal is READ-ONLY and
  brokered (`internal/hub/terminal*.go`, `internal/server/terminal_hub.go`):
  the hub mints a read ticket with its operator member token, which is
  marked `apitokens.KindHub` (set only at hub enrolment: `CreateKind`, and
  `SetKind` to re-stamp a mark an older member's rewrite dropped, keeping
  the secret — never replace the token for a missing kind; besides each
  look-up, `hub.Config.MemberTokenCheck` → `hubCheckMemberToken` re-stamps
  every cached member token on each member refresh, from the discovery
  goroutine, and never creates or revokes); the member trusts
  the caller header (`X-Itervox-Hub-Caller`) only on a KindHub token, never
  issues one a write ticket, and names the person (`hub:<name>`). The hub
  checks the socket's Origin itself, dials the member with no browser
  credentials, relays only resize and control frames from the browser, and
  closes with 4403 when the hub token or the member token loses access. Any
  other WebSocket upgrade is still `terminal_not_proxied`. The hub (never a
  member: their copy is dropped) sets `hub.TerminalHeader`
  (`X-Itervox-Hub-Terminal: read`) on proxied answers to an operator+ hub
  token; the desktop app offers its read-only Live terminal window for a
  hub-routed project only on it (`terminal_window.rs`, hub origin only). Unix only
  (`tmuxctl.AttachSupported`).
- `ExternalSessions` (#178 step 3) is event-loop state.
  Discovery of sessions started by hand (`internal/extsessions`, read-only:
  transcript files, `/proc` or `ps`/`lsof`) runs on its own goroutine
  (`startExternalSessionDiscovery`, joined via `extSessionsWg`) and only sends
  `EventExternalSessionsDiscovered`; the loop drops every session itervox
  owns. These sessions are read-only: status `running` (with the liveness
  reason) or `exited`, transcript served, messages refused (`not_owned`) —
  unless matched to a tmux pane (by process ancestry + cwd, in the discovery
  pass, off the loop) with `sessions.tmux_control` on. Session-scoped, not
  persisted.
- `TmuxSessions` (#178 New session) are the tmux sessions itervox started,
  event-loop state: HTTP goroutines run tmux (cmd/itervox/sessions_tmux.go)
  and only send `EventTmuxSessionReserve` (cap 8, reply channel),
  `EventTmuxSessionStarted` and `EventTmuxSessionEnded`; each discovery pass
  (`EventExternalSessionsDiscovered`, carrying `ExternalScan` with the pane
  list) attaches panes and drops sessions whose tmux session is gone. Not
  counted toward `max_concurrent_agents`. Carried across `WORKFLOW.md`
  reloads by cmd/itervox (`SeedTmuxSessions`), not persisted under
  `.itervox/`: "New session" tags each session with tmux user options
  (`tmuxctl.Opt*`: `@itervox-project` = the WORKFLOW.md dir, backend,
  profile, cwd, guarded), and each discovery pass (the first at startup)
  carries `ExternalScan.TmuxOwned` — sessions named `itervox-<6 hex>` AND
  tagged with this daemon's project (`adoptableSessions`; never by name
  alone) — which the loop re-adopts (`adoptTmuxSessions`: cap 8, not one
  stopped after the pass was taken, `State.TmuxSessionsEnded`). An adopted
  session's guardrail token died with the old process (agentactions is
  memory-only): `GuardrailsStale`, shown in the UI, never re-issued.
  Stopping (`POST /api/v1/sessions/{id}/stop`, admin,
  cmd/itervox/sessions_stop.go, HTTP goroutine): owned = interrupt keys,
  wait, then kill-session (force = kill-session); hand-started in a
  controllable pane = keys only, never kill; otherwise refused. `TestExternalSessionInspectionIsReadOnly`
  keeps `internal/extsessions` free of writes, signals and commands other
  than `ps`/`lsof`.
- `ManagedPRs`, `PREventDispatched` and `PREventBaselines` (#173) back the
  PR-event triggers (`pr_check_completed`, `pr_synchronized`,
  `pr_review_submitted`, `pr_mergeable_changed`). A PR is *managed* only once
  an itervox run's exit recorded its URL for that issue; `internal/prwatch`
  (webhook handler and poller, off the loop) only sends
  `EventDispatchAutomation`, and `claimPREventDedup` in the event loop decides
  managed-ness, staleness and the once-per-event dedup. Persisted to
  `pr_events.json` by the ledger writer; pruned when the issue turns terminal.
- `PRLanes` (#389) is each PR lane's state on each pull request (key
  `<lane id>|<PR URL>`; `pr_lanes` is load-time config, NOT in the cfgMu
  allowlist; a lane takes only rules of the four PR events, `cron` and
  `tracker_comment_added` — `config.ValidatePRLanes` refuses any other
  trigger, and `notePRLaneEvent` hands such a dispatch back, so it goes on
  as if in no lane). After the dedup claims, `dispatchOrQueueAutomation`
  hands a lane automation's dispatch to `notePRLaneEvent` (the PR is the
  trigger's for the four PR events, else the issue's managed PR; a test
  fire, or no PR, goes on as before) as a pending event (bounded, 50);
  `pumpPRLane` (on the event, each tick, and after the events that drain
  the automation queue) starts ONE run per PR through `admitAutomation`, so
  every gate applies: when nothing of the lane is in flight (`RunID` with
  the issue it runs for, `RunIssueID`, never changed by a later event; or
  the queue entry `QueueID`) and the coalesce window passed or the events
  arrived during the previous run. The run carries every pending event
  (`trigger.events`), `Round`, `RoundsByKind` and `PreviousRunsOnHead`, and
  the whole issue (as the automation queue keeps it). It is linked to its
  lane by `AutomationDispatch.PRLane` → `RunEntry.PRLane` →
  `RunRecord.PRLane` (`startRun` records the run ID on the lane,
  `notePRLaneRunStarted`), never a side map. **Rounds come from what the
  worker measured** (`run_pr_heads.go`, worker goroutine, git through
  gitexec in the run's worktree, only with `pr_lanes` configured): the
  branch head on the remote before the first turn (`RunEntry.StartHeadSHA`)
  and at the exit, on EVERY outcome (`HeadSHA`), the run's commits
  (`OwnHeads`, first parent, ≤ 32) and its pull request (`HeadPRURL`). The
  lane's run is a round when the two heads differ (RunHead only when the
  start is unknown); its own exit (`settlePRLaneExit`, not reconcile's stop
  event) decides it, and stall detection's head-less exit leaves it open
  (`OpenRoundRunID`) for the worker's own exit. Every itervox run's exit —
  any outcome, a superseded one's too — adds its heads to the lanes of its
  PR or issue (`notePRLaneExitHeads`): a seen head is never a person's push
  and never moves `LastHead`; the lane's own runs' heads (`LaneHeads`)
  never fire its `pr_synchronized` rule. `Heads` and `LaneHeads` are
  bounded (64 each). `releasePRLaneGone` frees a lane whose run or queue
  entry vanished unseen (a restart). A head never seen, first seen while no
  run of the issue is live, is a person's push: it resets the rounds. A
  capped kind starts nothing and raises a needs-person item. Persisted to
  `pr_lanes.json` by the ledger writer; pruned when the issue turns
  terminal.
- `NeedsPerson` (#389) holds the items that wait on a person without
  pausing their issue (dispatch never reads them), keyed by (issue, kind,
  text hash, head). Two sources: a PR lane's round cap (a sentence the
  daemon writes), and a run's output (#387): the worker parses the
  `<!-- itervox:needs-person kind="..." -->` marker from each turn's final
  message (`agent.ParseNeedsPersonMarkers`, strict, bounded; kind through
  `needs_person.kinds`, load-time, NOT in the cfgMu allowlist; text
  redacted), records it on the run handle (`addRunNeedsPerson`), hands the
  turn's first item to `after_run` (`ITERVOX_NEEDS_PERSON_KIND` / `_TEXT`)
  and its exit carries them (`RunEntry.NeedsPerson`); the exit handler's
  `raiseRunNeedsPerson` keys them to the PR head the worker measured. The
  fallback input detector strips the marker, so the item never pauses the
  issue. `raiseNeedsPerson` dedupes and emits the `needs_person` feed event
  (hub kind `needs_person`, payload `mention` from `needs_person.kinds`,
  never the text); cleared by a new head on the PR (lane, a later run's
  exit, a `pr_synchronized` claim: `clearRunNeedsPersonForPR`) or the issue
  turning terminal. `EventDismissNeedsPerson` (`DismissNeedsPerson` from
  `POST /api/v1/issues/{identifier}/needs-person/{key}/dismiss`, operator)
  only sets `DismissedAt`; `EventAnswerNeedsPerson` (`AnswerNeedsPerson`
  from `POST …/needs-person/{key}/answer`, operator) keeps the answer on the
  item (`Answer`, persisted) and posts it as a managed comment; `AnsweredAt`
  is set only when the post succeeded (outbox enqueue at once; the direct
  sink posts on a `commentWg` goroutine and reports
  hands its outcome over exactly once (`handOverNeedsPersonOutcome`): into
  a mailbox under `needsPersonMu` that the loop drains (a best-effort
  `EventNeedsPersonAnswerPosted` nudge, and every `startTick`), never a
  channel send raced against shutdown; Run, after the exit collection and
  before its final flush, waits (within the grace) for the posts
  (`needsPersonPostsWg`), takes the mailbox and sets `needsPersonLoopGone`
  in one step (`settleNeedsPersonAnswersAtStop`); a post that outlives that
  waits for `loopExited` and settles the ledger itself under
  `needsPersonMu`. `AnswerPending` meanwhile; a pending item left on disk
  reloads as failed). A failed post leaves `AnswerError` and the item
  shown, to be answered again. A
  hidden item keeps its key, so the same item is not raised again for that
  head. Bounded (200, hidden items dropped first), persisted to
  `needs_person.json` by the ledger writer; the snapshot lists them
  (`needsPerson`) and the Needs you lane shows each as a `needs-person` row.
- `PROutcomes` (cost and outcome visibility) is the PR outcome ledger, per PR
  URL: `open` → `merged` / `closed` (unmerged, can be reopened) → `reverted`
  (final). A run's exit that carries a PR records it open
  (`recordPROutcomeOpened`, beside `recordManagedPR`); off-loop observers
  (`internal/prwatch` `PollOutcomes` and its `pull_request` webhook, the
  `merge_pr` adapter) only call `RecordPROutcome` (bounded send of
  `EventPROutcome`), and the #217 revert scan's `EventRevertsScanned` marks a
  merged PR reverted (the scan also runs while lessons are off once a merged
  PR is in the ledger). NOT pruned on terminal (a PR merges as the issue
  closes): 90 days after its last change, bounded (1000). Persisted to
  `pr_outcomes.json` via the ledger writer. The run-level figures (tokens incl.
  `CacheReadTokens`/`CacheWriteTokens`, turns, wall time, `Attempt`, status)
  stay on `CompletedRun` via `recordHistory`; the per-profile / per-playbook
  aggregates (`GET /api/v1/outcomes`, `server.ComputeOutcomes`) are computed
  off-loop from the snapshot's history rows, never stored.
- Run provenance (#186) on `RunEntry` / `CompletedRun`: `PromptDigest` and
  `PromptParts` are computed once in `startRun` (SHA-256 of SOUL.md +
  INSTRUCTIONS.md + the resolved rules + the memory selection (#202, only
  when non-empty) + the prompt template; hashes only,
  never prompt text), and delivered steering messages are appended to the
  running entry's `Steers` by the `EventSessionMessageDelivered` handler
  (redacted, ≤ 20 × 1 KiB; snapshots deep-copy the slice). Both reach
  `CompletedRun` (with `RunID`) only through `recordHistory` in the event
  loop; the stall exit built by `ReconcileStalls` copies them.
- `TrackerPoll`, `TrackerBreaker` and `ClaimChecks` (#187) are event-loop
  state for the off-loop tracker poll. A tick's tracker reads (running-state
  reconcile, candidate list, input-required reply checks) run on ONE
  goroutine at a time (`TrackerPoll.InFlight` latch, generation-checked,
  watchdog past deadline + 30 s) and come back as `EventTrackerPolled`;
  dispatch picks' #116 claim reads run off-loop too, each pick holding a slot
  in `ClaimChecks` until `EventClaimChecked`. The loop applies results with
  the state it has at apply time: reconcile acts only on runs whose `RunID`
  is unchanged since the read started, and an issue whose run ended during
  the poll (`TrackerPoll.EndedDuringPoll`) is not dispatched from that list.
  Reads still on the loop go through `loopReadCtx` (one 30 s deadline per
  iteration). `TrackerBreaker` opens after 3 polls in a row with a transport
  failure and skips tracker reads for a cooldown. Session-scoped, not
  persisted.
- `Feed` / `FeedSeq` (#213) are the event feed: a bounded (5000 events,
  7 days) append-only ring persisted to `feed.jsonl` via the ledger writer.
  Only the loop assigns `seq` (`appendFeed`); in-loop handlers that already
  observe a transition call `emitFeed`, off-loop producers call
  `Orchestrator.RecordFeedEvent`, a NON-blocking send of `EventFeedRecorded`.
  Payloads are structured and redacted — never agent output or prompt text.
  The ring is trimmed only by re-slicing from the front, so `State.Clone`
  shares it (allowlisted); never write through an index or reslice to `[:0]`.
- **Policy fingerprint / policy changes** (approval integrity,
  `internal/orchestrator/policy_fingerprint.go`, `policy_alert.go`):
  `startRun` records on the run handle hashes of the governing files
  (WORKFLOW.md, `agent.prompt_file`, settings and rules layers, playbooks,
  `.itervox/agents/**`, the profile's SOUL/INSTRUCTIONS, `.referee.yml`) and of the profile's
  push/isolation/permission/actions/command/guardrails/lanes (hashes only);
  the worker recomputes it in `deliverExit` (off the loop) and the exit
  carries the changed names (`RunEntry.PolicyChanged` →
  `CompletedRun.PolicyChanged`, keyed by run ID). `State.PolicyBaseline`
  (event-loop, session-scoped) is the latest dispatch's file fingerprint; a
  difference at the next dispatch, or a config-watcher report
  (`NotePolicyFilesChanged` → `EventPolicyFilesChanged`), while runs are
  active is logged at Warn, fed as `policy_changed` and handed to the
  `SetPolicyChangeHook` hook (cmd/itervox: the dashboard banner,
  `StateSnapshot.PolicyChanged`, process state like the config-invalid
  banner). With `isolation: process`, the live policy files a writable path
  reaches are `IsolationPolicy.Protect` (read-only).
- `DispatchPaused` (#213) is the daemon-wide dispatch pause, set only by
  `EventSetDispatchPause` (`PauseDispatch` / `ResumeDispatch`, a loop
  round-trip) and cleared at its `Until` by `expireDispatchPause` (tick and
  event). While active `AvailableSlots` is 0, `fireRetries` keeps retries
  due, `dispatchRun` holds the issue as a retry and `dispatchReviewer` records
  a `PendingReview` (reason `dispatch_paused`); running agents continue.
  Persisted to `dispatch_paused.json` via the ledger writer. A **halt**
  (#375, `Orchestrator.Halt`, `POST /api/v1/halt`) is the same pause with
  `Halt`, `By` and `Stopped` set, applied by `haltDispatch` in the loop: it
  submits the pause before cancelling every running worker through the
  user-cancel path (each exit pauses the issue with `PauseReasonHalted`
  and the halt's note), and `Halt` returns only after flushing that ledger.
  A halt has no `Until`, a plain pause never changes it, and only
  `ResumeDispatch` ends it; the issues it stopped stay paused. While
  halted, the loop starts no project brief refresh and hands no issue to
  the plan-required hook, lessons draft from the template, and the
  planner and the dependency analyzer refuse with `server.ErrHalted`
  (they read `Orchestrator.Halted()`, the published snapshot). Sessions
  started with **New session** are not workers and are left alone.
- `PauseNotes` (#375) holds a person's note on a paused issue (reason, who
  asked, when): from `StopIssue` (a stop with a reason, staged off the
  loop in `stopNotes` until the cancel's exit is applied) or the halt that
  stopped it. Event-loop state, cleared with the issue's pause reason,
  persisted beside `paused.json` (`paused.json.notes.json`, ledger writer)
  and restored only for issues still paused. `By` is redacted below
  operator (`scope_redact.go`), as is `DispatchPaused.By`.
- `RunContexts` (#215) is event-loop state keyed by run ID: what a run is
  doing (last step, last tool call — never tool output — counts). Workers
  send the debounced `EventRunContext` (at most 1/s per run plus one per
  turn, non-blocking); the loop publishes it into `lastSnap` without a full
  store/announce, so it is not in the SSE frame. Bounded to running runs
  plus 32 finished; session-scoped. An update the 1/s interval holds back,
  or that the full event channel dropped, is sent when the interval ends
  (the reporter's trailing flush, a timer that only sends the event;
  cancelled when the worker returns). The stream reader reports progress
  on the lines `agent.ReportsProgress` accepts, which include a sub-agent
  coming back. The worktree diff
  (`Orchestrator.WorktreeDiff`) runs git on the caller's goroutine, never the
  loop.
- `Knowledge` (the project brief) is event-loop state: the project slugs
  successful polls returned issues for (`observeKnowledgeProjects`, bounded
  50), each project's last refresh, operator refresh requests
  (`RequestKnowledgeRefresh` → `EventKnowledgeRefreshRequested`) and the
  ONE refresh in flight, generation-checked by `Seq`. `maybeRefreshKnowledge`
  (tick prelude) decides; a `goSafe` goroutine joined by `knowledgeWg`
  reads the project context through `tracker.ProjectContextReader`
  (optional interface: Linear, the store's `linearStore` and the
  local-tasks join forward it; GitHub and local do not), drafts through
  `runDraftTurn` (the lessons machinery: sandbox mode, empty temp dir, hard
  token/time budget, fake runners in tests) or the deterministic template,
  writes a proposal via `internal/knowledge` and reports
  `EventKnowledgeRefreshed`; a report whose `Seq` is not current (the
  watchdog past `knowledgeRefreshDeadline` reclaimed it) changes nothing.
  The answers goroutine is the other writer of proposals: an answer the
  manager keeps using (see the answers log) joins the pending proposal,
  never replacing it, or opens one of the approved brief, as a
  `## Answers the manager keeps using` section of `answer` citations
  (`knowledge.Store.ProposeFact`). `Compare` never counts an answer as
  stale, a refresh carries the section over (`writeRefreshed`, under the
  store's lock) and never writes an answer nobody approved, and rejecting
  records each added answer's fingerprint (`Status.RejectedFacts`).
  Session-scoped, not persisted. The project contexts and goal chains read
  from the tracker live in `knowledgeCache` — a mutex-guarded TTL cache on
  the Orchestrator, NOT State — filled off the loop by the refresh goroutine
  and by workers, which read the issue's goal chain before their first
  prompt. Nothing from tracker text becomes `.itervox/knowledge/<slug>.md`
  without an approval (dashboard, `itervox knowledge approve`), except a
  template draft under `knowledge.auto_approve_template`. Project-wide
  tracker text reaches a prompt ONLY through the approved brief: the goal
  chain (`knowledge.GoalLinks`) names initiatives, the project and the
  milestone by title (and URL) only; parent issues keep a short redacted
  description (issue data). `TestNoProjectWideTrackerTextWithoutApprovedBrief`
  pins it. `knowledge.*` is
  load-time config, NOT in the cfgMu allowlist.
- **Related work** (docs/design/manager.md §3, `internal/related`) is NOT
  `State`: the index lives in `relatedCache` (its own lock) and is built by
  ONE goroutine joined by `relatedWg` (`related_index.go`), on a coalescing
  nudge (Run start, each successful poll, each run's exit,
  `NoteRelatedWorkChanged` from the plan service) at most every
  `relatedRebuildGap`. A build reads `Snapshot()`, the tracked issues
  (`RelatedSources.Issues`, wired only when the tracker lists from this
  machine — the tracker store or local files; else the polled issues), the
  plans (`RelatedSources.Plans`; the orchestrator never imports
  `issueplan`), worktree handoff titles and the live/continuing runs'
  `WorktreeDiff`. `startRun` only reads the cache (`resolveRunRelated`: the
  declared links come from the loop's own `DependencyAudit`/`InferredDeps`
  and the goal-chain cache); an index not built yet gives no block, never a
  wait. The block carries titles and links only — never another issue's
  description, comments, plan or handoff text
  (`TestRelatedBlockHasNoForeignIssueText`). `related.*` is load-time
  config, NOT in the cfgMu allowlist. Embeddings (§3.2, signal 4): with
  hybrid search configured (`memory.search: hybrid` + an endpoint,
  `MemoryConfig.HybridConfigured`, memory on or not) a build embeds the
  issues' texts ON the index goroutine (`related_embed.go`: memory's
  client through `memory.EmbedWithin`, at most `relatedEmbedPerBuild`
  texts within `relatedEmbedBudget`, a cache keyed by
  `memory.ContentKey`; a failed request changes nothing and is counted)
  and publishes the index with the cached vectors first, then again
  (`related.Index.WithVectors`). The cache survives a restart: the index
  goroutine reads `.itervox/runtime/related-vectors.json` (memory's
  format, `memory.ReadVectorCache`/`WriteVectorCache`, which records the
  embedder) once before its first build, never in New or on the loop,
  and writes it through atomicfs after a pass that added or dropped
  vectors: at most `relatedVectorFileMax` (5000), those the latest builds
  asked for first, all of one size. A missing, corrupt or unreadable file
  is an empty cache; a failed write keeps the cache and is warned about
  and recorded once (persist / `related_vectors`). Selection fuses BM25's
  order with the embeddings' (`memory.FuseRanks`, centered from
  `related.CenterMinVectors` vectors); the query's vector is its own
  issue's in the index, so startRun never calls the endpoint, and a
  missing vector is BM25, counted
  (`itervox_related_embedding_fallbacks_total`). Duplicates
  (`domain.Issue.DuplicatedBy`, Linear's "duplicate" inverse relations;
  none for GitHub or local issues) are declared links both ways, the
  reverse derived in the index like a blocker's.
- `DispatchPressure` records, per tick, whether dispatch was *slot-bound*
  (no free slots with eligible work waiting) or *dependency-bound* (free
  slots that went unused because remaining candidates were blocked). It is
  observed once per tick after the dispatch loop via `observeDispatchPressure`
  and is session-scoped — deliberately not persisted, since it describes the
  running fleet's current configuration. Classification runs against a probe
  copy of `State` with the slot gate neutralized, because
  `ineligibleReasonShared` checks `AvailableSlots` *before* the blocker gates
  and would otherwise mask every dependency reason as `no_slots` on exactly
  the saturated ticks the metric exists to explain.

### Guardrails (#204) — scope and known limit

`internal/guardrails` limits what agents Itervox starts may do: pushes only to
the issue branch (pre-push hook via `core.hooksPath` in
`GIT_CONFIG_PARAMETERS`, chaining to the repo's own hooks dir), no force
push / delete unless `guardrails.allow_force_push`, never a tag push, no
self-merge (PATH shims for `git`, `gh`, `glab`), and a human approval for
`guardrails.approval_commands` (shims for those programs). Rules to keep:

- **Scope**: dispatched runs on the daemon's host (`prepareRunGuardrails` in
  the worker, applied before the action bridge so the shims stay first on
  PATH) and tmux sessions started with **New session**
  (`cmd/itervox/guardrails.go`). Never hand-started sessions (read-only
  invariant).
- **SSH worker hosts (0.3.4)**: guarded on the worker by the same shims and
  pre-push hook (`guardrails.InstallRemote`, `internal/guardrails/remote.go`,
  called from `prepareRemoteRunGuardrails`). The daemon uploads its OWN
  binary (only when the worker's `uname -s`/`-m` match its GOOS/GOARCH;
  cached per hash in `~/.cache/itervox/guardrails/`, checked by the hash the
  copy reports) and runs `itervox guardrail-remote install` there, which
  calls `Prepare` on the worker (the worker's git resolves the hooks dir).
  Each turn's ssh reverse-forwards a fresh Unix socket in the runtime dir to
  the daemon API (`agent.RemoteEnv`, `-R` + `ExitOnForwardFailure`); the
  shims call the same `guardrail/*` routes through it. The token and socket
  reach the shims ONLY as env (`ITERVOX_GUARDRAIL_TOKEN` /
  `_SOCKET`), exported by the script on ssh's stdin — never argv, never the
  worker's policy file (`Policy.Remote`). Fails closed: a run whose install
  fails does not start unless `guardrails.allow_unguarded_ssh` (load-time,
  not in the cfgMu list). No callback (sshd refuses the forward, no listener)
  = still guarded, approvals refused. Other platforms are NOT guarded (no
  cross-arch binary); process isolation stays local only; tests use a fake
  ssh client (`internal/guardrails/sshtest`), not a real sshd.
- **Known limit**: on their own the shims and hook are guidance, not a
  sandbox. An agent calling git by absolute path, rewriting PATH/env, or
  using another channel bypasses them. Branch protection on the remote is
  the real control for everything outside Itervox; docs must keep saying so.
- **Where it is enforced — egress**: only a dispatched run on the daemon's
  host with `isolation: process` + `egress: allowlist` (+ `push: daemon` for
  "cannot push at all"). Then the agent has no network of its own (bwrap
  `--unshare-net --unshare-pid`; sandbox-exec `(deny network*)` but the
  proxy port) and reaches only the allowlist through a per-run HTTP CONNECT
  proxy (`internal/egress`, started by `agent.PrepareIsolation`, closed by
  `Isolation.Close` when the worker returns), which always refuses the
  workspace's git remotes, port 22 unless named, and local/link-local
  destinations; git credential files, credential-cache sockets and
  `SSH_AUTH_SOCK` are hidden. Linux bridge: the proxy and a relay per local
  port (the daemon API, a loopback model server) listen on Unix sockets in a
  private 0700 run dir bound into the sandbox; `itervox
  __itervox-egress-forward` (dispatched by `agent.RunIsolationHelper`, first
  in `main()`) listens on the sandbox's loopback and execs the agent.
  Landlock cannot restrict by host: an egress run never falls back to it
  (fail closed). Still guidance: `egress: off`, SSH workers, hooks,
  hand-started sessions; **New session** refuses an egress profile. Every
  decision is logged (host:port only), refusals go to the run log, the
  `egress_refused` feed event (`RecordFeedEvent`, off-loop, once per
  destination per run) and `itervox_egress_decisions_total`.
  `agent.egress*` / profile `egress*` are load-time config, NOT in the cfgMu
  allowlist; the proxy is per-run worker state, not `State`.
- **No daemon-side execution**: the shim↔daemon channel is the token-gated
  `/api/v1/agent-actions/{id}/guardrail/*` routes (grant action
  `guardrail`, scoped to issue + run). They record reports and raise/read
  approvals; the approved command runs in the shim, exactly once
  (`guardrails.Approvals` spends an approval on the first read). Commands
  reach the daemon only redacted (`displayCommand`); a pre-push report never
  carries the remote URL.
- **Approvals are input-required entries** of the *running* issue
  (`InputRequiredEntry.GuardrailApprovalID`): the event loop creates them
  (`EventGuardrailApproval`), a dashboard/Mac/tracker reply decides them
  (`resolveGuardrailApproval`; nothing is resumed), the agent-actions
  `provide-input` route (`FromAgent`) never answers them, they are never
  persisted nor fed to input-required automations, and they are dropped when
  the run exits. `guardrails.Approvals` is concurrency-safe and is not
  `State`.
- **An approval allows one request once; no approval path writes policy;
  there is no allow-always.** An approval is bound to its issue, run and
  exact command (or held push) and is spent by its first read
  (`guardrails.Approvals`: a re-read is `unknown`); `itervox run --approve`
  pre-approves one command for one run, spent by an exclusive marker in the
  run's guardrails dir (`spendPreApproval`). Every answer path — dashboard /
  Mac provide-input and dismiss, tracker reply (`applyReplyChecks`), Slack
  (`hub.MemberActions`: buttons, reply boxes and, with personal drafts,
  thread messages), the hub proxy, `itervox run --approve` — decides
  that one request and never saves a setting or writes WORKFLOW.md, the
  settings or rules layers, playbooks, profiles or the referee policy: those
  writes are admin routes, which the hub refuses. Pinned by
  `TestApprovalPathsNeverWritePolicy`, `TestInputAnswersNeverWritePolicy`,
  `TestPolicyWritingRoutesAreAdminOnly`,
  `TestHubApprovalChannelsCannotReachPolicyRoutes`,
  `TestSlackAnswersOnlyAnswer`,
  `TestRunApproveAllowsOneCommandOnceAndWritesNoPolicy` and
  `TestApprovalAllowsOneRequestOnce` (the spy is
  `workflow.SelfWriteCount`). Do not add an "always allow" answer.
- **Shim entrypoints run first in `main()`** (`runGuardrailEntrypoint`),
  before dotenv / GIT_DIR scrubbing, forward the agent's env untouched and
  exit via `exitWithoutCleanup` (no `onFatalExit` cleanup in the agent's process).
  Itervox's own git still goes only through `gitexec` (which scrubs
  `GIT_CONFIG_PARAMETERS`, so the guardrail hooks never apply to it); the
  shim's forward is a `syscall.Exec` of the agent's own command and the
  pre-push hook's ancestry checks use `gitexec`, so
  `TestNoRawGitExecOutsideGitexec` stays green. Test binaries that host
  shims (`internal/guardrails`, `internal/orchestrator`, `cmd/itervox`)
  dispatch the entrypoints in `TestMain`.
- **Approval holds suspend the idle timeouts**: while
  `guardrails.Approvals.Waiting(issue, run)` is true, the runner's read
  deadline restarts instead of failing (`agent.WithIdleHold`, wired in the
  worker) and `ReconcileStalls` skips the run. `agent.turn_timeout_ms`
  still bounds the wait.
- **Fuzz targets**: `FuzzDecide`, `FuzzMatchApproval`, `FuzzLanes`
  (internal/guardrails), `FuzzRecordVerify`, `FuzzRecordByteFlip`
  (internal/attest). `make fuzz` (`FUZZTIME`, `FUZZMINIMIZETIME`), not in
  verify; their seeds run under `go test`. Keep crashers as corpus seeds.
- **Lanes** (`guardrails.lanes`, `internal/guardrails/lanes.go` +
  `prepush_lanes.go`): the pre-push hook lists each pushed ref's changed
  files through `gitexec` (`diff --name-only -z --no-renames`; existing ref:
  `old..new` ∩ changed-vs-base, new branch: vs. its merge base with
  `Policy.BaseRefs`, the PR base first) and classifies them. A `human`-lane
  push is held through the same approval flow (`ApprovalRequest.Lane`,
  `InputRequiredEntry.GuardrailLanePaths`, "Pipeline change"); a let-through
  push in `second_opinion`/`human` is reported (`guardrail/lanes` →
  `EventGuardrailLane`; a failed report refuses the push). `State.PushLanes`
  (per issue identifier — the PR carries every run's pushes; persisted to
  `push_lanes.json`, pruned on terminal) is event-loop state; `merge_pr`
  reads it only through the loop (`MergeLaneRefusal` → `EventMergeLaneCheck`,
  fails closed). `ReviewVerdict.Backend` is stamped by the loop for the
  second-opinion check. `guardrails.lanes` is load-time config, NOT in the
  cfgMu allowlist.
- **Stack split** (`guardrails.lanes.split`, `push: daemon` only,
  `internal/orchestrator/stack_split.go`): worker-side, like `daemonPush`.
  After the verify gate the worker sorts the run's files (`Lanes.SplitPaths`:
  human lane vs the rest, lockfiles and handoffs with the code), builds
  code-only / pipeline-only commits on the merge base through a temporary
  index (gitexec), runs `hooks.after_create` and then the profile's `verify`
  checks on them in a temporary worktree, and pushes lower then top through
  `daemonPush` (top on the issue branch, `reset --soft` to a commit with the
  run's own tree). It never pushes over a lower branch it did not push (an
  existing remote `<branch>-code`/`-pipeline` at another commit → one
  combined PR). The decision reaches the loop only as `EventStackSplit` →
  `State.StackSplits` (per issue, persisted to `stack_splits.json` by the
  ledger writer, pruned on terminal, one `stack_split` feed event per
  decision); `StackSplitRecord.LowerSHA` is the commit last pushed to the
  lower branch. A later run of the issue reads the record from `Snapshot()`
  (off the loop) and, while the remote lower branch is still `LowerSHA`,
  keeps the split: it fast-forwards the lower branch (or leaves it) and
  stacks a new top, never re-splitting from scratch. `merge_pr` asks
  `MergeLaneRefusalForPR` (PR number through `EventMergeLaneCheck`; the
  loop answers with both lanes, and the PR's head is read with
  `gh pr view --json headRefOid` off the loop, only for that PR): a
  code-first split's lower PR is judged by the code side's lane only while
  its head is `LowerSHA` (then merged with `--match-head-commit`);
  everything else keeps the issue's `PushLanes` record (a split's pipeline
  files when the issue has none: fail closed). PR detection
  (`prdetector.DetectInRepo` with a skip) never continues a lower branch as the issue's
  PR. An agent's own pushes are never split
  (`config.StackSplitIgnoredReason` → startup warning).
- **Lane reasons and the Lanes view.** The audit rules (`referee audit`'s
  table) live in `internal/guardrails` (`audit_rules.go`, the JS/TS/lint
  rules in `audit_rules_web.go`, `AuditPatch`, `AuditRange`; the working
  tree's untracked files are read through an `os.Root`, never via the
  index, and audited as one all-added change), shared by the referee and
  the daemon — guardrails cannot import referee. Every audit diff is
  `-U<AuditContext>` (20): `AuditPatch` is a context-line reader (head line
  numbers count context lines; a change's `hunk.before` holds the head
  lines above it, so a hunk rule sees the array or `rules` block it sits
  in; a `+++ ` line inside a hunk is an added line) and runs every
  `hunkRules` entry. `maxAuditPatchBytes` (4 MiB) caps that larger patch
  (cut at a whole line, `Truncated`). Reasons (`guardrails.LaneReason`:
  `finding` file:line, `lane_rule` path → pattern, `tool_behaviour`
  reserved) are computed **by the daemon only**: the hook sends the pushed
  refs (`ApprovalRequest.Refs`; `Reasons` is `json:"-"`), and
  `RequestGuardrailApproval` recomputes them (`AgentPushReasons`, git on the
  HTTP goroutine, never the loop) or marks them unavailable (paths only,
  never the hook's text); a daemon push uses `raiseGuardrailApproval` with
  `PushReasons`. They ride on `InputRequiredEntry.GuardrailLaneReasons`.
  A finding's `Text` (the added line) is operator scope: `String` /
  `Markdown` (question text = tracker comment, run context
  `PendingReasons` for Slack, `itervox watch`) never include it, and
  `snapshotForScope` (`inputRequiredForScope`) and `lanesForScope` strip it
  below operator. `GET /api/v1/issues/{identifier}/lanes` (viewer) is
  `Orchestrator.WorktreeLanes`: git on the caller's goroutine like
  `WorktreeDiff`, both through `gitexec.ReadCommand` (never the worktree's
  index; a file only touched is no change), `StackSplits` / `PushLanes` / the pending approval read
  only through `Snapshot()`. Finding de-duplication is map-based and
  capped (no scans of kept output). No new State.

### Workspace port ledger is workspace state, not `State`

`ITERVOX_PORT` (#250) is owned by `workspace.Manager`: assigned in
`EnsureWorkspace`, released by `RemoveWorkspace`, persisted in
`.itervox-ports.json` under `workspace.root` and guarded by the package-level
`portsMu`. Those calls already run off the event loop (worker goroutines,
auto-clear, startup cleanup, `itervox clear`), no dispatch decision reads the
port, and the hooks that need it run on the same goroutines — so it is not
event-loop state. Do not mirror it into `orchestrator.State`.
- The run monitor (`internal/sysmon`, system visibility) is NOT `State`: a
  separately locked store fed by `procgroup` (an added observer) and its own
  sampler goroutine. The worker names a run (`RunMonitor.AttachRun`); the
  event loop closes it in `recordHistory` (`EndRun`: a brief lock, no I/O)
  and keeps the summary on `CompletedRun.Resources`. The snapshot builder,
  the run context and `/metrics` read copies. The low-disk guard
  (`cmd/itervox/sysmon_wire.go`) pauses through `PauseDispatch` with the
  reason prefix `Low disk space` and only ever resumes that pause, through
  `ResumeOwnDispatchPause`: the event loop ends only a plain pause with that
  prefix, never a halt (#375) or a pause that replaced the guard's.

### `cfgMu` guards exactly these fields (and nothing else)

> **Canonical source for codex too** — AGENTS.md is a thin pointer that tells
> codex to read CLAUDE.md. If you add, remove, or rename a field here, mirror
> the change into `internal/orchestrator/cfg_mu_audit_test.go::AllowedMutableCfgFields`
> in the same commit. No second copy in AGENTS.md to keep in sync.

These `Orchestrator.cfg` fields can be mutated at runtime by HTTP handler goroutines
and must always be accessed under `cfgMu`. **Keep this list alphabetically sorted by
full field path** so the test allowlist (`AllowedMutableCfgFields`) and this docs
section stay easy to diff.

- `cfg.Agent.AutoReview`
- `cfg.Agent.AvailableModels`
- `cfg.Agent.DepsAnalyzerProfile`
- `cfg.Agent.DispatchStrategy`
- `cfg.Agent.InlineInput`
- `cfg.Agent.MaxConcurrentAgents`
- `cfg.Agent.MaxRetries`
- `cfg.Agent.MaxSwitchesPerIssuePerWindow`
- `cfg.Agent.Profiles`
- `cfg.Agent.RateLimitErrorPatterns`
- `cfg.Agent.ReviewerProfile`
- `cfg.Agent.SSHHostDescriptions`
- `cfg.Agent.SSHHosts`
- `cfg.Agent.SwitchRevertHours`
- `cfg.Agent.SwitchWindowHours`
- `cfg.Automations`
- `cfg.Dependencies.AnalysisMode`
- `cfg.Tracker.ActiveStates`
- `cfg.Tracker.CompletionState`
- `cfg.Tracker.FailedState`
- `cfg.Tracker.TerminalStates`
- `cfg.Workspace.AutoClearWorkspace`

The canonical allowlist is `internal/orchestrator/cfg_mu_audit_test.go::AllowedMutableCfgFields`;
keep this section in sync with that test. All **other** `cfg` fields are read-only after startup — no lock needed for them.

### Settings layers — one config format (#239)

Config comes from layered JSONC files plus `WORKFLOW.md`, merged in
`internal/config/layers.go`: defaults < user (`~/.itervox/settings.jsonc`,
personal defaults) < `WORKFLOW.md` front matter < project
(`.itervox/settings.jsonc`, committed) < local (`.itervox/settings.local.jsonc`,
gitignored). The project and local files win over the front matter; the front
matter wins over the user file, and only a project/local value over a
front-matter key is reported as a conflict.

- **Layered sections** (`config.LayeredSections`): `agent`, `automations`
  (a list section, `config.ListSections`: a file sets the whole list),
  `dependencies`, `guardrails`, `hooks`, `hub`, `knowledge`, `memory`,
  `needs_person` (#387), `packs` and `pr_lanes` (#389; list sections too),
  `polling`, `pr_events`, `related`, `server`, `sessions`, `tracker`,
  `workspace`. `config.projectOnlyKeys` (`guardrails`,
  `sessions.terminal_write`, `sessions.tmux_control`) are refused in the user
  layer (`checkProjectOnlyKeys`, in Load and Explain, and
  `config.CheckUserSettings` after `itervox config set --user`, which has no
  project load outside a project): its values reach every project.
  Every key the loader reads in them has a `config.SettingFields` entry (the
  published schema and the Settings page come from it; the schema tests fail
  otherwise — regenerate with `make settings-schema`).
- **WORKFLOW.md holds the prompt** (its body, unless `agent.prompt_file`
  names a Markdown file: `config.loadPromptFile`, watched by the config
  watcher, in the policy fingerprint, `IsolationInputs.PromptFile` and the
  default human lane, `config.DefaultHumanLaneFor`), the
  schema marker, and `config.FrontMatterKeptKeys` (only the legacy
  `agent.reviewer_prompt`). `agent.profiles` and `agent.available_models` are
  settings keys. The profile save/delete and quickstart's `local` profile
  write `agent.profiles` to the PROJECT file only (`persistProjectAndLocal`,
  cmd/itervox/profiles_project.go): the map comes from WORKFLOW.md and the
  project file (`projectProfileSet`), never the running config; only the
  form fields whose normalized value changed are applied, a built-in
  profile's filled-in defaults are written out (`profileEntryFor`), and the
  automations, reviewer and deps analyzer that name the profile are
  rewritten in each project-level file's own value (`profileRefSettings`: a
  reference to a profile that is gone or disabled is removed, the team file
  never changes because of the local or user file, and the prompt files are
  written only after every check). Refused, never overwritten: a profile the
  local or user file declares, a changed field one of them sets, a profile
  no file holds, a reference only the user file makes, a legacy `schedules`
  section or an `agent.reviewer_profiles` list (load-time, not a cfgMu field)
  naming the profile; a user-file value a removed reference uncovers, naming
  a profile the project lacks, is hidden by the local file (the reviewer as
  config.Load reads it, a reviewer_profiles list's first entry included:
  `effectiveReviewer`). The running
  reviewer, auto_review and deps analyzer are then read back from the files
  (`followSavedReferences`; by name where the files do not load: a written
  save never fails). `itervox models refresh` writes the
  layer holding the list. `workflow.ProfilesSetting` is a profile's settings
  form; there is no WORKFLOW.md profiles writer. Readers that need only the
  merged settings use `config.MergedSettings` (no prompt file read;
  `MergedFrontMatter` adds the prompt for export). Front-matter keys still apply; `config.Load` reports them in
  `cfg.FrontMatter` (deprecated keys, and conflicts with a settings file), which
  `itervox doctor` and the startup log (`logFrontMatterReport`, once per process)
  print. Do not add a new layered key that only WORKFLOW.md can hold.
- **Saves** of layered keys go through `persistSettings` (project file, or the
  local file when it already sets the key) / `SaveSettingsLayer` (the layer the
  Settings page picks), both via `config.SetSettings`, and remove the key from
  WORKFLOW.md. There is no per-key WORKFLOW.md writer for these sections.
- **Secrets** in a settings file are `$VAR` references only:
  `config.ValidateSettingValue` refuses an inline secret, and
  `itervox init --update` (`cmd/itervox/init_settings_move.go`) leaves a key
  holding one in WORKFLOW.md. Never resolve a `$VAR` into a settings file.
- **Fresh projects**: `itervox init` / `quickstart` (`scaffoldWorkflow` →
  `moveScaffoldSettings`) write the layered sections to
  `.itervox/settings.jsonc`, so a new project has nothing deprecated.
- **Migration**: `itervox init --update` moves the layered front-matter keys
  to `.itervox/settings.jsonc` (WORKFLOW.md.bak first, YAML comments carried as
  `//` comments, refused if the merged config would change; `--dry-run`).
- The `cfgMu` allowlist did not change: the Live tracker state, failed-state
  and analysis-mode settings apply through their existing setters. The config
  watcher (`watchConfigFiles`, `cmd/itervox/config_watch.go`, #245) watches
  WORKFLOW.md and the user, project and local settings files
  (`cfg.SettingsFiles`, present or not; the user file is off under
  `ITERVOX_USER_SETTINGS=off`) as one set: a daemon self-write never reloads,
  and a hand edit to any of them that loads drains and reloads.

### Packs — load-time, resolved by `internal/packs` (docs/design/packs.md)

The `packs` settings list enables installed packs
(`.itervox/packs/<publisher>/<name>/<version>/`, pinned by
`.itervox/packs.lock.json`, both committable). `config` parses the list
(`cfg.PackEntries`, `cfg.PacksLayer`) but never imports `internal/packs`:
the package registers its resolver from its `init`
(`config.RegisterPackResolver`), `fromWorkflow` calls it last, and a binary
without it fails a load that enables packs (`config.ErrNoPackSupport`) —
so every binary that loads a project's config must link `internal/packs`
(cmd/itervox does; `internal/evals` blank-imports it). The resolver verifies
the installed files against the lock (refused on mismatch), adds pack
profiles as `<packname>.<profile>` with `AgentProfile.Pack` set (a project
profile of the same name wins and is listed in `ShadowedProfiles`), keeps
the lock-checked bytes of the playbooks and the rules file on `cfg.Packs`
(`PackPlaybook.Data`, `RulesData`: `playbook.LoadFor` and
`rules.ResolveWithPacks` parse those and never re-read the pack directory,
so a file changed after the load reaches no run), and applies the
permissions envelope: defaults
for the pack's profiles, a ceiling that fails the load naming pack + key,
unless `override_permissions: true` in the **local** layer (recorded in
`ResolvedPack.Loosened`). `cfg.Packs`, `cfg.PackEntries` and
`AgentProfile.Pack` are load-time — NOT in the cfgMu allowlist. A pack
profile is never written into WORKFLOW.md (`profilesToEntries` skips it;
the dashboard refuses to edit or delete it). Run provenance (`Pack`,
`PackLockHash`, `PackOverridePermissions` on `RunEntry`/`CompletedRun`,
`Pack`/`PackLockHash` on `RunRecord`) is set in `startRun` and copied by
`recordHistory` / the stall exit only; the pack is a prompt-digest component
only when present (`TestNoPackDigestIsByteIdenticalToBeforePacks`).

**Delivery is worker-side, never State (pass 2).** The load also keeps each
skill's lock-checked bytes (`ResolvedPack.SkillFiles`, `ProfileSkills`), the
MCP servers (`MCPServers`) and a pack profile's command on every other
runnable backend its pack lists (`AgentProfile.BackendCommands`, load-time).
`runWorker` calls `preparePackDelivery` (internal/orchestrator/pack_*.go)
after before_run and defers its cleanup, so every exit removes what it
wrote: skills go into the worktree as `<pack>.<skill>` under
`.agents/skills` and `.claude/skills` (info/exclude via
`workspace.ExcludePaths`, a marker file; a project skill of that name refuses
the run), or — for an `inlined` backend — into a `## Skills` prompt block
(`packSkillsBlock`, pure, shared by the worker, startRun's digest and
`ComposeEvalPrompt`; a digest component only when present,
`TestNoSkillsDigestIsByteIdenticalToBeforeSkills`). MCP servers
(`<pack>_<server>`) reach the CLI by `agent.MCPRouteFor`: claude
`--mcp-config` temp file, codex `-c mcp_servers.*`, opencode
`OPENCODE_CONFIG_CONTENT` (RunEnv), cursor worktree `.cursor/mcp.json` +
`--approve-mcps` (a repo file only with the local-layer
`cursor_approve_repo_mcps`: merged, `--skip-worktree`, restored), omp
worktree `.omp/mcp.json` (generated, or merged into a copy of the
repository's). Every worktree read, write and removal of a delivery, the
cleanup after the run included, goes through an `os.Root` of the worktree
(`ensureWorktreeDirs`, `removeCreatedDirs`, `readInRoot`, `writeInRoot`):
a symlink the agent leaves is reported, never followed out of the
worktree, and a write replaces what is at its path. Env values are never
written (names only). A
run with no route, a missing required variable or an SSH host is refused
before the agent starts. The added flags go on each turn's command only,
never on the command an input-required entry records. The dispatch resolver
uses `BackendCommands` when the issue's backend changes
(`packBackendCommand`). `itervox pack import` / `update` live in
`internal/packs/import*.go` / `update.go` (+ cmd/itervox/pack_import_cmd.go).

### `itervox run` is the same orchestrator in one-shot mode

`itervox run --issue <id>` (#252, `cmd/itervox/run_cmd*.go`) does not
re-implement the worker: it runs `orchestrator.New(...).Run` fed one candidate
(`singleIssueTracker`), with `MaxConcurrentAgents = 1`, and stops it once
`runSettled` sees the run (and its reviewers) over. Run-mode behaviour is
confined to `orchestrator.OneShot` (`SetOneShot`, before `Run`; nil in the
daemon): opening the PR, the `--answer`/`--approve` resume context (consumed
by the event loop on the first dispatch), the question footer, and
fail-closed guardrail approvals. No HTTP listener, hub, heartbeat or
automation is started — `TestRunHasNoServerOrHub` pins that.

### `itervox review` is the same orchestrator in review-only mode

`itervox review --pr <n>` (`cmd/itervox/review_cmd*.go`) dispatches only the
reviewer chain (`DispatchReviewer`) over an in-memory copy of the pull request
(or of `--issue`, read once) held in the completion state, so the real
tracker is never written and no implementer is dispatched. Its workspace is
`workspace.ReviewCheckout`: a detached worktree at the head commit under
`.itervox/run/worktrees/` (pinned like `itervox run`'s, recreated each review),
and it never fetches. It takes every GitHub token out of the environment
before any reviewer starts, clears the hooks (they would run the pull
request's code outside any sandbox), refuses a fork's pull request and a
checkout whose git configuration holds credentials (`reviewCredentialKeys`:
an `http.*.extraheader` or a remote URL with a password; names only, the
worktree shares that configuration), posts
nothing for a reviewer that left no verdict, and posts a COMMENT unless
`--request-changes` (never APPROVE) through `prwatch.Client.CreateReview`. The
review Action (`action/review`, `action/review.sh`) fetches the head with the
token through `GIT_CONFIG_COUNT` only; `trust-check.sh` with
`ITERVOX_TRUST_MODE=review` takes only a new same-repository pull request
comment by a user with write permission who is not a bot.

### Snapshot access

`Snapshot()` acquires `snapMu.RLock` and returns a copy of `lastSnap`.
HTTP handlers call `Snapshot()` — they must never hold `cfgMu` while doing so.

### Track B — file-backed profiles, schema 2, and HEARTBEAT.md

Profile content does NOT live in `WORKFLOW.md`. As of v0.2.0:

- **`itervox_schema_version: 2`** is mandatory at the top of every `WORKFLOW.md`.
  Startup validation in `internal/config/validate.go` emits `MissingWorkflowSchemaMessage`
  and the daemon hard-fails if the marker is absent or set to a different version.
- **Inline `agent.profiles.<name>.prompt` is rejected** by schema 2. Each profile
  must reference its identity and operating instructions via `soul_file` and
  `instructions_file`, typically `.itervox/agents/<name>/SOUL.md` and
  `.itervox/agents/<name>/INSTRUCTIONS.md`.
- **Prompt assembly order** at dispatch time: the per-issue Liquid prompt
  template (WORKFLOW.md body or `agent.prompt_file`'s content, or
  `agent.reviewer_prompt` for a reviewer) and
  the daemon's blocks (reply envelope, handoffs, run context), then the
  profile tail `profilePromptTail` shares with the eval composer: `## Rules`
  → `## Memory` (#202) → SOUL.md → INSTRUCTIONS.md → `## Playbook: <name>`
  (#218, worker runs only) → task instructions (#251) → `## Skills` (an
  inlined pack backend only) → automation instructions / action notice /
  sub-agent roster. The project brief's `## Project context` block (approved
  brief + the issue's goal chain, delimited as untrusted data, redacted,
  bounded by `knowledge.token_budget`) is NOT in the tail: it goes right
  after the rendered template body and before the Operator Reply Channel, so
  every trusted block follows it; a template printing `{{ project.* }}`
  suppresses it. `TestProjectContextBlockInPromptAfterIssueAndInDigest`
  pins its place; the approved brief is a digest component (`knowledge`)
  only when present. The `## Related work` block (`related.enabled`,
  manager.md §3) follows the project context, same rules: `{{ related }}`
  (or a field) suppresses it, a digest component (`related`) and
  `RunEntry.RelatedIDs` only when present
  (`TestRelatedBlockInPromptAfterProjectContextAndInDigest`,
  `TestNoRelatedBlockIsByteIdenticalToBefore`). Concatenated and passed to the agent subprocess via
  stdin/argv depending on backend. SOUL is the compact identity ("who you
  are"); INSTRUCTIONS is the operational/behavioural rules; the playbook is
  how to approach this kind of task. `TestPromptAssemblyOrderRulesMemorySoul`
  pins the tail order; `TestPlaybookInPromptAfterInstructionsAndInDigest`
  pins the playbook's place.
- **Playbooks (#218)** live in `.itervox/playbooks/<name>.md` (committable;
  `itervox init` scaffolds six, `init --update` adds the missing ones,
  `!.itervox/playbooks/` carve-out). `startRun` reads them again for every
  run and chooses one (operator override in `State.PlaybookOverrides`, else
  label via `agent.playbooks.labels`, else the keyword classifier, else none)
  onto `runHandle.playbook`. The block is a prompt-digest component only when
  present (existing digests unchanged); `ComposeEvalPrompt` and
  `profilePromptComponents` take the same block. A playbook's
  `require_evidence` joins the profile's in the one #80 evidence gate
  (`runEvidenceChecks`). `agent.playbooks` is load-time config, NOT in the
  cfgMu allowlist.
- **Rules (#157)** go in a `## Rules` block immediately ahead of the profile's
  SOUL.md/INSTRUCTIONS.md blocks (workers, reviewers, automation runs; the
  dependency analyzer gets it at the top of its prompt). `internal/rules` reads
  `~/.itervox/rules.json` < `.itervox/rules.json` < `.itervox/rules.local.json`
  from disk on every dispatch (`startRun` → `runHandle.rules`; NOT a cfg field,
  so nothing joins the cfgMu list), merges by id (a user `must` rule is
  locked), filters by project/profile/backend scope, and records hash + ids on
  `RunEntry`/`RunRecord`/`CompletedRun`. A template that prints `{{ rules }}`
  (or a field of it) suppresses the automatic block. JSONC goes through
  `config.ParseJSONC` / `config.PatchJSONC` / `config.WriteJSONCFile`, the same
  reader/writer as the settings layers. `.itervox/rules.json` is committable;
  `.itervox/rules.local.json` is gitignored by `itervox init` / `init --update`.
- **Memory (#202)** goes in a `## Memory` block after the rules and ahead of
  SOUL.md. `internal/memory` reads `~/.itervox/memory.json` (private;
  `ITERVOX_USER_MEMORY`) and `.itervox/memory.json` (project shared,
  committable: `!/memory.json` / `!.itervox/memory.json` carve-outs, checked
  by repo readiness) on every dispatch (`startRun` → `runHandle.memory`; NOT
  a cfg field). Pinned entries always, the rest ranked by BM25 against the
  issue (or, with `memory.search: hybrid` and `memory.embeddings.endpoint`,
  BM25 fused with cached int8 embeddings by reciprocal rank fusion) within
  `memory.token_budget` and what the rules leave of
  `memory.prompt_share_tokens` (all load-time, NOT in the cfgMu list).
  Selection on the loop only reads the in-memory vector cache; embedding
  calls run off the loop (`warmMemoryAtStart` joined by `memoryWg`, the
  tracker-poll goroutine, and HTTP goroutines for `memory-search`), and a
  run whose query vector (or every entry vector) is not cached is ranked,
  reported and counted as BM25 (`itervox_memory_embedding_fallbacks_total`).
  The poll's warm-up is bounded by what is left of the poll budget
  (`StartedAt + Budget`, recorded as `trackerPollResult.MemoryWarm`), so an
  embeddings outage never reaches the tracker-poll watchdog or
  `TrackerBreaker`; `memory.embeddings.timeout_ms` is capped at 10000.
  `Semantic.WarmEntries` is serialized and reads the memory files itself
  under its lock; an unparseable file never shrinks its vector cache. An id
  in both files resolves to the project copy everywhere (`scopePrecedence`:
  selection and `Store`'s `files.find`, so `RecordUse` bumps the copy used).
  Only `active` entries are used (`proposed` lessons wait for approval).
  The run records `MemoryIDs` on `RunEntry`/`CompletedRun`; the selection is
  a prompt-digest component (`PromptParts.Memory`, written only when
  non-empty). Usage (`lastUsed`/`useCount`) is updated ONLY via
  `EventMemoryUsed` (sent by the worker once the block reaches the agent),
  whose loop handler hands the file rewrite to a `goSafe` goroutine joined
  by `memoryWg`. Every save redacts secrets (`logging.RedactString`) and
  rejects entries over the size caps; writes go through `atomicfs` under the
  package's process-wide lock.
- **Lessons (#203)** are `lesson` memory entries Itervox proposes itself
  (`status: proposed`, never used until approved). Detection is event-loop
  only: a person's `EventProvideInput` (never an agent's answer, `FromAgent`)
  / a tracker reply (`applyReplyChecks`) →
  `observeInputReply`, `EventSessionMessageDelivered` → `observeSteers`, and a
  worker's `TerminalSucceeded` after a failed/stalled run → `observeRunSucceeded`.
  The loop records corrections in `State.LessonCorrections`, applies the
  per-issue rate limit in `State.LessonProposals`, resolves the drafting
  profile (`lessonDraftPlan`, cfgMu read on the loop) and hands drafting plus
  the proposal write to a `goSafe` goroutine joined by `lessonWg`, which
  reports back with `EventLessonDrafted`. Drafting goes through `o.runner`
  with the sandbox mode, an empty temp dir and a hard token/time budget,
  falling back to `memory.TemplateDraft`. Tests must use fake runners
  (`gateRunner`, `blockedRunner`); never a real CLI. `memory.lessons.*` is
  load-time config, NOT in the cfgMu list. Rejections live in
  `.itervox/lessons-rejected.json` (normalized words + fingerprint, and
  the signed words that keep a lesson's opposite apart). Lesson matching
  (`memory.Similarity`) keeps negation (`signedWords`,
  `lessons_negation.go`): "Do not round totals" and "Round totals" are
  different lessons; a rejection recorded without signed words still
  matches both (fail closed).
- **Git policy.** `.itervox/agents/**` is committable — `itervox init` patches the
  root `.gitignore` so the files are not swept under a broad `.itervox/` ignore.
  Conversely, `.itervox/HEARTBEAT.md`, `.itervox/.env`, runtime queue files, and
  daemon logs MUST remain gitignored as transient runtime state.
- **Migration entry point** is `itervox init --update --workflow WORKFLOW.md`.
  It writes a `WORKFLOW.md.bak` next to the workflow, extracts each profile's
  inline `prompt:` into `INSTRUCTIONS.md`, generates a starter `SOUL.md`, patches
  the root `.gitignore`, and stamps `itervox_schema_version: 2`. Then (#239) it
  moves the layered front-matter keys to `.itervox/settings.jsonc` (see
  "Settings layers" above); `--dry-run` previews that move and writes nothing.
- **`.itervox/HEARTBEAT.md`** is the daemon liveness file. Written on startup by
  `cmd/itervox/heartbeat.go` and refreshed after state changes at a bounded
  interval (15s by default). Atomic write via `atomicfs.WriteFile`. The dashboard
  URL, schema version, workflow path, capacity, queue pressure, dependency audit
  summary, input-required count, and last notable error live here. Never commit.
- **`.itervox/handoff/<ISO8601>_<role>.md` is the agent pipeline handoff dir.**
  Each worker run writes a Markdown deliverable at this path on the issue's
  worktree branch; the orchestrator pre-renders all prior handoffs (sorted
  chronologically by filename prefix, budget-truncated oldest-first) into every
  subsequent worker's prompt as a `## Prior Agent Handoffs` block. Liquid bindings
  `{{ run.timestamp }}` and `{{ run.handoff_path }}` expose the current run's
  metadata to the agent; `{{ run.decisions_path }}` (#218) names the run's
  decision log, `<ISO8601>_<role>.decisions.tsv` next to the handoff, read
  defensively (bounded, redacted) by `GET /api/v1/issues/{identifier}/decisions`. The directory is committable via a `.gitignore`
  carve-out (`!.itervox/handoff/`, `!.itervox/handoff/**`, added alongside the
  agents carve-out by `itervox init` and `itervox init --update`). Non-success
  worker exits (`TerminalFailed`, `TerminalStalled`) rename the in-flight file
  to `<basename>.partial.md` so partials are visible to the next agent without
  being mistaken for completed work; `TerminalInputRequired` does not rename
  (the agent will resume).
  The agent controls this directory, so every daemon read and write in it goes
  through an `os.Root` of the worktree (`handoff_open.go`, `worktree_files.go`):
  reads (both prompt blocks, the lesson recipe, the decision logs) take
  regular files only, never through a symlink and never blocking
  on a FIFO, bounded, and the prompt blocks redact; writes (the synthesized
  handoff, the operator-review and plan handoffs, `plan-checks.json`, the
  partial rename) replace what is at the path, never write through it, and
  refuse a directory that leads outside the worktree. The same holds in the
  reviewer's folder (`.itervox/review/<identifier>/<profile>/`: the verdict,
  which the event loop reads in `readFinishedVerdict`, the baseline, a
  flagged verdict) and for the evidence file (`.itervox/evidence/`). Never
  open a file the agent may have written with plain
  `os.ReadFile`/`os.WriteFile`: a FIFO there would block the reader, on the
  event loop the whole daemon.
- **`.itervox/knowledge/<slug>.md` is the approved project brief** —
  committable (`!.itervox/knowledge/` carve-out, added by `itervox init
  --update`), reviewed in git; each section carries a daemon-written
  `<!-- itervox-source: … -->` citation (kind, id, revision, URL) that
  staleness compares with the tracker. Proposals and refresh status are
  runtime (`.itervox/runtime/knowledge/`, already ignored by `runtime/`).
- **`.itervox/issues/*.md` is the local tracker's data (#85)** — committable
  like `agents/` (`itervox init` adds the `!.itervox/issues/` carve-out). The
  directory is the source of truth: `internal/tracker/local` rescans it on
  every call, serves a malformed file's last good version and never writes
  to it until it parses (a file with a git conflict that starts outside a
  code fence counts as malformed, even when it parses — erring toward a
  conflict; Itervox escapes a
  `<<<<<<<` line in text it writes, like the comment structure, so its own
  writes never do). Written so git merges it:
  a comment Itervox writes (CreateComment, the sync) is a file of its own in
  `<identifier>.comments/` (one per comment, never rewritten; read only as a
  regular file, ≤ 1 MiB; written through an `os.Root` of the folder, never
  into a comment folder that is a symlink or a file), never an edit of the
  issue file; comments are ordered by `commentOrder` (the file's in file
  order, each comment file after the file comments it follows: CreateComment
  records how many there were, `follows:`, so a reply added below a question
  in the file comes after it; any other comment file by time), the same for
  the issue and the sync; a sync apply is all or nothing (comments first,
  then fields; a failure removes, by name, only the comment files it wrote),
  and a pulled issue's file is written after its comments (its comment folder
  holds the number meanwhile, and no read serves it half made); a comment
  file that names no time keeps its first modification time while running,
  and the sync identifies it by its file name; text is written with LF
  line endings, as it is read; no write stamps `updated:`
  (one left by an earlier version is dropped at the next write; UpdatedAt is
  the newest of the file's mtime and its comments); a new identifier is past
  every number any comment folder or any ref git knows has (`git log --all`
  over the folder through gitexec, run before taking the tracker's lock,
  cached 30 s, never for a caller that gave up; a failure keeps the last
  good answer). Watch watches each comment folder on Linux only (kqueue
  holds a descriptor per file in a watched folder; on Windows fsnotify's
  Add waits for its reader goroutine, which can be blocked handing the
  watch goroutine an event), and drops a folder's watch on its
  Remove/Rename event (a checkout makes it again, maybe with the same
  inode number); elsewhere the safety-net rescan finds outside comment
  files. A batch of comment writes releases the tracker's lock between
  files (each costs a sync to disk). Comments under the file's
  `## Comments` heading are still read and kept.
  `parent:` is a sub-issue link (never a blocker) the local tracker writes
  from NewIssue.ParentID / FollowUpParent and reads in FetchIssueFamily
  (fails closed on a missing parent or any file that does not parse; a
  parent and a blocker reference resolve through one case-insensitive
  lookup, `lookupLocked`);
  `assignee:` carries domain.Issue.Assignees, and `tracker.assignee`
  (load-time, NOT in the cfgMu allowlist) narrows the local lists, never a
  read by ID, and is the assignee of New task's task (either choice:
  tracker.NewIssue.OperatorTask) and of an issue the sync pulls
  (`ownAssignees`); an agent's issue and a split's stay unassigned (#182).

When editing migration or schema-validation code, expect tests under
`cmd/itervox/init_migrate.go`/`init.go` and `internal/config/validate*.go` to
gate the change.

---

## Package dependency order (no circular deps)

```
domain ─────┬── tracker (interface + adapters: linear, github, local, memory;
            │            tracker/store is the local store, tracker/webhook the
            │            signed Linear/GitHub webhook receiver that refreshes
            │            it by issue — imports metrics, not store; #131)
            │     ├── tracker/store (local tracker store, #113: wraps a Linear
            │     │   or GitHub adapter; imports tracker, domain, atomicfs)
            │     └── tracker/localsync (#118: two-way sync of kind: local
            │         files with Linear or GitHub, off the event loop;
            │         imports tracker, tracker/local, outbox, atomicfs)
            ├── prompt (Liquid template rendering)
            ├── logbuffer (per-issue ring buffer)
            └── prdetector (PR URL detection)

extsessions (stdlib + logging — discovery, transcripts and read-only
            liveness of agent sessions started by hand, #178; imported by
            orchestrator and cmd/itervox)

tmuxctl (stdlib, plus creack/pty on Unix for the live terminal's PTY —
         the tmux CLI: list/capture panes, paste text, an allowlist of keys,
         new/kill session, attach-session in a PTY (#298); the ONLY package
         that writes to processes itervox did not start; imported by
         cmd/itervox)

procgroup (stdlib, plus golang.org/x/sys/windows on Windows — own process
           group + group SIGKILL re-sent until ESRCH on Unix, a kill-on-close
           Job Object on Windows; the one shared kill path for agent runners
           and hooks, and the Windows shell resolver)

winflock (Windows only, golang.org/x/sys/windows — LockFileEx behind the
          pid, WORKFLOW.md, API-token and hub locks; imports no internal package)

filelock (stdlib, plus winflock on Windows — the cross-process sidecar
          lock (flock / LockFileEx, polled to a deadline) that serializes a
          read-modify-write of a shared file: tokens.json (apitokens) and
          packs.lock.json (packs); imports no other internal package)

metrics (stdlib only — process-wide counters + hand-written Prometheus text
         exposition; a leaf imported by tracker, orchestrator, server,
         logbuffer, depsanalysis, memory and related. It imports NO
         internal package: the View is injected by cmd/itervox from
         Snapshot(), never cfgMu)

planreply (stdlib only — a plan's open questions rendered for a tracker
           comment or a Slack post, and a person's reply ("Q1: B; Q2:
           other — …") read back into answers and a message, bounded to
           the plan's limits; imported by cmd/itervox and hub/slack, #409)

logging (stdlib only — RedactingHandler / RedactString; OneLine / WebLink,
         the cleaners of another source's titles and links that related
         work and research share; and DefuseUntrustedTags, the one defuser
         of the project-context and untrusted-work-data delimiter tags;
         imported by agent, orchestrator, related, server, knowledge and
         cmd/itervox)

sysmon (system visibility: per-run resource sampling, activity audit,
        machine status — imports atomicfs and logging, plus gopsutil
        (non-Linux) and cilium/ebpf (Linux precise mode); a
        procgroup.Observer that cmd/itervox adds, and a separately locked
        store, NOT orchestrator State; imported by orchestrator
        (RunMonitor), server and cmd/itervox)

cors (stdlib only — the server.allowed_origins CORS allow-list, #231;
      imported by server, hub and config)

egress (network egress for isolation: process — the per-run allowlist
        HTTP CONNECT proxy, its Unix-socket relays and the in-sandbox
        forwarder; imports logging and metrics only; imported by config
        (allowlist entry parsing), agent and orchestrator)

apitokens (stored API tokens + scopes, #214 — imports atomicfs and
           filelock only; used by server, hub and cmd/itervox)

attachments (files attached to tasks and plan rounds: staging, claim,
             delivery into a run's folder through os.Root — imports
             atomicfs only; used by orchestrator, server and cmd/itervox)

memory (managed memory files, BM25/hybrid selection and the `## Memory`
        block — imports atomicfs, config, logging, metrics; imported by
        orchestrator, server, related, answers and cmd/itervox)

answers (the answers log, repeated-answer detection and the earlier
         answers drafts keep citing — imports atomicfs, logging, memory;
         imported by orchestrator and cmd/itervox)

knowledge (the project brief: sources, cited brief compile, staleness,
           proposals, approve/reject, the `## Project context` block —
           imports domain, atomicfs, logging; files only, never a
           tracker or agent; imported by orchestrator, server and
           cmd/itervox)

related (related work, docs/design/manager.md §3: the index, the
         relevance bar and the `## Related work` block — imports logging,
         memory (BM25 terms and formula, int8 vectors, rank fusion) and
         metrics (its embeddings fallback counter); pure, no tracker,
         files or network; imported by orchestrator and cmd/itervox)

gitexec (stdlib only — the ONLY way to run `git`: scrubs GIT_DIR/GIT_WORK_TREE
         & co. and requires a dir; audited by TestNoRawGitExecOutsideGitexec.
         ReadCommand reads a work tree someone else may be writing — an
         agent's worktree, a person's checkout — and never writes its index.
         In a worktree of a registered container (TrustWorktrees, which
         workspace.NewManager calls in worktree mode) every command names
         the repository itself: GIT_DIR/GIT_COMMON_DIR/GIT_WORK_TREE from
         the trusted repository, never the agent-writable .git or
         commondir; a rewritten .git or extensions.worktreeConfig fails
         closed (cmd.Err is a *RefusedError: callers test
         gitexec.Refused and never read it as "no work tree" — the
         evidence gate, the verify seal, the reviewer's branch check and
         egress's push remotes fail closed, and workspace.EnsureWorkspace
         and itervox run's CheckoutProvider refuse such a worktree before
         any agent starts; the worker holds a run whose agent broke it).
         Every such command also carries worktreeSettings (`-c`: fsmonitor
         off, diff.ignoreSubmodules=dirty, no submodule recursion): a
         submodule's repository comes from files the agent writes and git
         starts git in it without the pin. diff-files, diff-index and a
         whole-tree add ignore them, so daemon code never runs those over
         an agent's index with submodules in it (attest drops them first).
         The most specific registered container wins (a reload registers
         again; nothing is pruned); only git's answer on
         extensions.worktreeConfig is cached, never a failure.
         AgentDirectories (directory mode) only turns
         core.fsmonitor off, so `isolation: process` in directory mode
         fails the load (config.ValidateIsolationWorkspace, in Load and
         Explain; LoadWith OwnWorkspaces skips it for itervox run and live
         evals) unless agent.isolation_allow_directory_mode, honoured only
         in the local settings layer (load-time, NOT in the cfgMu
         allowlist). EnvironFor gives a program that runs git itself (gh,
         workspace/pr.go) the same pinning, or an error to refuse it.
         itervox run registers its worktrees
         (workspace.GuardRunWorktrees) and, with a sandboxed profile,
         uses one unless --worktree=false (refused without the opt-out).
         LinkedWorktree is the same check for the sandbox's git-dir
         grants. agent.PrepareIsolation refuses a sandbox whose
         workspace holds a repository Itervox's git may use
         (RepositoryInReach: a checkout other than a pinned worktree, a
         git dir or inside one, or the folder of a registered container's
         repository; a New session in the project) unless the opt-out
         (IsolationInputs.AllowWritableRepository): no sandbox can protect
         a file git reads that does not exist yet (commondir) or a
         renamed .git.
         ReadSmallFile is the non-blocking, regular-files-only read for an
         agent-written file read where blocking would stall the daemon.
         Every command has a WaitDelay)

workflow ──── config ──── workspace (hooks — also imports procgroup, gitexec,
                                     atomicfs and logging)

issueplan (issue plans: schema, store, prompt, planner turn, throwaway
           checkout — imports agent, atomicfs, config, gitexec, logging;
           used by server and cmd/itervox; never orchestrator)

rules (layered JSONC rules, #157 — imports config only; used by orchestrator,
       server and cmd/itervox)

playbook (task-type playbooks, #218 — imports config only; used by
          orchestrator, app, packs and cmd/itervox)

packs (docs/design/packs.md: manifest parse/validation, install + lock,
       the config.PackResolver, envelope, doctor checks, import + update —
       imports agent (MCP route table, command quoter), config, atomicfs,
       filelock, logging, playbook, rules (+ yaml.v3);
       registers itself with config from init; imported by cmd/itervox and,
       blank, internal/evals; never orchestrator or server: run-time
       delivery is internal/orchestrator/pack_*.go over the load's
       ResolvedPack, with the CLI shapes in internal/agent/mcp.go)

agent (claude/codex subprocess runners — imports domain, config, egress,
       gitexec (LinkedWorktree, for the sandbox's git-dir grants), procgroup,
       logging)

attest (signed daemon-run checks, 0.3.3 — imports gitexec, logging,
        procgroup, atomicfs; used by orchestrator and cmd/itervox)

guardrails (agent shims, pre-push hook, approval broker, `itervox hook`
            decisions — imports agent, atomicfs, config, gitexec, logging,
            procgroup; never orchestrator or server)

orchestrator (single-goroutine state machine — imports agent, agentactions,
              answers, atomicfs, attachments, attest, config, depsanalysis, domain, egress, extsessions, guardrails,
              knowledge, logbuffer, logging, memory, metrics, outbox, playbook, prdetector,
              procgroup, prompt, related, rules, sysmon, tracker, workspace)

prwatch (GitHub PR events for managed PRs: webhook handler + conditional-
         request poller — imports metrics, tracker; used by cmd/itervox)

app (EnrichIssue business logic — imports domain, tracker; playbook for the card, #218)

server (HTTP API — imports domain, config, apitokens, attachments, guardrails, knowledge, logging, memory, rules)

mcpserver (`itervox mcp` stdio MCP server — an HTTP client of the daemon's
           API; imports apitokens and logging only, never orchestrator)

hub (the itervox hub, #228 — election, member set, scoped proxy, merged feed,
     Notifier; #229 notification settings, channel registry, digests and
     snooze, all hub-side state; imports apitokens, atomicfs, cors, logging, metrics, winflock, chi and fsnotify only,
     never orchestrator, server or config: it reaches every member, its own
     project included, over HTTP. Its tests import server for real members)
     └── hub/slack (#230 Slack channel over Socket Mode — imports hub,
         atomicfs, metrics, planreply, golang.org/x/net/websocket and
         yaml.v3; used by cmd/itervox only)

templates (WORKFLOW.md scaffolding)

evals (internal/evals: profile eval scenarios, judges, live runs and saved
       reports; embeds its fixtures/ for the released binary — imports
       orchestrator, agent, config, domain, atomicfs)
     └── evals/cli (the recorded/live/record/promote command line behind
         `itervox evals` and the contributor cmd/itervox-evals — imports
         evals only; never writes into the embedded fixtures)

referee (internal/referee: the CI referee behind `itervox referee` and the
         standalone cmd/referee — imports attest, config, gitexec,
         guardrails, logging, procgroup (`referee diff` runs probes in
         their own process group); never orchestrator. Its policy is read from the base
         ref only, never the working tree. `itervox referee` dispatches
         before loadDotEnv so checks never inherit .itervox/.env)
     └── referee/adapters (tool adapters behind `referee envcheck` and `diff`:
         built-in and generic deploy-tool adapters, install scans, probe
         parsing — stdlib only, gitexec at most; imported by
         internal/referee alone, never the daemon:
         TestAdaptersImportGuard)

cmd/itervox (wires everything)
```

---

## Frontend architecture

- **Vite + React 19 + TypeScript + TailwindCSS**
- **Design tokens**: `@itervox/ui` (`web/packages/ui`, CSS only) holds the Itervox look for the dashboard, the site and the desktop app's pages: `tokens.css` (colours, glass surfaces, radii, shadows, fonts; light/dark by `data-theme`, else the system setting), `surfaces.css` (`.glass-*`, `.pill`, `.segmented`, `.status-dot`), `adapters/tailwind.css` (the `theme-*` utilities) and `adapters/starlight.css`. `web/src/index.css` imports it and keeps only dashboard recipes. Change a token there, never in `web/src`, `site/src` or `desktop/dist`: `make ui-drift` (in `make verify`) fails on a redefinition, on a stale `desktop/dist/ui/` copy (`make desktop-ui`) and on favicon/app-icon copies that differ from `brand/`. Desktop translucency overrides go only in `desktop/dist/theme-overrides.css`, each with its reason.
- **State**: Zustand (`itervoxStore` for snapshot, `toastStore` for notifications, `uiStore` for view mode/filters, `tokenStore`/`authStore` for auth)
- **Server state**: TanStack Query (issues, logs — `staleTime: 10_000`)
- **Real-time**: SSE via `@microsoft/fetch-event-source` (NOT native `EventSource`) — needed so the connection can carry an `Authorization: Bearer` header. Single seam is `web/src/auth/authedEventStream.ts`, consumed by `useItervoxSSE`, `useLogStream`, and the per-issue log-stream in `queries/logs.ts`.
- **Auth**: bearer-token middleware gated by `ITERVOX_API_TOKEN`. Auto-generated ephemeral token on **every** bind — including loopback — unless `server.allow_unauthenticated: true` (renamed from `server.allow_unauthenticated_lan`, which still parses as a deprecated alias). All frontend HTTP goes through `authedFetch` in `web/src/auth/authedFetch.ts` — NEVER call `fetch()` or `new EventSource()` directly.
- **Auth model — scopes (#214)**: every authenticated request becomes a `Principal` (`internal/server/auth.go`) with a scope `viewer` < `operator` < `admin`. The bootstrap token (`ITERVOX_API_TOKEN`, the auto-generated token, `ITERVOX_SUPERVISOR_TOKEN`) is always admin; stored tokens in `.itervox/tokens.json` (`internal/apitokens`: SHA-256 hashes only, 0600, gitignored, flock-serialized atomic writes, in-memory index refreshed on own writes and by an mtime/inode check every 200 ms for `itervox token` writes from another process) carry their own scope; `server.allow_unauthenticated` makes every caller admin and ignores the store. `scopeMiddleware` enforces **one** table, `internal/server/route_scopes.go::routeScopes` (method + full chi pattern → scope, plus `public` / `agent_grant` entries for routes outside the bearer group); an undeclared route is refused (fail closed) and `TestEveryRouteDeclaresAScope` walks the chi router, so **every new route needs a line there**. Viewer is GET/SSE only; below admin, `snapshotForScope` / `profileDefsForScope` / `settingsLayersForScope` redact secrets (SSE frames are cached per scope). Agent-action/guardrail grants are a separate mechanism and unchanged. The dashboard reads `callerScope` from the snapshot (`useCallerScope`, `RequireScope`) only to hide controls; `authedFetch` toasts a `403 insufficient_scope` (header `X-Itervox-Required-Scope`).
- **Routing**: React Router v7 (file-based lazy pages)
- **DnD**: dnd-kit (`PointerSensor` + `KeyboardSensor` registered on all boards)
- **Schema validation**: Zod at SSE parse boundary and query results

### Key files

| File | Purpose |
|---|---|
| `web/src/store/itervoxStore.ts` | SSE snapshot, `patchSnapshot`, `refreshSnapshot` |
| `web/src/store/toastStore.ts` | Toast queue with auto-dismiss timers |
| `web/src/queries/issues.ts` | All issue mutations with optimistic updates + rollback |
| `web/src/queries/logs.ts` | Log fetch + sublog queries |
| `web/src/queries/projects.ts` | Project list query |
| `web/src/hooks/useItervoxSSE.ts` | SSE connection with exponential backoff |
| `web/src/hooks/useSettingsActions.ts` | Settings mutations — PUT/POST/DELETE with toast error surface |
| `web/src/store/uiStore.ts` | View mode, search, filters, accordion expansion |
| `web/src/types/schemas.ts` | Canonical Zod schemas (source of truth) |
| `web/src/pages/Dashboard/components/LiveOpsStrip.tsx` | Dashboard status strip over live capacity, queue pressure, dependency audit, retry/input, SSH, and automation activity |
| `web/src/pages/Dashboard/components/AutomationQueueList.tsx` | Durable automation queue list and local search surface |
| `web/src/pages/Dashboard/components/AutomationQueueDetailPanel.tsx` | Queue entry detail panel for trigger/profile/permission/dependency context |
| `web/src/pages/Dashboard/components/DepsGraph.tsx` | Read-only React Flow dependency graph over blocker -> blocked issue rows |
| `web/src/pages/Sessions/index.tsx` | Sessions panel (#178): one tab per agent session (input-required first, sessions started by hand last and read-only), transcript from the issue log stream or the CLI transcript (`SessionTranscript.tsx`), composer (provide-input reply or `POST /api/v1/sessions/{id}/message`); tmux: live screen + keys (`TmuxSessionView.tsx`), New session (`NewSessionForm.tsx`), tmux-missing banner/composer warning (`TmuxNotice.tsx`) |
| `web/src/components/itervox/IssueStatusChanges.tsx` | Per-issue status-change timeline rendered inside issue detail |
| `web/src/components/itervox/QueueSearchInput.tsx` | Shared local search input for queue-like dashboard panels |
| `web/src/pages/Rules/index.tsx` | Rules editor (#157): a tab per rules layer, form and JSON views, effective-rules preview; queries in `web/src/queries/rules.ts` |
| `web/src/utils/timings.ts` | Shared timing constants (TOAST_DISMISS_MS, SSE_RECONNECT_BASE_MS, …) |
| `web/src/auth/authedFetch.ts` | `fetch()` wrapper — injects `Authorization: Bearer`, throws `UnauthorizedError` on 401 |
| `web/src/auth/authedEventStream.ts` | SSE wrapper over `@microsoft/fetch-event-source` — same header injection, exponential backoff, 401 → `FatalSSEError` |
| `web/src/auth/tokenStore.ts` | Token storage (sessionStorage default, localStorage opt-in via "Remember"), cross-tab `storage` event sync |
| `web/src/auth/authStore.ts` | Auth state machine: `unknown` / `serverDown` / `needsToken` / `authorized` |
| `web/src/auth/scope.ts` | Token scopes (#214): `Scope`, `scopeAllows`, `normalizeScope`; `hooks/useCallerScope.ts` + `components/itervox/RequireScope.tsx` hide controls by scope |
| `web/src/pages/Settings/AccessCard.tsx` | Settings → Access (admin): stored API tokens — list, create, rotate, revoke via `queries/tokens.ts` |
| `web/src/auth/AuthGate.tsx` | Root wrapper — captures `?token=` from URL once, probes `/api/v1/health` then `/api/v1/state`, routes to app / login / error screen |
| `web/src/auth/UnauthorizedError.ts` | Typed error used by TanStack Query retry guards to skip retrying auth failures |

### Toast API

```ts
// Correct — addToast(message: string, variant?: 'error'|'success'|'info')
useToastStore.getState().addToast('Something failed', 'error');

// WRONG — do not pass an object; TypeScript accepts it but displays [object Object]
useToastStore.getState().addToast({ message: 'x', type: 'error' }); // ❌
```

---

## Known dead code (do not flag as bugs)

*Nothing is currently gated here.*

**Reviewer fan-out was ungated in #58.** `ReviewerProfileChain` previously
truncated its result to one entry, which made `AdvanceReviewChain`,
`ReadReviewVerdict`, `reviewVerdictRelPath`, `State.ReviewChainIndex`,
`State.ReviewOutcomes`, and `agent.review_quorum` statically unreachable. The
truncation is gone and every one of those now has a live read site, so they must
NOT be treated as dead code.

The two lifecycle defects that justified the gate are fixed and pinned:

1. **The chain never advanced.** The `TerminalSucceeded` handler identified a
   reviewer only via `state.Running`, which `ReconcileTrackerStates` deletes
   first when `tracker.completion_state` moves the issue terminal. It now
   reads the finishing run's own record (`State.LatestRun`, #127), which
   reconciliation does not delete.
2. **The workspace was cleared mid-chain.** The auto-clear decision keyed off
   `runStartsAReview` ("would a FRESH review start?"), which is false
   for a reviewer's own exit. It now also consults `reviewChainInFlight`, so the
   worktree survives until the quorum closes.

Both are covered by `TestMultiReviewerFanOutRunsEveryReviewerWithoutLooping`,
which runs the exact configuration that reproduced them and asserts one worker
plus both reviewers (no re-dispatch loop) and exactly one workspace clear.
`TestReplacedReviewerAdvancesTheChainOnce` pins the record-based identity: a
reviewer whose Running entry reconcile deleted still advances the chain, and a
late copy of its exit after the next reviewer replaced it does not.

---

## Gap analysis — avoiding false positives

When running static analysis or spawning gap-analysis subagents, enforce these
verification steps before flagging any issue:

### Data-race claims

Before claiming a field is accessed without a lock:

1. **Identify all write sites** — grep for every assignment to that field across the entire codebase.
2. **Check if a runtime setter exists** — for `cfg.*` fields, check if an HTTP handler calls a setter. If no setter exists, there is no concurrent writer and no race.
3. **Verify the field is in the `cfgMu` guard list** — only the fields listed in the cfgMu section above need locking. Other fields are read-only after startup.

### Context/timeout claims

Before claiming `context.WithTimeout(ctx, 0)` causes immediate cancellation:

1. **Check the field-specific parser** — timeout fields are mixed:
   - `agent.turn_timeout_ms`: `intField`; `<= 0` reaches runtime and intentionally disables the hard turn timeout because agent runners call `context.WithTimeout` only when the value is `> 0`.
   - `agent.read_timeout_ms`: `positiveIntField`; `<= 0` is replaced with the 30s default and cannot reach the read-deadline path from config.
   - `agent.stall_timeout_ms`: `intField`; `<= 0` reaches runtime and disables `ReconcileStalls` for runs whose profile sets no `stall_timeout_ms` of its own. Profile timeouts (`agent.profiles.<name>.read_timeout_ms` / `turn_timeout_ms` / `stall_timeout_ms`) accept only positive values; a `model_server` profile without them gets larger defaults while the run uses the profile's own backend (`ProfileTimeouts` takes the run's backend; the stall map is per run, `runStallTimeouts`), never below the agent-level value and never turning on an agent-level 0. Every read/turn/stall timeout, agent-level or per profile, is refused above `config.MaxTimeoutMs` (30 days) at load: `time.Duration(ms) * time.Millisecond` overflows past ~9.2e12 ms.
   - `hooks.timeout_ms`: `intField` followed by an explicit fallback; `<= 0` becomes the 60s hook default during config load.
2. **Check what the config default is** — look at `config.go:defaultConfig()` / `LoadFromFrontMatter` before flagging timeout behavior.

### File-existence claims

Before claiming a file has a bug:

1. **Verify the file exists** — `ls web/src/pages/<PageName>/` before assuming a lazy-imported route has no implementation.
2. **Check all lazy imports** — `App.tsx` has lazy imports for routes; confirm file existence with `ls` before flagging.

### "Already snapshotted" parameter claims

Before claiming a function uses live config instead of a snapshot:

1. **Read the function body, not just the signature** — a parameter named `cfg *config.Config` may exist but the function may still use `state.MaxConcurrentAgents` (the snapshot) internally. Check what variable is actually read at the decision point.

### Accessibility / already-fixed claims

Before claiming a component is missing an accessibility attribute:

1. **Read the actual file** — do not assume based on a description. Check the rendered JSX.

---

## Conventions

### Go

- `go test -race ./cmd/... ./internal/...` must pass — use `-race` in all test commands. The explicit package list is intentional so Go tooling does not walk `web/node_modules` after `pnpm install`.
- Package-level errors use `fmt.Errorf("package: ...")` with lowercase messages
- `errors.New` for static strings; `fmt.Errorf` with `%w` for wrapping
- `maps.Copy` (Go 1.21+) for map duplication — not manual `for k, v := range` loops
- `max(a, b)` / `min(a, b)` built-ins (Go 1.21+) — not if-chains for clamping
- `slog` for structured logging — not `log.Printf`
- Test files in `*_test.go` — always same package for whitebox tests

### TypeScript / React

- Components in `web/src/components/itervox/` — reusable
- Pages in `web/src/pages/<Name>/index.tsx` — route-level
- Mutation hooks in `web/src/queries/issues.ts` with optimistic updates + rollback
- Always use `useToastStore.getState()` inside effects/callbacks (not hook calls)
- `EMPTY_*` stable references as module-level constants — not `useMemo(() => [], [])` for empty arrays that depend on the full snapshot
- Keys on list items: use composite semantic key, not array index

---

## Verification before completion — MANDATORY

> **Canonical source for every agent that touches this repo, codex included.**
> AGENTS.md is a thin pointer that directs codex to read CLAUDE.md first; this
> section does not need to be mirrored anywhere. If you edit it, that edit is
> immediately authoritative for both Claude Code and codex.

You MUST NOT mark anything as "done", "shipped", "fixed", "ready",
"addressed", "implemented", "covered", or "resolved" from inference.
**Inference is forbidden as evidence**, including:

- Recognising related code, infrastructure, function names, or patterns
- Reading a passing top-level test suite (`make verify`, `go test ./...`)
- Recalling that you (or another agent) wrote the code earlier in the session
- Trusting another agent's, tool's, or user's claim of completion
- "I see the code that should do it"
- "The feature appears complete"
- "Mostly there"

These are CLAIMS. A claim is not verification. Treat every claim as
UNMET until proven by one of the evidence forms below.

### Evidence forms that count

Each form requires a runnable command whose output you can quote. "I
checked" without a quoted command and its output is not evidence.

1. **Named-test execution.** Run the exact test name from the
   acceptance criterion:
   ```bash
   go test -race -run '^TestFooBar$' ./internal/orchestrator/... -v
   ```
   The output MUST contain `--- PASS: TestFooBar`. If the output is
   `ok ... [no tests to run]`, the test does not exist — the criterion
   is UNMET regardless of how complete the surrounding code looks. A
   substring-match run (`-run TestFoo`) does NOT prove the named test
   exists; always anchor with `^...$`.

2. **Symbol-presence grep.** For acceptance criteria that name a
   specific counter, field, function, route, or constant:
   ```bash
   grep -rn 'automation_drops_self_reentry_total\b' internal/
   grep -rn 'PauseDispatchWhenAnyInState\b' internal/config/
   ```
   Zero hits = UNMET. A "similar" symbol is not the named one — do not
   substitute. Symbol presence proves declaration only; for behaviour
   criteria, also grep the call site / read site / increment site.

3. **Runtime output.** Run the actual command/action and quote the
   relevant output line. For e.g. an `itervox doctor` acceptance, run
   it and quote the line in the output that satisfies the criterion.

4. **Endpoint / file shape.** For HTTP routes, hit the endpoint
   (`curl ... | jq`) and quote the response shape. For files, read the
   path and quote the lines that match the criterion.

### Evidence forms explicitly REJECTED

- "I checked" without a quoted command and its output
- "All tests pass" when the acceptance names a specific test
- "The code is there" without citing file:line that matches the
  criterion verbatim
- "The user said it works" — treat as claim, verify independently
- A green `make verify` — proves "nothing regressed", not "the named
  criterion is satisfied"
- Memory of having implemented it — implementations can drift; the
  current tree is the only source of truth
- Presence of a sibling / related symbol — not the named one

### Mandatory completion annotation

For every item you mark done, write a `Verified by:` annotation
immediately below it, with the exact command and a one-line excerpt of
the relevant output:

```
- [x] Add automation_drops_self_reentry_total counter
  Verified by: grep -rn 'automation_drops_self_reentry_total\b' internal/
              → 4 hits: state.go:312, snapshot.go:88, dispatch.go:156, automation_test.go:412
              go test -run '^TestSelfReentryCounter$' ./internal/orchestrator/... -v
              → --- PASS: TestSelfReentryCounter (0.02s)
```

If you cannot produce a `Verified by:` annotation for an item, the item
is not done. Two possible reasons:

1. The acceptance is too vague to verify — escalate to clarify what
   would count as evidence before marking anything.
2. The work isn't actually finished — leave it open.

### Sampling — strict

For lists of 5+ items, sampling is permitted ONLY under all of these
conditions:

- The sample is the highest-risk subset (justify the choice in writing).
- The sample size is recorded (e.g. "sampled 3 of 9: items 4, 8, 9").
- **Unsampled items remain explicitly "claimed, unverified" — never
  silently promoted.**
- A 100% pass rate on a 30% sample does NOT promote the other 70%.
  They stay unverified until individually checked.

### "Looks done but isn't" — common evasions to refuse

- **Symbol exists, behaviour missing.** Function with the right name
  that no live caller reaches = UNMET. Grep the call site.
- **One sub-criterion of N.** An acceptance with multiple bullets is
  done when ALL bullets are verified, not when one is.
- **Test exists, body is a skip.** `t.Skip("TODO")` does NOT count as
  a passing test. Read the test body before quoting the PASS line.
- **Counter declared, never incremented.** `var fooCounter int` with
  no `fooCounter++` site is UNMET. Grep the increment.
- **Config field declared, never read.** Struct field with no read
  site is UNMET. Grep the read.
- **UI component imported, never rendered.** Presence in an imports
  block does not equal "visible to the operator". Grep the JSX usage.
- **Server route registered, handler is a 501.** Verify the handler's
  success path actually performs the work.
- **Logged-but-not-acted-on event.** An event written to a log file is
  not the same as an event consumed by a downstream system.

### When the user (or another agent) says "X is done"

Treat as a claim, not a fact. Run the acceptance check. If it passes,
confirm with the evidence. If it fails, surface the specific gap with
the exact command + output that proves the gap (don't just say "I
disagree"). The user is debugging the same uncertainty; corroborating
evidence is what they need.

### Failure mode

If something is marked done without a `Verified by:` annotation and is
later discovered unmet, the correct response is: revert the
done-marking, reopen the criterion, and write what was assumed vs. what
was true. This is the contract — it preserves the signal that an OPEN
item is genuinely open and a DONE item is genuinely done. A done-list
contaminated by inferred-completions is worse than no done-list at all,
because it silently consumes attention that should have caught the gap.

This rule is operationalised by the `verify-before-done` skill —
invoke it on every "are we done / is this ready / can I merge"
question. The skill enforces the same evidence rules; this section is
the canonical text.

---

## Never do

- **Do not commit** 
- **Do not add `.env` files** — secrets are injected at runtime via env vars (`.itervox/.env` is gitignored and loaded by the daemon on startup)
- **Do not mock `orchestrator.State`** in tests that check state transitions — pass real State values
- **Do not call `patchSnapshot` from settings mutations** — they must call `refreshSnapshot()` to get the authoritative server state
- **Do not call `fetch()` or `new EventSource()` directly in `web/src`** — use `authedFetch` from `web/src/auth/authedFetch.ts` and `openAuthedEventStream` from `web/src/auth/authedEventStream.ts`. The only exceptions are inside the auth module itself (`AuthGate` health/state probes and `TokenEntryScreen` token validation), which bootstrap before a token is stored. The same goes for `new WebSocket()`: the one raw socket is `web/src/auth/terminalSocket.ts` (#298, the live terminal, authenticated by a ticket an authed POST minted, never the bearer token); ESLint's `no-restricted-globals` refuses `WebSocket` anywhere else.
- **Do not call `os.Exit()` directly in `cmd/itervox/`** — use `fatalExit(code)` from `cmd/itervox/exit.go`. It runs the `onFatalExit` runtime-file cleanup (`daemon.pid`, `dashboard_url`, `HEARTBEAT.md`) that `os.Exit` would skip. (It no longer runs `stty sane`: since the terminal UI was removed in #240 nothing in `cmd/itervox` puts the terminal into raw mode — keep it that way; `itervox watch` must never read stdin or change a terminal mode.) The CI guard `make no-os-exit` (run by `make verify`) fails the build if a new `os.Exit()` appears outside `exit.go`. Tests and the `exit.go` file itself are the only exceptions.
- **Do not declare anything done by inference.** See "Verification before completion — MANDATORY" above. Every named test, counter, field, CLI subcommand, route, and UI surface in an acceptance section MUST be grepped or run, and the result MUST appear in a `Verified by:` annotation. Marking an item done without that annotation is a contract violation, not a style preference. The common evasions enumerated above (symbol-exists-but-callless, one-sub-criterion-of-N, test-body-is-skip, counter-declared-never-incremented, component-imported-never-rendered, route-registered-handler-is-501) are explicitly refused.
- **Do not move agent guidance into AGENTS.md if it is not codex-specific.** AGENTS.md is a thin pointer at CLAUDE.md plus a small "Codex-specific notes" section. Architecture invariants, the `cfgMu` allowlist, verification rules, conventions, false-positive patterns, the Never-do list — all of those live ONLY in CLAUDE.md and AGENTS.md tells codex to read them there. If you find yourself duplicating a CLAUDE.md section into AGENTS.md, stop: either the content belongs in CLAUDE.md (where it already is) or it's genuinely codex-specific (in which case it shouldn't be in CLAUDE.md). Picking only one home is the contract.
