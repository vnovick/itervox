# Configuration Reference

Itervox is configured via a single `WORKFLOW.md` file in your project root
(or wherever you point `--workflow`). The file contains a YAML front matter
block followed by a Liquid-templated agent prompt.

**Note:** `server.port` defaults to `8090` — a fixed port, so the dashboard URL is stable across daemon restarts **and** config reloads (the socket stays bound while WORKFLOW.md reloads; only changing `server.host`/`server.port` rebinds it). The bound URL is written to `.itervox/dashboard_url` (read by Vite's dev proxy) and surfaced in `HEARTBEAT.md` + the startup banner. To run several daemons on one machine, give each repo a distinct explicit `server.port`, or set `server.port: 0` to let the OS pick a free port per daemon. If the port is already taken, startup fails loudly naming the holding process — Itervox never silently shifts to a neighbouring port. Previous v0.1.x behaviour (`port omitted → no HTTP server`) is removed; if you genuinely want to run without the dashboard, kill the dashboard process or run `itervox` with a binary that omits the listener (currently not supported via config).

```markdown
---
itervox_schema_version: 2

tracker:
  kind: linear
  api_key: $LINEAR_API_KEY
agent:
  command: claude
workspace:
  root: ~/.itervox/workspaces
server:
  port: 0  # 0 = OS picks a free port (recommended for multi-repo setups); pin a number for a stable URL
---

You are working on {{ issue.identifier }} — {{ issue.title }}.
{{ issue.description }}
```

The prompt template is re-rendered on every agent turn. It has access to
`issue.*` (identifier, title, description, state, priority, labels,
blocked_by, branch_name, …) and the `attempt` counter on retries.

## Settings files and WORKFLOW.md (#239)

The runtime sections — `agent`, `automations`, `dependencies`, `hooks`, `hub`,
`needs_person`, `polling`, `pr_lanes`, `server`, `tracker` and `workspace` — are layered
settings. Each can
live in three JSONC files with one published schema
(`https://itervox.dev/schema/settings.schema.json`, `itervox config schema`):

| Layer | File | Wins over |
|-------|------|-----------|
| `user` | `~/.itervox/settings.jsonc` (`ITERVOX_USER_SETTINGS`; `off` disables it): personal defaults | defaults |
| `workflow` | `WORKFLOW.md` front matter (deprecated for these sections) | user |
| `project` | `.itervox/settings.jsonc` (committed) | workflow |
| `local` | `.itervox/settings.local.jsonc` (gitignored) | project |

- `WORKFLOW.md` holds the prompt: its body is the Liquid template, and it stays
  the import/export format (`itervox import`, `itervox export --symphony`). Its
  front matter keeps the schema marker, the non-layered sections (`guardrails`,
  `memory`, `sessions`, `pr_events`), `agent.profiles`, `agent.available_models`
  and the legacy `agent.reviewer_prompt`.
- Front-matter keys still apply. `itervox doctor` lists each as `deprecated:`
  with where it moves (`.itervox/settings.jsonc`); the startup log names them
  once. A key also set in the project or local file is a conflict: that file
  wins, and the conflict is reported once. A user-file value under the front
  matter is a default the project overrides, not a conflict.
- `itervox init` (every template, and `itervox quickstart`) writes the layered
  sections to `.itervox/settings.jsonc`, so a new project has nothing
  deprecated.
- Secrets are `$VAR` references in settings files (`"api_key": "$LINEAR_API_KEY"`);
  values stay in the environment or `.itervox/.env`. Writers refuse an inline
  secret.
- `itervox init --update` moves the keys (with `WORKFLOW.md.bak` first,
  comments kept, `--dry-run` to preview). Dashboard saves of tracker states,
  the failed state, the project filter and scope, `dependencies.analysis_mode`
  and automations write the project settings file (or the local one when it
  already sets the key) and remove the key from `WORKFLOW.md`.
- Live reload (#245): the daemon watches the user, project and local settings
  files together with `WORKFLOW.md` (one 2 s debounce, the same validation, the
  same drain-then-reload), so a hand edit of any of them applies without a
  restart. A settings file that does not exist yet is watched by its path, so
  creating it is picked up; deleting it reloads without that layer. Itervox's
  own writes (Settings page saves) never reload; `itervox config set` and
  `itervox init --update` reload a running daemon once. An edit that does not
  load keeps the running config, logs one error naming the file and line, and
  shows on the dashboard banner. `itervox doctor` lists the watched files. The
  `cfgMu` runtime fields are unchanged.

See the site guide "Moving settings out of WORKFLOW.md"
(`site/src/content/docs/guides/settings-migration.mdx`).

Any string value of the form `$VAR_NAME` is substituted with the corresponding
environment variable at load time. Unset variables resolve to an empty string.

The canonical schema lives in `internal/config/config.go`. Runtime-editable
fields are also mutable via the dashboard Settings page and persist back to
`WORKFLOW.md` automatically.

---

## `tracker`

| Field | Type | Required | Default | Description |
|---|---|---|---|---|
| `kind` | string | yes | — | Tracker backend: `linear`, `github` or `local` (one Markdown file per issue in `.itervox/issues/`; no `api_key`; `project_slug` is the optional identifier prefix, default `ITX`) |
| `api_key` | string | yes | — | API key. Use `$ENV_VAR` for env var substitution |
| `project_slug` | string | github: yes | `""` | GitHub: `owner/repo`. Linear: optional project slug filter (empty: every project), ANDed with `assignee` and `labels` |
| `assignee` | string | no | `""` | Linear only (#182): only issues assigned to this user — `me` (the API key's user), a user id or an email. Alone it reads the user's issues across every project and team the key can read; with `project_slug`, the intersection. Resolved once per load (off the event loop) and cached. An issue that leaves the scope mid-run (reassigned, label removed, moved out of the project) finishes its run, gets no new one and shows "out of scope"; Itervox's writes never set an assignee. `itervox doctor` checks the user resolves and its issues are readable |
| `team` | string | no | `""` | Linear only, with `assignee` (#182): only this team's issues, by key or id |
| `labels` | []string | no | `[]` | Linear only (#182): only issues carrying ANY of these labels, ANDed with project and assignee. Projects, assignee and labels are switchable at runtime from Settings → Tracker Scope (persisted to these keys) |
| `filter` | list of groups | no | none | Linear and GitHub (#198): groups of conditions (`projects`, `teams`, `assignee`, `labels_any`, `labels_all`, `labels_none`, `priority`, `states`, `cycle`, `milestone`); every condition in a group must match, any group matching reads the issue. Replaces `project_slug` (Linear) / `assignee` / `team` / `labels`, which are one implicit group otherwise; both set is a validation error. GitHub supports `assignee`, the label conditions, `states` and `milestone` (one issue search per group, one per label for several `labels_any`, unioned and de-duplicated); others are a validation error. `states` narrows `active_states` (the working state always stays in). Every read path uses the same filter; a change rebaselines automation polls. Edited from Settings → Tracker Scope (written as one flow-style line, the legacy keys commented out, no reload). `itervox doctor` validates it and prints the match count. Full reference: site configuration page, "Tracker filter" |
| `endpoint` | string | no | Linear: `https://api.linear.app/graphql`; GitHub: provider default | Override the API endpoint |
| `active_states` | []string | no | `["Todo","In Progress"]` | Issue states considered ready to work |
| `terminal_states` | []string | no | `["Closed","Cancelled","Canceled","Duplicate","Done"]` | States treated as permanently done |
| `backlog_states` | []string | no | Linear: `["Backlog"]`, GitHub: `[]` | Always fetched; shown as leftmost Kanban column(s) |
| `working_state` | string | no | `"In Progress"` | State assigned when an agent starts. Empty string disables the transition |
| `completion_state` | string | no | `""` | State assigned on successful completion. When set, the issue leaves `active_states` so it is not re-dispatched |
| `failed_state` | string | no | `""` | State assigned when max retries are exhausted. When empty, failed issues are paused instead |
| `outbox` | bool | no | `true` | Enables the write-ahead outbox for tracker state transitions and comments: writes are persisted durably (`.itervox/outbox.json`) and flushed by an independent worker instead of being made synchronously from the orchestrator's completion/failed-state paths. Set `false` as a kill switch to restore the old synchronous behavior. Load-time only (no runtime setter). Pending/degraded entries are visible in the dashboard's Outbox panel and LiveOps tile, with per-entry Retry/Discard controls; an entry enqueued with no observed from-state baseline (currently only the issue-discard path) is exempt from supersede-reconciliation, so Discard is the operator remedy for a stuck entry. Comments carry an idempotency key, so a retry checks whether the earlier attempt landed before posting again (never a duplicate; an unanswerable lookup defers). A write rejected by a tracker rate limit waits for the published reset, shows a "rate limited until HH:MM" chip, and does not count toward the degraded badge. With `outbox: false`, input-required questions and replies are posted with a single direct attempt instead of being queued, so they are not durable and not ordered, and replies are matched to the most recent question by position. Operator comments posted from the dashboard (`POST /api/v1/issues/{id}/comment`) also go through the outbox when it is enabled; with `outbox: false` they are posted directly (`200`), and entries left from an earlier outbox-on run stay visible with Retry/Discard but are delivered only once the outbox is enabled again. If the outbox cannot store an input-required question (for example `.itervox/` is not writable), the question is posted directly once instead, without a key |
| `push_interval_ms` | int | no | `10000` | Coalesced push (#115, needs `outbox: true`): a tracker write waits this long in its issue's batch; inside one batch only the issue's last state move is sent (GitHub state labels merge with it; `label_transitions` are written on their own, not batched) and comments keep their order. The write shows in the local tracker store at once (board, tick, automations), while reconciliation still compares against the tracker's own state. Batched writes are durable in `.itervox/outbox.json`, so a crash before the push loses nothing. Urgent writes are pushed at once with the issue's earlier queued writes: input-required questions and the replies sent back to the agent, the max-retries-exhausted failure comment, the move to `failed_state`, the rate-limit auto-switch "budget exhausted" comment, and operator comments posted from the dashboard (`POST /api/v1/issues/{id}/comment`). `0` disables batching; a negative value falls back to the default. Load-time only |
| `label_transitions` | list | no | none | Label edits the daemon makes itself, with no agent run, when an issue enters a state (#368). Each entry: `on_state` (required, any case; terminal states such as `Done` are allowed), `remove` and/or `add` (label names), `only_managed` (default `true`: only issues an Itervox worker or reviewer run started on). Labels are named, never created. See "Label transitions" below. Load-time only |
| `comment_commands` | map | no | off | `/itervox run [profile]`, `/itervox stop`, `/itervox review` in GitHub issue comments, from users with write access or listed in `allow`. Keys: `enabled`, `allow`, `allow_token_user` (the token's own account, which agents also use; default `false`), `reply_to_unauthorized`. GitHub only; each comment is acted on once (recorded in `.itervox/comment_commands.json`). See docs/github-tracker.md "Comment commands" |
| `sync` | map | no | off | `local` only (#118): two-way sync of the issue files with Linear or GitHub. Keys: `kind` (`linear` or `github`), `api_key`, `project_slug` (required for both: the Linear project new issues are created in, or `owner/repo`), optionally `assignee`, `team` and `labels` (Linear: they narrow the project pulled from, #182), `endpoint`, the remote's `active_states` / `terminal_states` / `backlog_states` / `completion_state` (same keys and defaults as above), `state_map` (local name → remote name), `pull_states` (remote states pulled into new files; default the active and backlog states and `completion_state`), `interval_ms` (default `60000`), `full_sync_interval_ms` (default `3600000`). Runtime state in `.itervox/sync_ledger.json` and `.itervox/sync_outbox.json` (gitignored). See the Local issues guide |

### Label transitions (`tracker.label_transitions`)

When an issue reaches a state, swap its labels without an agent run (#368).
A team that dispatches by label can mark finished agent work so it stops
reading as queued work:

```jsonc
"tracker": {
  "filter": [ { "assignee": "me", "labels_all": ["itervox-compatible"] } ],
  "label_transitions": [
    { "on_state": "Done", "remove": ["itervox-compatible"], "add": ["itervox-built"] }
  ]
}
```

- **When.** Once per entry into `on_state`: the daemon sees the issue's
  state change (from `X` to `on_state`) and writes the edit. Staying in the
  state writes nothing more; leaving it and entering it again applies the
  transition again. The first time the daemon sees an issue is a baseline,
  not an entry. `Canceled` never applies a `Done` transition: the state must
  match (ignoring case). Entries with the same `on_state` are merged into one
  edit; a label one of them adds is never removed by another.
- **Which issues.** With `only_managed: true` (the default) only issues an
  Itervox worker or reviewer run started on. The daemon records that itself
  at dispatch (in `label_transitions.json` in its log directory), not from a
  tracker label or anything an agent writes, so a person's own `Done` issue
  that happens to carry the label is left alone. Automation runs do not make
  an issue managed. An entry with `only_managed: false` applies to every
  issue the daemon has seen in its scope (the candidate poll). An issue
  dispatched before the transitions were configured is not managed.
- **How the state change is seen.** From what the daemon already reads: the
  candidate poll, and for watched issues the poll no longer offers and that
  were not last seen in a terminal state (moved to `Done` or to review since),
  one batched by-ID read at most every 5 minutes (at most 50 issues a read;
  an issue that just left the poll is read first).
  No list of terminal issues is ever fetched (#155). A move between two
  terminal states (`Done` → `Canceled`) is not seen, and an issue whose state
  has not changed for 90 days is no longer watched (the ledger keeps at most
  1,000 issues).
- **How labels are written.** Linear resolves each name to a label id among
  the issue's team and workspace labels and sends one `issueUpdate` with
  `addedLabelIds` / `removedLabelIds` (the issue's other labels are not
  touched); GitHub looks each added name up on the repository (GitHub would
  otherwise create it), adds them in one request and deletes each removed
  name; the local tracker edits the issue file. An edit the issue already
  has is not written. An added label the tracker does not have fails the
  edit before anything is written, so the old label is never removed without
  the new one.
- **Failures and restarts.** Just before writing, the daemon reads the issue
  again and writes only while it is still in `on_state` (a later move wins).
  A failed write is logged, recorded under Recent failures and in the feed
  (`label_transition`, `failed`, once per entry), and retried with backoff
  (30 seconds, doubling, at most an hour) until it lands or the issue moves
  on. After 24 failed attempts (about 18 hours) or 7 days it is abandoned:
  logged as an error, recorded under Recent failures and in the feed
  (`abandoned`); never dropped silently. The ledger survives a restart: an
  applied transition is not written again, and an owed one is still applied.
  An issue the by-ID read does not return goes to the back of the next read
  and, with nothing owed, is no longer watched after 5 such reads in a row.
- **Audit.** Every applied edit is a `label_transition` event in the feed
  (`Done: -itervox-compatible +itervox-built`), shown by `itervox watch`, a
  line in the issue's log, and a **Label transitions** entry in the issue's
  evidence report (`GET /api/v1/issues/{identifier}/evidence`, `itervox
  evidence`). The per-run activity audit (`agent.activity_audit`) records an
  agent process's commands and files, so a daemon write is not in it.
- **`itervox run`.** The run's issue is managed; a move the run made into a
  transition's state is applied before the run exits: the run waits, at
  most 30 seconds after it settles, until its own issue has been read again
  (a failed read does not count). An edit it could not write is a summary warning, and
  with `--log-dir` the next run sharing the directory retries it.
- `itervox doctor` lists the transitions and names any label they add or
  remove that the tracker does not have.

---

## `polling`

| Field | Type | Default | Description |
|---|---|---|---|
| `interval_ms` | int | `30000` | How often to poll the tracker for new issues (milliseconds). The poll runs off the event loop (#187): one at a time, under a deadline of 3× the interval (at least 30 s, at most 2 minutes); a tick that finds the previous poll still running skips its own and logs a warning once the poll is past the interval plus half an interval. After three polls in a row hit a tracker timeout, network error or 5xx, tracker reads pause for two intervals (30 s to 5 minutes) and the poll shows as degraded on the dashboard, `HEARTBEAT.md` and `/api/v1/ready`. |
| `rate_limit_reserve_percent` | int | `10` | Share of the tracker's request budget held back for **writes**. When the remaining budget falls below it, Itervox stops spending requests on polling reads so state transitions, comments and the input-resume path can still land. Set `0` to disable shedding entirely. Separately, when the tracker actually rate-limits a request (Linear: HTTP 400 `RATELIMITED`; GitHub: 429/403), the published reset is recorded once for every caller, writes are admitted ahead of reads when it lifts (Linear requests are classified by GraphQL operation), calls fail fast when the reset is more than 60s away, and a recorded window is capped at 2 hours. |
| `automation_interval_ms` | int | `15000` | How often the automation event poll (`tracker_comment_added`, `issue_entered_state`, `issue_moved_to_backlog`) lists issues (#155). While the tracker reports less than 20% of its request budget left, the interval doubles after each poll, up to 8×, and returns to it once the budget recovers. The poll fetches only the states its rules need: their `filter.states` and `trigger.state`, the active states, and the backlog states only for `issue_moved_to_backlog`; never terminal states unless a rule names one. |

---

## `agent`

| Field | Type | Default | Description |
|---|---|---|---|
| `command` | string | `"claude"` | Agent CLI command (e.g. `claude`, `codex`, `/abs/path/to/wrapper`) |
| `backend` | string | `""` | Explicit backend override when `command` is a wrapper. One of `claude`, `codex`, `opencode`, `cursor`, `custom` (see the Backends guide). Inferred from `command` when empty (`claude`, `codex`, `opencode`, `cursor-agent`); always needed for `custom`. A backend that disagrees with a command whose binary is a recognised CLI (this field, a profile `backend`, a per-issue backend pin, or a `rate_limited` `switch_to_backend`) is refused: the command keeps its own backend and the daemon logs a warning, because the other runner cannot execute it |
| `max_concurrent_agents` | int | `10` | Global cap on parallel agents |
| `max_concurrent_agents_by_state` | map[string]int | `{}` | Per-state concurrency cap (state keys lowercased), e.g. `{"in progress": 3}` |
| `max_automation_queue_length` | int | `100` | Maximum durable automation dispatch entries waiting for capacity or dependency resolution. `0`/negative values fall back to the default; the queue is never unlimited |
| `max_turns` | int | `20` | Maximum turns per issue before aborting |
| `turn_timeout_ms` | int | `3600000` | Hard wall-clock limit for the entire agent session (ms). `0` disables; per-profile override, at least 3 h for a `model_server` profile on its own backend; at most `2592000000` (30 days) |
| `read_timeout_ms` | int | `30000` | Per-read timeout on subprocess stdout. Aborts if no bytes for this long; suspended while the run waits for a guardrail approval; per-profile override, at least 5 min for a `model_server` profile on its own backend; at most 30 days |
| `stall_timeout_ms` | int | `300000` | Orchestrator-level inactivity timeout; not counted while the run waits for a guardrail approval. `≤ 0` disables stall detection; per-profile override, at least 15 min for a `model_server` profile on its own backend; at most 30 days |
| `max_retry_backoff_ms` | int | `300000` | Exponential back-off cap between retries (10 s × 2^(n−1), capped here). `0`/negative values fall back to the default; use `max_retries` to control retry count |
| `max_retries` | int | `5` | Maximum retry attempts before moving to `failed_state`. `0` means unlimited. When the failed turn carried a vendor limit signal, the retry waits for the vendor's reset time or retry delay (at most 6 hours) instead of the normal back-off, if that is longer |
| `base_branch` | string | `""` (auto-detect) | Remote base branch for PR diff enrichment (e.g. `origin/main`). Auto-detected via `git symbolic-ref` when empty |
| `isolation` | string | `"none"` | Default process isolation for profiles that do not set `isolation`: `none` or `process` (OS sandbox; the run does not start when none works). Other values, and `process` with `agent.ssh_hosts`, fail config load. Read at load time. See [Process isolation](https://itervox.dev/guides/isolation/) |
| `pr_footer` | bool | `false` | Append a one-line "Shipped with Itervox" footer to each PR an agent run opens on its own branch (not PRs merely linked from the issue), once per PR (hidden `<!-- itervox:shipped -->` marker; added with `gh pr edit` after a successful worker run). README badge: `[![Shipped with Itervox](https://img.shields.io/badge/shipped%20with-Itervox-6f42c1)](https://github.com/vnovick/itervox)` |
| `inline_input` | bool | `false` | When an agent needs human input, its question is always posted as a comment on the tracker issue, and a comment on the issue resumes the agent — normally in the same session; after a daemon restart that had to rebuild the entry from tracker comments, a fresh session starts with the question and your reply as context. `false` (default): the dashboard also offers a reply box. `true`: the tracker is the only place to reply — the dashboard reply box is hidden and `POST /api/v1/issues/{id}/provide-input` returns `409 inline_input_enabled`. Automation replies (`itervox action provide-input`) are unaffected. A reply written before the agent's question has actually reached the tracker still counts: with the outbox enabled, any comment created after the question was queued resumes the agent. Runtime-editable from Settings → General. |
| `live_steering` | bool | `false` | Lets a message typed in the [Sessions panel](https://itervox.dev/guides/sessions/) reach a running local Claude Code turn mid-turn: the turn runs with `--input-format stream-json`, the prompt is the first message on its stdin and an operator message is written as a further user message; stdin closes when the turn's result arrives. Off — and always for Codex and SSH workers — a message waits for the current turn to end and is delivered as the prompt of the next turn, which resumes the same session. Keep it off when `command` is a wrapper script that reads its stdin to the end before starting Claude. Read at startup. |
| `resource_sampling` | bool | `true` | Samples each local run's processes every 2 seconds for CPU, memory, process count, disk I/O and network connections (Now panel, `/metrics`, desktop tray). Read at startup. |
| `activity_audit` | string | `sampled` | Per-run activity audit: `off`, `sampled` (every 2s; may miss short-lived activity) or `precise` (Linux eBPF; needs `CAP_BPF` + `CAP_PERFMON` or root and tracefs; falls back to `sampled` with the reason). Read at startup. |
| `rate_limit_error_patterns` | []string | `[]` | Custom case-insensitive substrings for detecting rate-limit errors, matched verbatim against the whole failure text (agent-reported failure and CLI stderr). How they combine with the built-in defaults is set by `rate_limit_error_patterns_mode`. Empty falls back to the built-in defaults: `rate_limit_exceeded`, `rate limit`, `http 429`, `status: 429`, `(429)`, `429 too many requests`, `insufficient_quota`, `quota exceeded for`, `usage quota`, `exceeded your current quota`, `too many requests`, `out of extra usage`, `reached the limit for your current claude`, `out of credits`, `resets at`, `you hit your spend cap`, `usage limit`, `session limit`, `weekly limit`, `spend limit`, `spend cap`, `credit balance is too low`, `credits required`, `temporarily limiting requests`, plus the clause rule "`you've hit your` followed by limit wording in the same clause" and a standalone `429` token. The standalone `429` counts only in the agent-reported failure, never in CLI stderr; a bare `quota` never counts. WORKFLOW.md only |
| `rate_limit_error_patterns_mode` | string | `"replace"` | How a non-empty `rate_limit_error_patterns` combines with the built-in defaults: `replace` (default, the earlier behaviour) uses only your list, so a custom list silently turns every default off; `extend` checks your list **and** the defaults. An empty list means the defaults in either mode. Any other value fails config load. WORKFLOW.md only (CORE-100) |
| `max_switches_per_issue_per_window` | int | `2` | Maximum times a `rate_limited` automation can switch an issue's profile/backend within `switch_window_hours`. `0` for unlimited. Also counts `backend_fallback` switches of implementer runs. Runtime-editable. The switch history, cooldowns and cap-comment dedupe survive a daemon restart (stored with the auto-switch overrides in the daemon's `auto_switched.json`) |
| `switch_window_hours` | int | `6` | Rolling window (hours) for the `max_switches_per_issue_per_window` cap. Runtime-editable |
| `switch_revert_hours` | int | `0` | TTL (hours) after which an auto-applied profile/backend switch is reverted on the next poll cycle, returning the issue to its original profile and backend. `0` disables the revert. Operator-set overrides survive. WORKFLOW.md only |
| `backend_fallback` | map | absent | Declarative reroute when a backend hits its usage limit, with reset-time switch-back and a minimum dwell. See [Backend health and fallback](#backend-health-and-fallback-agentbackend_fallback). Read at load time; not runtime-editable |
| `ssh_hosts` | []string | `[]` | SSH worker hosts (`host` or `host:port`). Empty = run locally. Runtime-editable. Each worker needs bash 3.2+ (with process substitution: `/dev/fd` or a writable `TMPDIR`) with `sh`, `cat`, `printf`, `wc` and `sleep` (any SSH server: OpenSSH or Dropbear), and a login profile that does not read stdin. The prompt reaches the agent CLI on its stdin, never as an argument (`claude ... -p`, `codex exec ... -`), so no prompt size is refused on Linux workers (`MAX_ARG_STRLEN`); Claude Code caps piped input at 10 MB. Cancelling a turn (or stopping the daemon) stops the remote agent: when the ssh channel closes, the worker-side wrapper sends `SIGTERM` to the process group it created for the agent, and `SIGKILL` 2 s later; nothing outside that group is signalled, and a profile's `TMOUT` does not affect it |
| `ssh_host_descriptions` | map[string]string | `{}` | Optional display labels for `ssh_hosts`, shown in the dashboard. Runtime-editable |
| `ssh_strict_host_checking` | string | `"accept-new"` | Default `StrictHostKeyChecking` mode for SSH worker connections. Valid: `accept-new` (TOFU — pin on first contact), `yes`, `no`, `ask`, `off`. Defaults to TOFU; rejects mismatched host keys on subsequent connections |
| `ssh_strict_host_by_host` | map[string]string | `{}` | Per-host override for `StrictHostKeyChecking`. Keys are host addresses, values use the same set as `ssh_strict_host_checking`. Useful for hardening production hosts (`yes`) or temporarily relaxing sandbox VMs (`no`) |
| `dispatch_strategy` | string | `"round-robin"` | Routing for SSH hosts. One of `round-robin`, `least-loaded`. Runtime-editable |
| `reviewer_profile` | string | `""` | Name of the profile used for AI code review. Required if `auto_review: true` |
| `reviewer_profiles` | []string | `[]` | Ordered list of reviewer profiles for multi-reviewer fan-out. When it has more than one entry, each reviewer runs **sequentially and independently** over the same issue and records a verdict; the combined result is decided by `review_quorum`. Empty falls back to `reviewer_profile`, so existing single-reviewer configs are unaffected. Sequential rather than concurrent because `State.Running` is keyed by issue — fan-out buys independence of judgement, not wall-clock |
| `review_quorum` | string | `"any_block"` | How multiple reviewer verdicts combine. One of `any_block` (default — a single blocking verdict blocks), `majority` (strictly more than half), or `unanimous` (every reviewer must block). The default is the strictest on purpose: adding a reviewer must never make it *easier* to ship. A reviewer that runs but records no parseable verdict counts as a **block**, so a crashing reviewer cannot shrink the quorum until the gate passes |
| `auto_review` | bool | `false` | When `true`, dispatches a reviewer worker after every successful worker completion |
| `reviewer_prompt` | string | Built-in default | **Deprecated** — prefer `reviewer_profile`. Liquid template used for reviewer runs; the built-in default is read-only (a verdict, never a commit or push). Every reviewer is read-only: Itervox does not push or commit for a reviewer run, flags a reviewer that changes the branch (its verdict counts as a block), gives reviewers the diff against the base plus the latest handoff, and posts each verdict (reasons and line comments) and the quorum result on the issue. Preset: `itervox init --preset cross-review` (site guide: Cross-review preset) |
| `profiles` | map | `{}` | Named agent profiles — see below. Runtime-editable |
| `available_models` | map | discovered at init | Backend → model-option list used by the dashboard model picker. Populated by `itervox init` from the Anthropic / OpenAI APIs when keys are set (fallback: hardcoded defaults). Refresh after a new model release via `itervox models refresh` (CLI) or the dashboard Settings → Models → **Refresh** button (HTTP `POST /api/v1/settings/models/refresh`). |
| `pause_dispatch_when_any_in_state` | []string | `[]` | When ANY tracked issue is in one of these case-insensitive state names, no new dispatch begins. Use case: pause Todo dispatch while any issue is "In Review" so PRs queue/merge before the next start. Empty disables the guard. Load-time only (no runtime setter) |
| `merge_strategy` | string | `"squash"` | Default merge strategy for the daemon-backed `merge_pr` agent action. One of `squash`, `rebase`, `merge`. Per-request `strategy` field on the action body overrides per-call |
| `merge_block_labels` | []string | `["needs-human","migration","auth","feature-flag","breaking"]` | Case-insensitive PR labels that cause the `merge_pr` action to refuse the merge with reason `blocked_label:<label>`. Empty list disables the guard |
| `allow_unchecked_merge` | bool | `false` | When `false` (default), the `merge_pr` action refuses to merge a PR on a repo with zero required checks configured (reason `unarmed_gate:...`) instead of merging with no CI coverage. Set `true` to merge anyway; the daemon still logs a loud warning |
| `merge_pr` | map | absent | Conditions `merge_pr` adds for stacked pull requests that merge into a stack root (#398); absent or empty, `merge_pr` behaves as before. `allowed_bases` ([]string globs, `*` stops at `/`): refuse a base that matches none (`base_not_allowed:<base>`), whatever the daemon's login may bypass. `blockers_first` (bool): refuse while a blocker of the issue has an open pull request, or has no merged one and is not in a terminal state (`blocker_open:<identifier> #<pr>`). `same_parent` (bool): refuse unless the base is the branch of the issue's parent or of another sub-issue of that parent (`base_outside_parent:<base>`; an issue with no parent is refused). `required_checks` ([]string): check names that must all pass on the pull request's head when its base has no required checks (`checks_pending`, `checks_failed`; a name with no result has not passed); empty keeps `unarmed_gate`. With `blockers_first` or `same_parent`, a pull request that is not the asking issue's is refused (`pr_not_issue:<head>`). A condition that cannot be read refuses (`blocker_unknown`, `parent_unknown`, `checks_unknown`). A malformed value fails the load. Read at startup. See [Stacked pull requests into a stack root](https://itervox.dev/guides/agent-profiles/#stacked-pull-requests-into-a-stack-root) |
| `transport_error_patterns` | []string | `["stream disconnected","connection reset","i/o timeout"]` | Substrings (case-insensitive) that classify an agent-runner error as a transient transport failure rather than a generic failure. Increments `state.TransportFailureCount` when matched |
| `provider_error_patterns` | string[] | `["api error: 500","api error: 502","api error: 503","api error: 504","api error: 529","overloaded_error","unexpected status 500","unexpected status 502","unexpected status 503","unexpected status 504"]` | Fault signatures (#390): case-insensitive substrings of a failed run's terminal error line (its last non-empty line, redacted) that class the failure **exogenous: provider**. Such a failure uses no retry (see [exogenous faults](https://itervox.dev/guides/backend-health/#failures-from-outside-the-run)). An empty list keeps the defaults. Read at load time |
| `network_error_patterns` | string[] | `["temporary failure in name resolution","could not resolve host","network is unreachable","connection reset by peer","tls handshake timeout"]` | The same for **exogenous: network**. A line matching `transport_error_patterns` is network too |
| `disk_error_patterns` | string[] | `["no space left on device","enospc","disk quota exceeded"]` | The same for **exogenous: disk** |
| `forge_error_patterns` | string[] | `["could not read from remote repository","the remote end hung up unexpectedly","the requested url returned error: 5","rpc failed; http 5"]` | The same for **exogenous: forge** (the git remote unreachable) |
| `sort.prefer_high_outdegree` | bool | `false` | **Deprecated** — aliased to `dependencies.ordering: critical_path`. When `true` and `dependencies.ordering` was not explicitly set in the front matter, the daemon logs a one-time `slog.Warn` and behaves as if `dependencies.ordering: critical_path` were set (critical_path is already the default, so the net runtime effect is unchanged — only the tiebreaking got more precise). If `dependencies.ordering` **was** explicitly set, that value wins and the flag is a no-op. Prefer setting `dependencies.ordering` directly; this field will be removed in a future release |
| `deps_analyzer_profile` | string | `""` | Profile name used by the dashboard's "Analyze dependencies" sidecar. Empty disables the analyzer button |
| `deps_analyzer_timeout_ms` | int | `600000` | Wall-clock limit for one analyzer job end to end, across all chunks. `≤ 0` falls back to the default (matches the dashboard's 10-minute poll deadline) |
| `deps_analyzer_chunk_size` | int | `75` | Maximum issues sent to the agent in one analyzer turn. Larger backlogs are split into sequential chunks; relations spanning two chunks are not examined (the accepted blind spot — logged at analysis time). Raise this if you need full-graph fidelity over a larger backlog and can tolerate a longer/costlier turn. `≤ 0` falls back to the default |
| `plan_split.labels` | string | `"dispatch"` | Which of the parent's labels each sub-issue of a [plan split](https://itervox.dev/guides/plan-and-review/#split-into-sub-issues) gets: `dispatch` (the ones the tracker filter's `labels_any` / `labels_all`, or the legacy `tracker.labels`, name), `all`, or `none`. Read at load time. |
| `plan_split.assignee` | string | `"parent"` | `parent`: each sub-issue gets the parent's assignee, so an assignee filter reads it. `none`: unassigned. Read at load time. |
| `plan_split.parent` | string | unset | `link`: each sub-issue is created as a sub-issue of the parent (Linear; GitHub sub-issues). `none`: not linked. Unset: `link` with `parent_after_split: hold`, `none` with `run`. Itervox reads a Linear issue's sub-issues as its blockers, so a linked Linear parent waits for them whatever `parent_after_split` says. Read at load time. |
| `plan_split.parent_after_split` | string | `"hold"` | `hold`: the parent stays where it is and each sub-issue is recorded as its blocker (Linear sub-issues or a `blocks` relation, the GitHub managed `Blocked by` line, local `blocked_by`), so it runs only once they are done. A write that fails is redone by the next **Continue split**; until it lands the split shows its error and Itervox holds the parent itself (`split_hold_pending`, across restarts). `run`: a parent in an active state moves to the first backlog state and nothing holds it (refused with no backlog state). An unknown value fails the load. Read at load time. |

### Backend health and fallback (`agent.backend_fallback`)

**Backend circuit breaker.** Itervox keeps one breaker per agent backend and
worker host (`claude`, `codex`, `claude@build-1`, ...): a limit seen on SSH
host A says nothing about local runs or host B, which may use other
credentials. A breaker opens when:

- a run stops on a usage limit (Claude `rate_limit_event` `rejected`, a
  result with API status 429/402, a Codex "You've hit your usage limit"):
  limited until the vendor's published reset, or for
  `default_cooldown_minutes` (15) when no reset is published; or
- Claude reports `api_retry` for `rate_limit`/`overloaded` three times within
  5 minutes on that backend and host: limited for 5 minutes (or the vendor's
  retry delay, when longer). Fewer retries only mark it `warning`.

A breaker never holds longer than its source can justify: a
`rate_limit_event` reset is capped at 5h15m for the `five_hour` window, 7 days
+ 1h for `seven_day*` windows and 24h for any other window; a reset read from
text (Codex, or a Claude result message) at 6h; an `api_retry` throttle at 1h;
an unknown reset uses `default_cooldown_minutes` (at most 1440). A further
reset is capped and logged, and a persisted value is capped again on load.
A zone-less text reset from an SSH worker (Codex prints the host's local time
with no zone) is treated as unknown, because the daemon cannot tell the
host's zone; the cooldown and one probe re-learn it. To close a breaker
early, use **Clear** on the dashboard chip or
`POST /api/v1/backend-health/clear` (see the API reference).

While a breaker is open, no issue is started on that backend and host.
Workers, retries, reviewers, automation runs and input-required resumes are
all checked. An issue that cannot run anywhere is held with the
`backend_limited` ineligible reason (shown as the issue's "why idle" reason),
never paused, and consumes no retry. Queued automations stay queued with
`backend_limited`. When the reset passes, the breaker half-opens: exactly
one issue is dispatched as a probe, and the others wait. A probe that
succeeds (or stops to ask a question) closes the breaker. A probe that hits
the limit again reopens it. Open breakers survive a restart
(`backend_health.json` in the daemon log directory, next to
`auto_switched.json`; runtime state, never commit it).

**Declarative fallback.** With `agent.backend_fallback`, a limited target is
rerouted instead of held:

```yaml
agent:
  backend_fallback:
    chain: [claude, codex]          # preference order
    profile_map:                    # counterpart profile per backend
      coder:    { codex: coder-codex }
      reviewer: { codex: reviewer-codex }
      default:  { codex: coder-codex }   # issues running agent.command
    on_unmapped: hold               # hold | backend_hint
    default_cooldown_minutes: 15    # when the vendor publishes no reset
    min_dwell_minutes: 30
    switch_back: at_reset           # at_reset | on_success | manual
```

| Field | Type | Default | Description |
|---|---|---|---|
| `enabled` | bool | `true` when the block is present | `false` keeps the block but turns rerouting off. Without the block there is no rerouting, but the breaker still holds issues on a limited backend. The whole block may also be a boolean: `backend_fallback: false` is off, `true` is on with the defaults. Any other shape (`"off"`, a number, a list, `enabled: "false"`) fails config loading |
| `chain` | []string | `[claude, codex]` | Backends tried in order when the target is limited. Known (`claude`, `codex`, `opencode`, `cursor`, `custom`), distinct backends only |
| `profile_map` | map | `{}` | `source_profile: {backend: target_profile}`. `default` is the key for issues that run `agent.command`. Every target must exist, be enabled and actually run that backend (its command's binary, else its `backend:` for a wrapper). The reverse direction is implied: a target profile maps back through its source row |
| `on_unmapped` | string | `hold` | For a profile with no mapping: `hold` (wait with `backend_limited`) or `backend_hint` (request the chain backend for the issue's own command; works only for wrapper commands — a `claude ...` command is never paired with codex) |
| `default_cooldown_minutes` | int | `15` | How long a breaker stays limited when the vendor published no reset time (1–1440). Also used by the breaker when the block is absent |
| `min_dwell_minutes` | int | `30` | Minimum time a switched issue stays on the fallback before it may switch back. It never blocks a further hop when the fallback itself becomes limited |
| `switch_back` | string | `at_reset` | `at_reset`: the override is cleared once the dwell has passed AND the original backend is no longer limited (its reset, or the cooldown, has passed); the next dispatch goes back through the breaker. `on_success`: cleared by the first successful run after the dwell. `manual`: never cleared automatically (pin a backend, or use `switch_revert_hours`) |

The block is read at load time: set it in `.itervox/settings.jsonc` (or,
deprecated since v0.3, in `WORKFLOW.md`'s front matter); a hand edit of
either file reloads the daemon, which applies it. It has no runtime setter,
and the Settings page shows it read-only outside its JSON view.

A switched implementer issue keeps its new profile and backend for later
runs (a sticky override, shown on the card as `codex (auto)` and in the
snapshot's `autoSwitches`). Before, a success cleared the override, so the
next dispatch went back to the still-limited backend. Each fallback switch
counts against `max_switches_per_issue_per_window`. With the cap spent, the
issue is held rather than rerouted. Reviewer and automation runs are
rerouted per run and leave the issue's profile alone.

**Precedence** (fallback vs pins vs `rate_limited` rules):

1. An operator's per-issue backend pin (dashboard issue detail, or
   `POST /api/v1/issues/{identifier}/backend`) wins. A pinned issue is never
   rerouted: when its pinned backend is limited it is held with
   `backend_limited`. A pin is refused up front (`409 backend_pin_refused`) when
   the issue's command runs the other backend.
2. `agent.backend_fallback`, for profiles it maps (or every profile with
   `on_unmapped: backend_hint`). When such a run hits a usage limit, the
   fallback alone handles it: the issue is rerouted at once (no retry
   consumed) or held, and `rate_limited` automations are **not** evaluated
   for that exit.
3. `rate_limited` automations, for everything else: unmapped profiles, pinned
   issues, and failures classified from text at retry exhaustion. They keep
   their own cap, cooldown and switch target. A switch target on a limited
   backend is queued with `backend_limited` rather than started.

When both are configured, use `profile_map` for the common Claude ⇄ Codex
pairs and keep `rate_limited` rules for custom mappings or helper runs.

### Agent profiles

Each entry under `profiles:` is a named role selectable per-issue from the
dashboard or the agent queue view. In schema `2`, profile text lives in
files under `.itervox/agents/<profile>/`; `WORKFLOW.md` points at those files.
A command may do setup first (`{ source ~/.nvm/nvm.sh; claude; }`,
`cd sub && codex`): the runner's flags go after the last word of its final
command, inside the group. A command where that place is ambiguous (a pipeline,
`&`, `||` before the agent, `if`/`for`/`while`, the agent CLI not last) is
refused at load — use a wrapper script that ends in `exec claude "$@"`. See
[Commands with setup steps](https://itervox.dev/guides/agent-profiles/#commands-with-setup-steps).

| Field | Description |
|---|---|
| `command` | CLI command for this profile (required) |
| `backend` | Explicit backend override (`claude`, `codex`, `opencode`, `cursor` or `custom`); inferred from `command` when absent |
| `soul_file` | Path to this profile's `SOUL.md`, relative to `WORKFLOW.md` when not absolute. Holds identity, purpose, boundaries, and collaboration style. |
| `instructions_file` | Path to this profile's `INSTRUCTIONS.md`, relative to `WORKFLOW.md` when not absolute. Holds workflow rules, checklists, and done criteria. |
| `enabled` | Optional boolean. Disabled profiles stay in config but are hidden from normal selection and dispatch. |
| `allowed_actions` | Optional list of daemon-backed actions: `comment`, `comment_pr`, `create_issue`, `move_state`, `provide_input`. |
| `create_issue_state` | Required when `allowed_actions` includes `create_issue`; the tracker state/column for follow-up issues. |
| `create_issue_labels` | Optional list, empty by default: the labels a `create_issue` call may put on the new issue (`itervox action create-issue --label …`). Any other label is refused with `agent_action_denied`; an empty list allows none. Use it to route follow-ups to another daemon whose `tracker.filter` selects the label. Kept as is when the profile is saved from the dashboard. |
| `isolation` | Optional: `process` runs this profile's agent in an OS sandbox (bubblewrap or Landlock on Linux, sandbox-exec on macOS) that lets it write only to its workspace, its git dirs, the temp dir and the CLI's state, and hides `~/.ssh`, `~/.aws`, the daemon's tokens and other workspaces; `none` turns it off; unset inherits `agent.isolation`. No working sandbox means the run does not start. Refused at load with `agent.ssh_hosts`. See the site's [Process isolation](https://itervox.dev/guides/isolation/) guide. |
| `model_server` | Optional base URL of a model server this profile's agent talks to (`http(s)://host:port[/path]` with the port written out, or a whole `$VAR` read at load; no port is assumed). Itervox exports `ANTHROPIC_BASE_URL` (claude) or `OPENAI_BASE_URL` (codex) ahead of the agent's command (compound commands included, locally and over SSH); refused for opencode, cursor and custom, for an unset variable, and when the command assigns the same variable to another URL. Without `pool`, the profile gets its server's pool (one per host and port; loopback hosts are one host), named by `model_server_name`, else `model-<profile>` after the server's first profile by name; no port in the name, not written back. See the site's [Local models](https://itervox.dev/guides/local-models/) guide. |
| `model_server_name` | Optional name (`[a-z0-9-]+`) of the quota pool of this profile's model server, shared by every profile on it; for `agent.backend_fallback` lanes (`claude/<name>`). Refused without a `model_server`, when two profiles on one server disagree, and when one name covers two servers (or a server and a hosted profile's `pool`). |
| `read_timeout_ms`, `turn_timeout_ms`, `stall_timeout_ms` | Optional per-profile timeouts (positive ms, at most 30 days). Unset on a profile with a `model_server`, while the run uses its own backend: at least `300000`, `10800000` and `900000`, never below the agent level and never enabling one the agent level turned off. |
| `isolation_extra_write` | Optional list of absolute (or `~/`) paths a sandboxed run may also write. |
| `isolation_extra_deny` | Optional list of absolute (or `~/`) paths a sandboxed run may not read or write. |
| `require_evidence` | Optional list of checks (e.g. `[test, lint, ci]`) a run must prove before the issue moves to `completion_state`: named checks as passing entries in `.itervox/evidence/<profile>.json` (`run.evidence_path`) stamped with the commit they ran on (later commits may only touch `.itervox/`, and no tracked file may have an uncommitted change), `ci` as all-passing PR checks. Without it the run ends input-required with a "Needs evidence" reason. Off by default; must be a list. See the site's [Done needs evidence](https://itervox.dev/configuration/#done-needs-evidence). |

`SOUL.md` is appended before `INSTRUCTIONS.md`, and both files support the same
Liquid bindings as the main workflow prompt. Automation `instructions` are
appended after the selected profile files. `agent.profiles.*.prompt` is legacy
input for `itervox init --update`; schema `2` rejects it at daemon startup.
The dashboard profile editor edits `SOUL.md` and `INSTRUCTIONS.md` separately
and writes those files before refreshing the snapshot.

### `agent.playbooks` (#218)

Task-type playbooks (`.itervox/playbooks/<name>.md`) inserted into a worker
run's prompt right after `INSTRUCTIONS.md`. Chosen per issue: the operator's
choice in the issue detail view, else the first label `labels` maps, else a
confident keyword match over the title and description, else none. A
playbook's frontmatter `require_evidence` joins the profile's. Read at load
time; the files are read again for every run. See the site's
[Playbooks guide](https://itervox.dev/guides/playbooks/).

| Field | Type | Default | Description |
|---|---|---|---|
| `enabled` | bool | `true` | Attach playbooks. |
| `dir` | string | `.itervox/playbooks` | Directory, relative to `WORKFLOW.md` when not absolute. |
| `classify` | bool | `true` | Keyword classifier when no label matches. |
| `labels` | map | `bug`/`bugfix`/`bug-fix`/`regression` → `bug-fix`, `feature`/`enhancement` → `feature`, `refactor`/`refactoring`/`tech-debt` → `refactor`, `perf`/`performance` → `perf`, `investigation`/`spike`/`research` → `investigation`, `docs`/`documentation` → `docs` | Label (case-insensitive) → playbook; a set map replaces the defaults. |

`allowed_actions` do not grant shell or tracker access by themselves. They only
allow the daemon to mint short-lived per-run bearer grants for the corresponding
`/api/v1/agent-actions/*` routes.

```yaml
agent:
  reviewer_profile: code-reviewer
  auto_review: true
  profiles:
    fast:
      command: claude --model claude-haiku-4-5
      soul_file: .itervox/agents/fast/SOUL.md
      instructions_file: .itervox/agents/fast/INSTRUCTIONS.md
    thorough:
      command: claude --model claude-opus-4-6
      soul_file: .itervox/agents/thorough/SOUL.md
      instructions_file: .itervox/agents/thorough/INSTRUCTIONS.md
    code-reviewer:
      command: claude --model claude-opus-4-6
      soul_file: .itervox/agents/code-reviewer/SOUL.md
      instructions_file: .itervox/agents/code-reviewer/INSTRUCTIONS.md
      allowed_actions: [comment, move_state]
    codex-research:
      command: run-codex-wrapper --json
      backend: codex
      soul_file: .itervox/agents/codex-research/SOUL.md
      instructions_file: .itervox/agents/codex-research/INSTRUCTIONS.md
    input-responder:
      command: claude --model claude-sonnet-4-6
      soul_file: .itervox/agents/input-responder/SOUL.md
      instructions_file: .itervox/agents/input-responder/INSTRUCTIONS.md
      enabled: true
      allowed_actions: [comment, provide_input]
    qa:
      command: claude --model claude-sonnet-4-6
      soul_file: .itervox/agents/qa/SOUL.md
      instructions_file: .itervox/agents/qa/INSTRUCTIONS.md
      allowed_actions: [comment, create_issue, move_state]
      create_issue_state: Todo
```

---

## `automations`

Automations dispatch a selected profile when a trigger fires, then add a small
instruction overlay on top of that profile.

Supported triggers:

- `cron`
- `input_required`
- `tracker_comment_added`
- `issue_entered_state`
- `issue_moved_to_backlog`
- `run_failed`
- `pr_opened` — fires when a worker's PR is detected (gap B)
- `pr_merged` — fires when a PR opened by an itervox-managed branch transitions to MERGED, either via the daemon-side `merge_pr` action or an externally-observed merge. Trigger context carries `pr_url`, `pr_number`, `merged_sha`, `base_ref`, `merged_at` (P1); in a prompt they bind as `trigger.pr_url`, `trigger.pr_base_branch` and `trigger.pr_branch` (the PR's head branch), which the `merge_pr` action fills from its `gh pr view` (CORE-108).
- `rate_limited` — fires when a worker run hits a vendor usage limit. When the agent reports a structured limit (Claude's `rate_limit_event` with status `rejected` or a result with API status 429/402; a Codex "You've hit your usage limit" error), it fires on the **first** failure, without consuming a retry, also with `max_retries: 0`. Otherwise it fires when the run exhausts its retries and Itervox classifies the terminal failure text as rate-limit-driven. The per-issue switch cap limits or suppresses profile/backend switching; it is not the trigger condition. When no rule dispatches a fallback (cap reached, cooldown, no match), the issue is retried after the vendor's reset time (at most 6 hours).
- `blockers_resolved` — fires when dependency audit observes a previously blocked issue becoming unblocked.
- `pr_check_completed`, `pr_synchronized`, `pr_review_submitted`, `pr_mergeable_changed` (#173) — fire on GitHub activity on a PR an Itervox run recorded (the run's exit carried the PR URL its worker detected): a check run or commit status completing on the head SHA, a new push, a submitted review, `mergeable_state` moving (by default into or out of `dirty`). Unmanaged PRs never dispatch, and activity before the recording run started is ignored. Dedup per `(PR, head SHA, check, conclusion)`, `(PR, head SHA)`, review ID and `(PR, head SHA, mergeable transition)`, persisted with the managed PRs in `pr_events.json` (daemon log directory). Bindings: `trigger.pr_url`, `trigger.pr_number`, `trigger.pr_branch`, `trigger.head_sha`, `trigger.check_name`, `trigger.check_conclusion`, `trigger.mergeable_state`, `trigger.previous_mergeable_state`, `trigger.review_author`, `trigger.review_state`, `trigger.review_id`, `trigger.event_source`. Sources: see `pr_events` below.

Tracker event triggers (`tracker_comment_added`, `issue_entered_state`, and
`issue_moved_to_backlog`) are derived from the 15-second automation poll loop, not
webhooks. `tracker_comment_added` compares only the latest observed comment; if
multiple comments arrive between polls, the trigger sees the latest one.

When an automation trigger cannot start immediately for a retryable runtime
reason such as `no_slots`, `per_state_limit`, `already_running`,
`input_required`, `pending_input_resume`, or `blocked_by`, Itervox records a
durable automation queue entry instead of dropping the attempt. The queue is
capped by `agent.max_automation_queue_length`. Saturation pauses
recurring/cron/polled producer intake; one-shot and internal dispatch attempts
are rejected and counted for audit rather than paused. Existing queued entries
continue draining until the queue falls below the low-water mark.

| Field | Type | Description |
|---|---|---|
| `id` | string | Stable automation identifier |
| `enabled` | bool | Whether the automation is active |
| `profile` | string | Name of the agent profile to dispatch |
| `instructions` | string | Markdown/Liquid instruction overlay appended after the selected profile files |
| `trigger.type` | string | Trigger type |
| `trigger.cron` | string | Five-field cron expression for `cron` triggers |
| `trigger.timezone` | string | Optional IANA timezone name (`UTC`, `America/New_York`, …) for `cron` triggers. Blank = daemon timezone. Ignored by non-cron triggers. The Settings UI offers a typeahead dropdown |
| `trigger.state` | string | Required for `issue_entered_state`; the state that must be entered |
| `filter.match_mode` | string | How populated filters combine: `all` or `any` |
| `filter.states` | []string | Issue-state filter. For cron automations, leave empty to use backlog and active states |
| `filter.states_any` | []string | Alias for `filter.states`; recommended for `blockers_resolved` examples to make the source-state policy explicit |
| `filter.labels_any` | []string | Match issues with at least one listed label |
| `filter.groups` | list | The tracker-filter group syntax (#198): matches when any group matches (conditions ANDed inside a group); one more check combined by `match_mode`. `filter:` may also be the list of groups itself. `assignee: me` is not resolved in automations (use an id or login); `states` is plain membership |
| `filter.identifier_regex` | string | Regex matched against issue identifiers like `ENG-42` |
| `filter.limit` | int | Maximum issues to queue from one cron tick or event poll batch; on `cron` rules the selection rotates between ticks from a persisted per-rule cursor |
| `filter.input_context_regex` | string | Only for `input_required`; matched against the blocked-agent question text |
| `filter.max_age_minutes` | int | Only for `input_required`; skips blocked entries older than this many minutes. `0`/absent means no age limit |
| `filter.check_names` | string[] | Only for `pr_check_completed`: check run names or commit status contexts (case-insensitive). Empty = every check. |
| `filter.conclusions` | string[] | Only for `pr_check_completed`: `success`, `failure`, `neutral`, `cancelled`, `skipped`, `timed_out`, `action_required`, `stale`, `error`. Empty = every conclusion. |
| `filter.run_on_base_failure` | bool | Only for `pr_check_completed` (#390). Off (default): a failing check that also fails on the head of the PR's base branch, or that ended `cancelled`, `startup_failure` or `stale`, starts no run, and the feed records why (`pr_check_skipped`). On: the rule runs anyway and its prompt sees `trigger.base_also_failing`. |
| `filter.review_authors` | string[] | Only for `pr_review_submitted`: GitHub logins (case-insensitive), e.g. `greptile-apps[bot]`. |
| `filter.review_states` | string[] | Only for `pr_review_submitted`: `approved`, `changes_requested`, `commented`, `dismissed`. |
| `filter.mergeable_states` | string[] | Only for `pr_mergeable_changed`: fire on a move into these states. Empty = into or out of `dirty` (a conflict). |
| `filter.body_contains` | []string | Only for `tracker_comment_added`. Case-insensitive substring list (OR-of-list). A comment body that contains none of the listed substrings short-circuits the dispatch before any agent runs. Empty = match all (P0-B) |
| `filter.body_regex` | string | Only for `tracker_comment_added`. Regex pattern applied to the comment body. AND-combines with `body_contains` when both are set (P0-B) |
| `policy.auto_resume` | bool | For `input_required`, allows the helper to resume the blocked run via `provide_input`. For `rate_limited`, accepted as a compatibility alias for `policy.auto_switch` |
| `policy.auto_switch` | bool | Required for `rate_limited` automatic profile/backend switching; allows immediate switching without a human approval step |
| `policy.switch_to_profile` | string | Required for `rate_limited`; profile to use for the switched run. The issue is reassigned to it (over an earlier operator pin) until the switch is reverted |
| `policy.switch_to_backend` | string | Optional `claude`/`codex` backend override for `rate_limited` switched runs |
| `policy.cooldown_minutes` | int | Optional cooldown for `rate_limited` rules on the same issue/profile tuple. Default is 30 when unset |
| `policy.move_to_state` | string | Optional for `blockers_resolved`; allows the helper profile to move matching unblocked issues to this state when the profile includes `move_state` |

When `switch_to_backend` is set, the target profile command must be compatible
with that backend. Prefer a dedicated Codex profile such as `command: codex` /
`backend: codex`, or a backend-aware wrapper command.


### `pr_events`

How the PR-event triggers (`pr_check_completed`, `pr_synchronized`, `pr_review_submitted`, `pr_mergeable_changed`) learn about GitHub activity on managed PRs. Read at load time.

| Field | Type | Default | Description |
|---|---|---|---|
| `pr_events.webhook_secret` | string | empty | When set (`$VAR` resolves from the environment; at least 16 characters), serves `POST /api/v1/webhooks/pr-events` for signed GitHub `check_run`, `status`, `pull_request` and `pull_request_review` deliveries. The poll then only reads each managed PR (head SHA and `mergeable_state`). Empty: the poll on `polling.automation_interval_ms` also reads check runs, statuses and reviews. |

```yaml
pr_events:
  webhook_secret: $ITERVOX_PR_WEBHOOK_SECRET
```

The poll needs a GitHub token that can read the PR's repository: `tracker.api_key` when the tracker is GitHub, else `GH_TOKEN` / `GITHUB_TOKEN` (`GH_ENTERPRISE_TOKEN` / `GITHUB_ENTERPRISE_TOKEN` for an Enterprise host), else the `gh` CLI login. A Linear-tracked project with PRs on GitHub works after `gh auth login`, or with `GITHUB_TOKEN` in `.itervox/.env`. Managed PRs and the PR-event dedup ledger persist in `pr_events.json` in the daemon log directory, next to `automation_queue.json`.

### Dependency readiness and blockers

Itervox exposes tracker blockers to the prompt and dashboard, and normal issue
dispatch skips `Todo` issues whose blockers are still non-terminal. That is the
deterministic blocker behavior shipped in v0.2.0.

Automation rules can opt into a deterministic `blockers_resolved` trigger. Core
dependency audit detects when a previously blocked issue has no unresolved
blockers left; tracker mutation still happens only through an enabled automation
whose selected profile is allowed to use `move_state`. Issues outside
`active_states` (Backlog) are found by an off-loop scan of the rule's
`filter.states` — or of `tracker.backlog_states` when the rule names none or uses
`match_mode: any` — once per `agent.dependency_audit_refresh_interval_ms`.

```yaml
automations:
  - id: qa-ready
    enabled: true
    trigger:
      type: issue_entered_state
      state: "Ready for QA"
    profile: qa
    instructions: |
      Run the QA routine for this issue.
      Comment the results.
      If any required check fails, move the issue to Todo.

  - id: pm-backlog-review
    enabled: true
    trigger:
      type: cron
      cron: "0 9 * * 1-5"
      timezone: "Asia/Jerusalem"
    profile: pm
    instructions: |
      Review backlog issues for missing clarity and acceptance criteria.
      Leave one concise comment summarising what is unclear.
    filter:
      states: ["Backlog"]
      limit: 20

  - id: unblock-backlog-to-todo
    enabled: true
    trigger:
      type: blockers_resolved
    profile: pm
    instructions: |
      All tracked blockers for this backlog issue are terminal.
      Move only backlog/Backlog issues to Todo.
      Do not move review, in-review, PR-open, or merged issues.
    filter:
      states_any: ["backlog", "Backlog"]
    policy:
      move_to_state: "Todo"
```

For more detailed guides, including trigger semantics, queue behavior,
dependency audit, and dashboard surfaces, see:

- `docs/automation-queue.md`
- `docs/dependency-management.md`
- `docs/dashboard-deps.md`
- `docs/status-history.md`
- `site/src/content/docs/guides/automations.mdx`

### `pr_lanes` (#389)

A PR lane groups the automations that work on the same pull request: one run
per pull request at a time, the events that arrive close together (or during a
run) coalesced into one run, and rounds counted per kind and capped. A list
section of the settings files (a file sets the whole list); read at load time,
not changeable at runtime.

```jsonc
"pr_lanes": [{
  "id": "pr-fix",
  "automations": ["check-done", "review-changes", "conflict", "sweep"],
  "coalesce_window_seconds": 60,
  "max_rounds": { "default": 2, "per_kind": { "greptile": 2, "ci": 2 } }
}]
```

| Field | Type | Default | Description |
|---|---|---|---|
| `id` | string | required | The lane's name, unique. |
| `automations` | string[] | required | The ids of the rules in the lane: each defined in `automations` with a `pr_check_completed`, `pr_synchronized`, `pr_review_submitted`, `pr_mergeable_changed`, `cron` or `tracker_comment_added` trigger, each in one lane at most. |
| `concurrency` | string | `per_pr` | The only value: one run per pull request across the lane. |
| `coalesce` | bool | `true` | One run for the events within the window or during the lane's run. `false`: one run per event, one at a time. |
| `coalesce_window_seconds` | int | `60` | Wait after the first pending event (0 to 86400). `0` starts a lone event at once. Checked on each poll, so a run can start up to one `polling.interval_ms` later. |
| `once_per_head` | bool | `true` | A run that no PR event asks for is skipped on a head the lane already ran on, unless a PR event arrived after that run started. |
| `max_rounds` | object or int | unlimited | `{"default": n, "per_kind": {"<kind>": n}}` (a number sets `default`); `0` is unlimited. |
| `on_cap` | string | `needs_person` | The only value: a capped kind raises one needs-person item per (issue, PR, kind, head) and starts no run. |

Kinds: a check's name in lower case (`pr_check_completed`), `review`,
`conflict`, `push`, else the trigger type. A round is a lane run whose
worker read another PR head when the run ended than before its first turn,
whatever the run's outcome, counted once per kind among its events. Every
head an Itervox run's exit reports (the head it left and the commits it made,
also when it failed or stalled) is Itervox's own. A new head that no Itervox
run left, seen while no run of the issue is live, is a person's push: it
resets the counts. Needs-person items also come from a run's output (the
needs-person marker, see "Needs-person marker" below). The lane's run gets `trigger.events`,
`trigger.round`, `trigger.rounds_by_kind` and `trigger.previous_runs_on_head`.
State persists in `pr_lanes.json` and `needs_person.json` (daemon log
directory). An undefined rule, a rule in two lanes, or a rule with another
trigger, fails the load. See
`site/src/content/docs/guides/automations.mdx` ("PR lanes").

### Migrating from `schedules:` (deprecated)

The legacy `schedules:` block is still parsed and silently upgraded to
equivalent `cron` automations at startup — **but this fallback is deprecated
and will be removed in a future release**. Itervox logs a `slog.Warn` at
startup when a `schedules:` block is seen, with the count of upgraded entries.

To migrate: rewrite each `schedules:` entry as an `automations:` entry with
`trigger.type: cron` plus the same cron expression, timezone, profile, and
state filter. The legacy format has no `instructions:` block, so migrated
entries start with an empty prompt overlay and can optionally add instructions
at migration time.

---

## `dependencies`

Settings for the unified dependency graph — how LLM-inferred (non-tracker) blocker
edges factor into automation dispatch gating. See the deps-analyzer agent pass
(`agent.deps_analyzer_profile`) for how inferred edges are produced.

| Field | Type | Default | Description |
|---|---|---|---|
| `inferred_gating` | bool | `true` | Soft-gate kill-switch: when `true`, inferred (non-tracker) dependency edges can hold automation dispatch for their target issue, same as tracker-declared blockers. Set `false` to make inferred edges display-only |
| `confidence_threshold` | float | `0.7` | Minimum analyzer confidence score (`0.0`-`1.0`) an inferred edge must meet to gate dispatch; edges below the threshold are surfaced on the dashboard but never gate. Out-of-range values fall back to the default |
| `staleness_hours` | int | `168` | How long an inferred edge is trusted before it is considered stale and stops gating; non-positive values fall back to the default |
| `ordering` | string | `"critical_path"` | Dispatch ordering strategy for eligible issues. One of `critical_path` (default), `critical_path_strict`, or `simple`. See [Ordering modes](#ordering-modes) below. An unrecognized value falls back to the default with a `slog.Warn` |
| `escalate_blocked_after_hours` | int | `48` | How long an issue may sit blocked before it becomes eligible for the `blockers_resolved`/attention automation surface (`state.DependencyAttention`, kind `stale_blocker`). **`0` is a meaningful, explicit value that disables the escalation** — it is not treated as "absent"; only a negative value falls back to the default (with a `slog.Warn`) |
| `analysis_mode` | string | `"auto"` | How the LLM dependency analyzer is triggered. `auto`: on the scheduler's debounce/min-interval rules. `manual`: only via the Deps tab's Analyze button or `POST /api/v1/deps/analyze`. The blocker audit is unaffected. Runtime-editable from Settings → Dependencies. `auto_analyze` (bool) is a deprecated alias: `false` = `manual`. Changing the mode from the dashboard leaves the old `auto_analyze` line in `WORKFLOW.md`; delete it by hand to stop the "both set" warning on every reload |
| `stacked_prs` | bool | `false` | Branch an issue's worktree from its blocker's branch instead of `workspace.base_branch`, when the issue has exactly one live blocker that carries an identifier. Best-effort: several live blockers give no unambiguous base, and a blocker branch missing locally falls back to `base_branch` rather than failing the dispatch (except for the in-review admission below, which waits instead). The blocker's branch is the tracker's branch name when it has one (Linear), else `itervox/<identifier>`; on GitHub a blocker with the `completion_state` label counts as in review. A stacked run's pull request is pointed at the blocker's branch (`run.pr_base_branch` in the prompt, then `gh pr edit --base` after the run), and back to `base_branch` once the dependent is restacked there. An issue whose only unresolved blocker is in `tracker.completion_state` (in review) is dispatched without waiting for the merge, stacked on that blocker's branch; if that branch is not available locally, no agent runs and the issue waits for the blocker. See the site's [Stacked worktrees](https://itervox.dev/configuration/#stacked-worktrees) section. To have a merge profile merge each layer into a stack root's branch, in order and nowhere else, set `agent.merge_pr` (above) |
| `auto_analyze_min_interval_minutes` | int | `60` | Minimum gap between consecutive scheduled analysis passes. Parsed via `positiveIntField`; non-positive values fall back to the default — there is no meaningful zero here (the analyzer must not run every tick) |
| `auto_analyze_debounce_minutes` | int | `5` | Delay after a dispatch-affecting change before a scheduled analysis pass starts, so analysis waits for state to settle instead of racing an in-flight dispatch. Parsed via `positiveIntField`; non-positive values fall back to the default |

```yaml
dependencies:
  inferred_gating: true
  confidence_threshold: 0.7
  staleness_hours: 168
  ordering: critical_path
  escalate_blocked_after_hours: 48
  analysis_mode: auto
  auto_analyze_min_interval_minutes: 60
  auto_analyze_debounce_minutes: 5
```

### Ordering modes

All three modes share the same final tiebreakers (`created_at` ascending with
nil last, then identifier ascending). They differ only in what they consider
before reaching them:

| Mode | Comparison order | Use when |
|---|---|---|
| `critical_path` (default) | priority band → fan-out → chain length | You want operator-set priority to stay authoritative. |
| `critical_path_strict` | fan-out → chain length → priority band | You want throughput across the dependency graph to outrank the priority field. |
| `simple` | priority band only (no graph awareness) | You want the legacy pre-graph behavior. |

"Fan-out" is `TransitiveDependents`: how many issues are transitively unblocked
by finishing this one. "Chain length" is `LongestChain`, the longest downstream
path in edges. Both are computed per tick over the SCC condensation of the
dependency graph, so a cycle collapses to one node and cannot skew the counts.

The distinction that matters between the two critical-path modes is that
**`critical_path` only applies graph leverage as a tiebreaker within a single
priority band.** If your issues carry consistently distinct priorities, the
graph metrics never get consulted and the mode behaves like `simple`. Choose
`critical_path_strict` if you want a blocker that gates a dozen issues to
dispatch ahead of an unrelated urgent leaf.

The tradeoff is real and runs the other way too: `critical_path_strict`
deliberately overrides an explicit operator signal. An issue marked urgent for
a reason outside the graph — a customer escalation, a deadline — will wait
behind a high-fan-out lower-priority blocker. Prefer the default unless you are
specifically optimizing fleet throughput.

Both graph-aware modes degrade to exactly `simple`'s ordering when the issue
set has no dependency edges, so enabling either on a project without blockers
changes nothing.

---

## `workspace`

| Field | Type | Default | Description |
|---|---|---|---|
| `root` | string | `~/.itervox/workspaces/<project>` | Where per-issue workspaces are created. Namespaced per project by default because a workspace directory is keyed by issue identifier alone, and identifiers are only unique within one tracker project (every GitHub repo has a `#1`). Set explicitly to opt out |
| `auto_clear` | bool | `false` | Delete the workspace directory **only when the issue reaches a terminal tracker state** — `completion_state` after success, or `failed_state` after retries are exhausted. The workspace persists across retries, input-required pauses, stalls, and pipeline mid-states so chained profiles can share `.itervox/handoff/` files on the same branch. Logs live in a separate dir and are preserved. Runtime-editable. **Compatible with `agent.auto_review`** — the clear is deferred until after the reviewer also completes. **Breaking change in v0.2.0**: previous semantics cleared after every successful run |
| `worktree` | bool | `false` | Enable git-worktree mode: per-issue worktrees inside `root` instead of plain directories. Requires a git repo at `root`. Each issue's folder (`<root>/<name>`, `<root>/worktrees/<name>`) is named so that path tools work: an identifier made of letters, digits, `.`, `_` and `-` is its own name (`ENG-12`), a GitHub issue is `_12` for `#12`, and any other identifier (spaces, `#`, `?`, `%`, `/`, a leading `_`) gets `__`, the name with those characters as `_`, `.` and their hex codes (`owner/repo#12` → `__owner_repo_12.2F23`), so two issues never share a folder. A worktree an earlier version made under the identifier itself (`worktrees/#12`) is still used, never moved; only a new one gets the new name; a plain directory under its old name is still used when no other identifier's folder has that name |
| `clone_url` | string | `""` | Remote URL used to initialise the bare clone when `worktree: true` and `root` is empty. It is also the only remote the [signed checks' base rerun](https://itervox.dev/guides/signed-checks/) reads its base from (#390): without it there is no base rerun |
| `base_branch` | string | `"main"` | Branch worktrees are created from |
| `copy_files` | []string | `[]` | Paths or `filepath.Match` globs, relative to the repository root that holds `WORKFLOW.md`, copied from that checkout into each new worktree after it is created and before `hooks.after_create`, and refreshed on each later run unless the worktree's copy is newer. Only files git ignores (`git check-ignore`, in the checkout and in the worktree) are copied; a tracked or unignored match is skipped with a warning. Directories are copied recursively, symlinks are never followed, file modes and times are kept. An absolute entry or one with `..` fails the load. Values of a copied dotenv file (`.env`, `.env.*`, `*.env`) are registered with the log redactor. **The agent can read these files.** Worktree mode only. See [Workspace setup](#workspace-setup-copy_files-and-itervox_port) |
| `copy_files_max_bytes` | int | `10485760` | Most bytes `copy_files` copies into one worktree per run (10 MB); the rest is skipped and the cap hit is logged |
| `disk_warn_free_gb` | int | `5` | Warn on the dashboard and in the desktop tray while the volume holding `root` has less than this many GB free; `0` turns the warning off. Read at startup |
| `disk_pause_free_gb` | int | `0` | Pause all dispatch while the volume holding `root` has less than this many GB free; it resumes once free space is back above it plus 0.5 GB. `0` never pauses. Read at startup |
| `port_range` | string | `"41000-41999"` | `LOW-HIGH` range (1024–65535) each issue's workspace gets a TCP port from, as `ITERVOX_PORT` for the agent and every hook and `{{ run.port }}` in prompts. Stable while the workspace exists, released when it is removed, persisted across restarts |

### Workspace setup: `copy_files` and `ITERVOX_PORT`

Each issue runs in its own worktree, which starts with only what git tracks.
`workspace.copy_files` brings in the files a project needs but does not commit
(`.env`, `.env.local`, a local config), and `ITERVOX_PORT` gives each
workspace its own TCP port so parallel dev servers do not collide.

```yaml
workspace:
  worktree: true
  copy_files: [".env", ".env.local", "config/local"]
  port_range: "41000-41999"
```

- **Source.** Paths are relative to the git top level of the directory that
  holds `WORKFLOW.md` (the main checkout), and are read from there.
- **Only ignored files.** Every file is checked with `git check-ignore` in the
  main checkout and in the new worktree; a tracked or unignored match is
  skipped and the issue log says why, so a copied file cannot be committed
  from the worktree. `.git` is never copied.
- **When.** After the worktree is created and before `hooks.after_create`, and
  again at the start of each later run: a file is copied when the worktree has
  none or the main checkout's copy is newer, so an edit made in the worktree
  is kept.
- **Limits.** Directories are copied recursively up to `copy_files_max_bytes`
  per run (a cap hit is logged); symlinks — a match, a directory on the way to
  it, or an entry inside a copied directory — are skipped, never followed.
- **Secrets.** The values in a copied dotenv file (`.env`, `.env.<name>`,
  `<name>.env`) are masked as `***` in the daemon log and in the text Itervox
  redacts (the run context, recent failures). As for every registered
  secret, values shorter than 8 characters are not masked, and ordinary
  values such as `localhost:5432` are masked too. The agent itself can read
  every copied file: copy only what you would hand the agent.
- **SSH workers.** Nothing is transferred to a worker host: the copy is made
  on the daemon's machine, and an SSH worker runs in the same workspace path,
  which must be shared with the host (as for every SSH run). Without a shared
  workspace the files are not on the worker.
- **`itervox init`** writes `copy_files: [".env", ".env.local"]` for those of
  the two that exist and are gitignored. Projects without the key copy
  nothing.

`ITERVOX_PORT` is the lowest port of `port_range` that no other workspace of
this project holds and that can be bound on `127.0.0.1` when the workspace
is first used. It is set for the agent (local runs through the environment,
SSH runs as an assignment in front of the agent command) and for
`after_create`, `before_run`, `after_run` and `before_remove`; prompts get it
as `{{ run.port }}` and the dashboard's Now panel shows it. The port stays
with the issue while its workspace exists — across runs, reviewers and
restarts — and is released when the workspace is removed. It is recorded in
`.itervox-ports.json` under `workspace.root` (under `<root>/worktrees` in
worktree mode). The free-port check runs on the daemon's machine; on an SSH
worker the port is only guaranteed not to be shared with another of this
daemon's workspaces. Give each project its own `port_range` when several
daemons run on one machine. A range with no free port leaves the run without
`ITERVOX_PORT` (logged) rather than failing it.

**Open pull requests and shared branches.** A worker continues an open pull
request linked from the issue (in its description or comments) only when the
PR is the issue's own: its head branch is the issue's branch or names the
identifier (`vlad/eng-12-fix` for `ENG-12`), or its title or body names the
identifier on word boundaries (`Fixes ENG-12`, `Closes #12`) or links the
tracker issue. A PR that is only linked — a blocker's, a related one — is
ignored. Git checks a branch out in one worktree at a time: when the branch an
issue needs is already checked out in another worktree (another issue's, or the
repository's own checkout), the issue is not retried. It is held with the
`branch_in_use` ineligible reason (the dashboard shows "Branch checked out
elsewhere") and released on the first tick after that worktree is removed or
switches branches. The hold is runtime state; after a restart the first
dispatch finds the branch taken again and holds the issue without spending a
retry. Itervox does not create a second branch from the PR branch instead: the
agent's pushes would not reach the PR. Fetches into the shared clone are
serialized, so parallel dispatches no longer fail with `cannot lock ref`.

**The shared bare clone (`clone_url`).** With `worktree: true` and a
`clone_url`, Itervox keeps one bare clone at `<root>/.bare` and adds each
issue's worktree under `<root>/worktrees/<name>` (`_12` for GitHub's `#12`; see `worktree` above). The clone fetches
origin's branches into `refs/remotes/origin/*`
(`+refs/heads/*:refs/remotes/origin/*`) before every new worktree; a fetch
never writes a local branch, so an agent's unpushed commits are never
overwritten and a branch checked out in a worktree cannot make the fetch fail.
A new worktree's branch starts from `origin/<base_branch>` (or from its
blocker's branch when stacked PRs apply) and is created with `--no-track`: its
only upstream is its own name on origin, set when origin already has it, so
`git push` and `gh pr view` never act on another issue's branch. A branch only
origin has (an open PR's branch) is created from `origin/<branch>`; an existing
local copy is fast-forwarded to it, never rewound, and never while another
worktree has it checked out. The clone's local `<base_branch>` is
fast-forwarded after each fetch the same way. A failing fetch is recorded once
in recent failures (`workspace_fetch`) until a fetch succeeds, and
`itervox doctor` prints the clone's last successful fetch: a failing fetch is
an `ERROR` (exit 1), a fetch older than 24 hours or a clone still on the
pre-#195 refspec `+refs/heads/*:refs/heads/*` a `WARNING`. Such a clone is
migrated automatically the first time it is used: the refspec is rewritten,
one fetch populates `refs/remotes/origin/*`, and branch upstreams that point
at a different branch are repointed at the branch's own name on origin (or
unset when origin lacks it). Nothing is deleted. The last fetch outcome is
kept in `<root>/.bare/itervox-fetch-status.json`.

### Agent handoff (`.itervox/handoff/`)

Each worker run can leave a Markdown deliverable at `.itervox/handoff/<ISO8601-timestamp>_<profile-name>.md` on the issue's worktree branch. Before dispatching the next worker for the same issue, the orchestrator reads every `.md` file in that directory in chronological order (the ISO8601 filename prefix sorts lexicographically), applies a byte budget (`agent.handoff_budget_bytes`, default 30 KB — the first handoff and the newest are kept, the ones between dropped from the oldest, with a `[N handoffs after the first truncated]` marker), and inlines the result into the agent's prompt as a `## Prior Agent Handoffs` block. A `## Run Context` block follows with two values the agent uses to write its own deliverable:

- `run.timestamp` — the ISO8601 dispatch timestamp (filename-safe form)
- `run.handoff_path` — the canonical destination for this run's handoff file

Both are also Liquid bindings (`{{ run.timestamp }}`, `{{ run.handoff_path }}`) in the WORKFLOW.md body, profile `SOUL.md` / `INSTRUCTIONS.md` and automation `instructions`.

**Backend switch notice (CORE-101).** When Itervox moved the issue off another backend — a `rate_limited` automation's switch, or an `agent.backend_fallback` reroute — the run gets a `## Backend Switch Notice` block right after the Run Context and before any profile block (so an `instructions_file` cannot drop it). It names the previous backend and profile, the reason, the backend and profile of this run, and the previous backend's published limit reset, and tells the agent that the previous session is not resumed. The same values are Liquid bindings, empty strings on an ordinary run:

- `run.previous_backend`, `run.previous_profile` — what the issue ran on before the switch
- `run.switch_reason` — e.g. `rate_limited automation "switch-to-codex"` or `backend_fallback: claude limited until …`
- `run.limit_resets_at` — the previous backend's vendor-published reset (RFC 3339, UTC), empty when unknown

`run.pr_base_branch` is the branch a pull request from this run should target: the blocker's branch when the worktree is stacked on it (`dependencies.stacked_prs`), otherwise `workspace.base_branch`. A stacked run also gets a `## Stacked Branch` block after the Run Context.

`run.port` is the workspace's TCP port, the same value as `ITERVOX_PORT` (see [Workspace setup](#workspace-setup-copy_files-and-itervox_port)); an empty string when the workspace has none.

When a worker exits with `TerminalFailed` or `TerminalStalled`, the orchestrator renames the most recent matching `<timestamp>_<profile>.md` to `<timestamp>_<profile>.partial.md` so subsequent agents can distinguish a crash-mid-deliverable from a clean handoff. `TerminalInputRequired` does not mark partial — the agent intentionally paused.

The directory is committable: `itervox init` and `itervox init --update` patch the root `.gitignore` to whitelist `!.itervox/handoff/**` alongside `!.itervox/agents/**`. Commit the pipeline trail into PRs so reviewers can read the chain.

See the [Agent Handoff guide](https://itervox.dev/guides/agent-handoff/) for a worked example.

---

## `hooks`

Lifecycle scripts run via `bash -lc` inside each workspace (on Windows, Git
Bash's `bash.exe` or `ITERVOX_SHELL`; without one every hook fails — see
[Running on Windows](https://itervox.dev/guides/windows/#which-shell-runs-what)).
`after_create` and
`before_run` are fatal on non-zero exit; `after_run` and `before_remove`
failures are logged and ignored by default.

To make `after_run` a per-unit completion gate, set
`hooks.after_run_required: true`: a worker whose final `after_run` hook exits
non-zero fails the unit instead of completing it, so "done" requires the
operator's gate (e.g. `make test`) to pass — not just the agent's clean exit.

| Field | Type | Default | Description |
|---|---|---|---|
| `timeout_ms` | int | `60000` | Per-hook execution timeout (ms) |
| `after_create` | string | `""` | Shell script run once, right after the workspace directory is created |
| `before_run` | string | `""` | Shell script run before every agent turn |
| `after_run` | string | `""` | Shell script run after every agent turn |
| `after_run_required` | bool | `false` | When `true`, a failing final `after_run` hook blocks the unit from completing (per-unit gate) |
| `before_remove` | string | `""` | Shell script run before the workspace is removed (auto-clear) |

`after_run` also reads `ITERVOX_NEEDS_PERSON_KIND` and
`ITERVOX_NEEDS_PERSON_TEXT`: the first needs-person item (#387) the turn's
final message raised, unset when it raised none (see "Needs-person marker"
below).

```yaml
hooks:
  timeout_ms: 60000
  after_create: |
    git clone git@github.com:org/repo.git .
  before_run: |
    git fetch origin && git reset --hard origin/main
```

---

## `sessions`

Which Claude Code and Codex sessions **started by hand** on the daemon's host
the [Sessions panel](https://itervox.dev/guides/sessions/#sessions-started-by-hand)
lists (read-only, with their transcript and whether their CLI is still
running), and whether the panel may control sessions running in tmux. Read at
startup.

| Field | Type | Default | Description |
|---|---|---|---|
| `external` | bool | `true` | Discover hand-started sessions from `~/.claude/projects/**/<id>.jsonl` and `~/.codex/sessions/**/rollout-*.jsonl` (`$CLAUDE_CONFIG_DIR` / `$CODEX_HOME` respected). `false` lists only itervox's own sessions. |
| `external_window_hours` | int | `24` | Only sessions whose transcript was written to within this many hours are listed. Zero or negative falls back to the default. |
| `external_scope` | string | `project` | `project`: only sessions whose working directory is inside the `WORKFLOW.md` directory or one of `external_roots` — sessions from unrelated directories are never read or shown. `all`: every recent session of the daemon's user. Any other value falls back to `project`. Sessions under the itervox workspace root are never listed either way. |
| `external_roots` | []string | `[]` | Extra directories (absolute, `~`, `$VAR`, or relative to the `WORKFLOW.md` directory) whose sessions the project scope lists, e.g. a sibling checkout. |
| `steering_phrases` | list | six defaults | One-click steering chips in the Sessions composer and the issue steer box (#218): `{label, message}` entries or bare default labels; `[]` shows none. See the site's [Steering phrases](https://itervox.dev/guides/playbooks/#steering-phrases). |
| `tmux_control` | bool | `false` | Let the Sessions panel show the screen of, and type into, a hand-started session running in a tmux pane ([Sessions in tmux](https://itervox.dev/guides/sessions/#sessions-in-tmux)). **Anyone holding the dashboard token can then type into those sessions**; every write is audited (`sessions: tmux send`, never the text). Sessions itervox starts with **New session** are controllable either way. Read at startup. Not available on Windows, where tmux does not run: `true` there stops the workflow from loading ([Running on Windows](https://itervox.dev/guides/windows/)). |
| `terminal_write` | bool | `false` | Let an admin token type into the Sessions panel's [live terminal](/guides/sessions/#live-terminal) (a read-write `tmux attach-session`). **This is effectively a remote shell on the daemon's host.** Off, the live terminal is read-only for operator and admin tokens; viewers never get one. It reaches only the sessions `tmux_control` and New session already allow. Read at startup; ignored on Windows. |

```yaml
sessions:
  external_window_hours: 12
  external_roots:
    - ~/src/app-docs
```

---

## `guardrails`

Limits on what agents Itervox starts may do with git, the GitHub and GitLab
CLIs and deploy commands (#204). They apply to dispatched runs on the
daemon's host and on SSH worker hosts (installed on the worker per run,
0.3.4), and to tmux sessions started with **New session**; never to
sessions started by hand. Read at startup. See the
[Guardrails guide](https://itervox.dev/guides/guardrails/).

| Key | Type | Default | Description |
|---|---|---|---|
| `enabled` | bool | `true` | Pushes only to the issue branch (no tags, no protected branches), no `gh pr merge` / `glab mr merge` / merge API calls / merges into the default branch, and a human approval before an `approval_commands` command runs. |
| `allow_force_push` | bool | `false` | Let an agent force-push and delete its own issue branch. Other branches and tags stay refused. |
| `allow_unguarded_ssh` | bool | `false` | A run on an SSH worker whose guardrails cannot be installed there (another OS/architecture than the daemon's binary, a failed upload or install) does not start; `true` runs it unguarded with a warning. |
| `approval_commands` | []string | `vercel --prod`, `fly deploy`, `kubectl apply`, `terraform apply`, `gcloud deploy`, `npm publish`, `cargo publish` | Glob-token patterns: the first token matches the program, the rest must match arguments in order (others may sit between). A list replaces the defaults; `[]` turns approvals off. |

Guidance, not a sandbox: an agent that runs git by an absolute path or
rewrites its own `PATH` / environment is not stopped. On an SSH worker the
daemon uploads its own binary (same OS and architecture required) to
`~/.cache/itervox/guardrails/`, prepares the run's shims and hooks there and
reverse-forwards a Unix socket per turn for approvals and reports; see the
[Guardrails guide](https://itervox.dev/guides/guardrails/#on-ssh-worker-hosts).

---

## `hub`

The machine's itervox hub (#228): the first daemon started on a machine serves
one URL, a scoped API proxy and a merged event feed for every project on it.
Guide: [The itervox hub](../site/src/content/docs/guides/hub.mdx). Every key is read at startup (a
`WORKFLOW.md` reload does not move the hub). The hub is machine-wide, so the
natural home for them is the user settings file, `~/.itervox/settings.jsonc`;
the daemon that wins the hub election uses its own values.

| Field | Type | Default | Description |
|---|---|---|---|
| `enabled` | bool | `true` | Take part in the hub: become it (the first daemon) or join it as a member. `false` is the same as `itervox --no-hub`. |
| `port` | int | `8089` | The hub's port when this daemon serves it. A busy port moves to the next free one (up to 10 tried), recorded in `~/.itervox/daemons/hub.lock`. `0` lets the OS pick. |
| `bind` | string | `"127.0.0.1"` | The hub's listen address: an IP address or `localhost`. Every hub route except the health probe needs a hub token (`itervox token create --hub`), so `0.0.0.0` or a Tailscale address is safe with tokens only; the hub serves plain HTTP, so put TLS in front of it on a network you do not control. |
| `slack` | object | — | The hub's Slack channel (#230), through your own Slack app over Socket Mode: `enabled` (default `false`), `allowed_users` (Slack user IDs that may reply, approve, reject, steer, stop and halt; **empty: nobody**, alerts only), `channels` (hub project name → channel ID, or a user ID for a DM), `default_channel`, `drafts` (`thread`, the default: a drafted answer is a ready-to-send reply in the question's thread; `personal`: an unsent draft in the own message box of each allowed person who signed in with `itervox hub slack connect`, and the first thread message from an allowed person answers), `thread_per_issue` (default `false`: an issue's notifications in a channel become one thread, kept in `~/.itervox/hub/slack_threads.json`; digests stay top-level), `reply_broadcast` (with threads, the kinds whose replies are also sent to the channel; default `["input_required", "guardrail_approval"]`), `mentions` (notification kind → Slack user `U…`/`W…` or user group `S…` IDs its posts mention) and `topic_mentions` (a question's topic, its last line `needs: <topic>` → the IDs an input request on it mentions instead). IDs, kinds and `drafts` are checked at load. The app and bot tokens are not settings: `itervox hub slack setup` stores them in `~/.itervox/hub/.env`. Guide: [Slack](../site/src/content/docs/guides/slack.mdx). |

```jsonc
// ~/.itervox/settings.jsonc
{
  "hub": { "enabled": true, "port": 8089, "bind": "127.0.0.1" }
}
```

## `server`

| Field | Type | Default | Description |
|---|---|---|---|
| `host` | string | `"127.0.0.1"` | HTTP bind address. Change to `0.0.0.0` to expose to LAN. `ITERVOX_SERVER_HOST` overrides it (see "Bind overrides from the environment") |
| `port` | int | `8090` | HTTP listen port. `0` = OS picks a free port (for running several daemons at once). If the configured port is in use, startup fails loudly naming the holder — no silent shifting. `ITERVOX_SERVER_PORT`, then `PORT`, override it |
| `allow_unauthenticated` | bool | `false` | By default Itervox requires bearer-token auth on every request, on every bind — including loopback (`127.0.0.1`) — and auto-generates an ephemeral `ITERVOX_API_TOKEN` if none is set. Set this flag to `true` to disable that gate entirely — **only** for trusted, fully local setups where the daemon is physically unreachable from anyone else. Has an effect on every bind, not just non-loopback ones: a loopback daemon behind a tunnel or reverse proxy is just as exposed as one bound to `0.0.0.0`, which is why the gate is no longer bind-address-scoped. Renamed from `allow_unauthenticated_lan`; the old key still parses and works identically, but logs a deprecation warning at startup — new configs should use `allow_unauthenticated`. State-changing requests from another origin are still refused with 403 (see Authentication below). |
| `allowed_hosts` | list of strings | `[]` | Extra `Host` header names the dashboard answers when `allow_unauthenticated: true` (DNS-rebinding protection). Without a token every route refuses a request whose `Host` is a DNS name other than `localhost`, the configured `host`, or one listed here, with 403 `host_not_allowed`; IP addresses are always accepted. List the reverse-proxy, tunnel, Tailscale MagicDNS or container service hostname you browse to, without scheme (a `:port` is ignored). Entries are lower-cased and a Unicode name is converted to its punycode (`xn--`) form, which is what browsers send. An entry that could never match — a URL (`https://proxy.example`), a path, userinfo, or a wildcard (`*.ts.net`; wildcards are not supported, list each full name) — fails config load with an error naming it. Ignored in token mode. |
| `allowed_origins` | list of strings | `[]` | CORS allow-list (#231): origins (`https://host[:port]`, no path) whose pages may call this daemon's API — and the hub's, when this daemon serves it — cross-origin with a bearer token, such as a dashboard you host elsewhere (see the phone guide, "A dashboard hosted elsewhere"). A listed origin gets `Access-Control-Allow-Origin` for itself (never `*`, never credentials) and its preflights are answered; with the default, an empty list, every page is same-origin only: no CORS header is sent and every cross-origin preflight is refused with 403 `origin_not_allowed`. Entries are lower-cased and a default port is dropped; one that could never match (no scheme, a path, a wildcard, userinfo) fails config load. Read at startup. |
| `metrics.enabled` | bool | `false` | Serve Prometheus metrics at `GET /metrics` (text format) on the dashboard listener. Requires the same bearer token as `/api/v1/*`; off, `/metrics` answers 404. Families, labels and semantics: API reference, "Metrics". Read at startup. |

### Bind overrides from the environment

Containers need `0.0.0.0` and PaaS platforms (Cloud Run, Heroku, Render, …)
inject the port as `$PORT`, so the bind can come from the environment:

| Value | Precedence, highest first |
|---|---|
| host | `ITERVOX_SERVER_HOST` → `server.host` → `127.0.0.1` |
| port | `ITERVOX_SERVER_PORT` → `PORT` → `server.port` → `8090` |

- There is no daemon command-line flag for the host or port.
- `0` means "the OS picks a free port" in an env var as in `server.port`; an
  explicit `server.port: 0` still holds when no env var is set.
- A variable that is **set** but invalid — empty, not an integer, outside
  0–65535, a host with a scheme (`http://…`), a path, whitespace or a
  `host:port` pair — fails startup with an error naming the variable. It is
  never silently ignored. Only the **winning** port variable is validated: a
  junk `PORT` injected by a platform does not matter while
  `ITERVOX_SERVER_PORT` is set.
- An IPv6 literal, bare or bracketed (`::`, `::1`, `[::1]`), or a host name
  is accepted and binds (`[::]:8090`); the listen address and the dashboard
  URL are built with the IPv6 brackets.
- Beware a shell that exports `PORT` for another project: it moves the
  daemon's bind. The `HTTP server listening` log line names the winning
  source (`host_source`, `port_source`).
- The environment is fixed when the process starts: a `WORKFLOW.md` reload
  re-reads the same values, so changing the bind through the environment
  needs a restart.
- The host override feeds the same `server.host` everything else uses, so
  the unauthenticated-mode Host guard accepts the env host by name exactly as
  it would the YAML one, and the dashboard URL written to
  `.itervox/dashboard_url` uses the bound address. The cross-origin guard
  compares `Origin` with the request's `Host`, so it is unaffected.

### Authentication

Every bind — including loopback — requires `Authorization: Bearer <token>` on every HTTP request and on the SSE stream, unless `server.allow_unauthenticated: true` is set. Itervox reads the token from the `ITERVOX_API_TOKEN` environment variable; if unset, the daemon generates a random ephemeral token at startup, installs it, and logs the tokened dashboard URL to stderr once — only when stderr is a terminal or `ITERVOX_PRINT_TOKEN=1` (`--no-print-token` always suppresses it). Headless (systemd, containers, redirected stderr), an auto-generated token is written to `<logs-dir>/api-token` (mode 0600, rewritten on every start) instead, and the log line carries only its path and a `sha256:` fingerprint. The dashboard prompts for the token on first load and persists it (session-only by default, or via "Remember" checkbox in `localStorage`).

**Cross-origin guard in unauthenticated mode.** With `server.allow_unauthenticated: true` there is no bearer check, so Itervox instead refuses cross-origin state-changing requests, which stops a malicious web page in the operator's browser from driving the daemon. A `POST`, `PUT`, `PATCH` or `DELETE` to `/api/v1/*` gets `403` with code `cross_origin_forbidden` when the browser sends `Sec-Fetch-Site: cross-site` or `same-site`, or, for a browser that sends no `Sec-Fetch-Site`, an `Origin` whose host and port differ from the request's `Host` header (`Origin: null` never matches). Only host and port are compared, not the scheme, so a TLS-terminating proxy in front of a plain-HTTP daemon keeps working. Requests with neither header (curl, scripts, the terminal commands) pass, as do `GET` requests and the SSE streams. The Vite dev server (page on `:5173`, proxying to the daemon) passes on any browser that sends `Sec-Fetch-Site`, which all have since 2023. To call the API from a web page on another origin, run with a token instead: token mode has no origin check, because a browser never attaches the bearer token cross-site. The guard is not access control: anyone who can reach the port with curl still has full access.

**Host guard (DNS rebinding) in unauthenticated mode.** The cross-origin guard cannot stop DNS rebinding: a page on a hostname the attacker controls re-points that name at your daemon's address and then talks to it *same-origin*, so it could otherwise store a profile with an arbitrary `command`, rewrite settings, or read state and logs. With `server.allow_unauthenticated: true`, every route — API, SSE, the dashboard and static files — therefore requires the request's `Host` (port and IPv6 brackets stripped, case-insensitive) to be `localhost`, an IP address, the configured `server.host`, or a name in `server.allowed_hosts`; anything else gets 403 with code `host_not_allowed`. IP addresses always pass because a rebinding attack needs a DNS name — so browsing to `http://192.168.1.20:8090` with `host: 0.0.0.0`, container probes by pod IP, and SSH tunnels to `localhost` all keep working, as does the Vite dev proxy (it forwards `Host: localhost:<port>`). `GET /api/v1/health` is exempt because it returns a constant, and `GET /api/v1/ready` because it returns only booleans and the tracker's rate-limit reset and is probed by whatever name the platform uses. **If you reach an unauthenticated daemon through a reverse proxy, tunnel, MagicDNS or container service hostname, add that name to `server.allowed_hosts`.** Token mode has no Host check: a rebound page never holds the bearer token.

The `GET /api/v1/health` (static liveness) and `GET /api/v1/ready` (event-loop readiness) endpoints are auth-exempt so external probes (load balancers, uptime monitors, container health checks) can use them without a token. They are the only auth-exempt routes; `GET /metrics` (opt-in via `server.metrics.enabled`) always needs the token.

---

## Input-required sentinel

Agents request human input by emitting a literal sentinel token in their
output: `<!-- itervox:needs-input -->`. The orchestrator detects this and
always posts the question as a tracker comment; a comment on the issue
resumes the agent — except one written by the bot's own author (skipped as
self-reply detection). With the outbox enabled a reply that lands before the
question comment itself has reached the tracker still counts, matched by its
creation time; with `tracker.outbox: false` replies are matched by position
below the question only.
`agent.inline_input` only controls whether the dashboard
also offers a reply box — see the `inline_input` row above. The prompt
template that teaches agents how to emit the sentinel is appended
automatically — see `internal/templates/human_input.md`. The canonical
constant is `agent.InputRequiredSentinel` in `internal/agent/events.go`; the
contract is documented in `CONTRIBUTING.md` and `docs/architecture.md`.

The question comment carries at most 8 KiB of the agent's text (the end of
it, where the question normally is); the dashboard shows the full text. If
the tracker keeps rejecting the question (a locked or deleted issue, a token
without comment scope), the issue's later tracker writes wait behind it in the
outbox and the daemon logs one warning once the entry is degraded — retry or
discard it from the Outbox panel.

---

## Needs-person marker (#387)

A run that finished its own work and leaves **one item** for a person,
while its issue must stay eligible to run, prints the marker on its own line
with the item on the lines right after it:

```text
<!-- itervox:needs-person kind="product" -->
Scope question on finding 4 in PR #12: keep the old default or change it?
```

Parsed strictly (`agent.ParseNeedsPersonMarkers`, `internal/agent/needs_person.go`)
from each turn's final message: the whole line must match; `kind` is
optional (default `other`), quoted or bare, `[A-Za-z][A-Za-z0-9_-]{0,31}`,
read in lower case; the text runs to the first blank line, fence or other
`<!-- itervox:` marker, is redacted and then cut at 1,000 characters; fenced
markers and markers with no text raise nothing; at most five items per
message. The item's question never pauses the issue (the input-required
fallback detector skips it); a message that also has `needs-input` still
pauses. The run's exit raises a needs-person item in **Needs you** (issue,
run, kind, text), keyed by (issue, kind, text hash, PR head the worker
measured when the run had a pull request): a later run raising the same item
at the same head adds nothing. It clears when a person answers it
(`POST /api/v1/issues/{identifier}/needs-person/{key}/answer`, which posts the
answer on the issue as an itervox comment; the item is hidden only once that
post succeeded, and a failed post keeps it shown with the error and the answer) or dismisses it (both keep it
hidden so it is not raised again for that head, across a restart:
`needs_person.json`), when a new head replaces the one it names (a later
run's exit, a `pr_synchronized` event, a PR lane), or when the issue turns
terminal. The `needs_person` feed event carries the kind, run, PR and
`mention`, never the text. The template that teaches agents the marker is
`internal/templates/human_input.md`.

### `needs_person`

| Field | Type | Default | Description |
|---|---|---|---|
| `kinds` | object | `{}` | Kind (lower case letters, digits, `_`, `-`, starting with a letter, ≤ 32) to whom its items are for (≤ 64 characters, no control characters, `<` or `>`). A Slack user (`U…`, `W…`) or user group (`S…`) ID is mentioned by the hub's Slack message; anything else is a label ("for release owner"). Empty: any kind is accepted, nobody named. Set: an unlisted kind is recorded as `other`. A malformed entry, or a kind with no value (`null`, or a YAML key left empty), fails the load (and is refused on save). Load-time. |

```jsonc
// .itervox/settings.jsonc
"needs_person": {"kinds": {"product": "U0123ABCD", "architecture": "S0456EFGH", "owner": "release owner"}}
```

---

## Daemon lifecycle: shutdown, reload and logs

### Graceful drain on `SIGTERM` / `SIGINT`

The first `SIGTERM` or `SIGINT` starts a **drain**:

1. The daemon stops admitting work: no new dispatch, no retry, no
   pending-input resume, no automation start (automations are queued and
   persisted), no reviewer. `resume`, `reanalyze`, `ai-review` and
   `provide-input` answer `409 draining`.
2. `GET /api/v1/ready` answers `503` with `"draining": true`, so a load
   balancer stops routing to the daemon. The dashboard and API stay up.
3. In-flight agent turns keep running on an uncancelled context and finish
   normally; their tracker writes and handoffs happen as usual.
4. When the last turn finishes — or `--shutdown-grace` (default `30s`)
   expires, or a **second** `SIGTERM`/`SIGINT` arrives — the daemon cancels
   whatever is still running (the agent's process group is killed), waits for
   the orchestrator to record the exits, flush its ledgers and join its
   workers (at most ~30 s more), removes `daemon.pid` / `dashboard_url` /
   `HEARTBEAT.md`, and exits `0`. A third signal exits without waiting.

The log shows `shutdown: draining …`, then `shutdown: drain complete` /
`shutdown: drain grace expired, forcing stop` / `shutdown: received second
signal, forcing immediate stop`. Whether a turn cancelled at grace expiry
resumes its agent session after the restart is not verified for either CLI —
size `--shutdown-grace` to your longest normal turn. Under a service manager,
its stop timeout must exceed `--shutdown-grace` (for systemd:
`TimeoutStopSec`, with `KillMode=mixed` so only the daemon receives the
signal), and `itervox stop --grace` must exceed it too, or the drain is cut
short by a `SIGKILL`.

#### Agents left behind by a daemon that died hard

Each agent turn and each workspace hook runs in its own process group, which
the daemon kills when it cancels the turn. A daemon that dies without
cancelling — `kill -9`, the OOM killer, a crash — leaves those groups running
(the agent CLI, or at least the children it started, such as a test runner or
a dev server). The daemon therefore records every local agent and hook group
in `.itervox/run/agent-pgids.json` while it runs (runtime state; `itervox init`
gitignores `run/`), and the next daemon started for the same workflow reaps
them before it dispatches anything. A process-group number alone is never
trusted: the ledger records the group leader's start time (as the kernel
reports it through `ps`, so a later clock change does not matter) and command
line, and, every 10 s, each member's pid and start time. The next daemon sends
`SIGTERM`, then `SIGKILL` 2 s later, to the whole group only if the leader is
still that same process (same start time and command), and otherwise only to
the recorded members that are still the same processes. A recycled
process-group number is left alone; a descendant started less than 10 s
before the daemon died can be missed. The log line
`agent-pgids: previous daemon's process group` reports each entry with
`action=reaped`, `reaped_members`, `gone`, `skipped_identity` or
`skipped_self`.

SSH workers are **not** covered: the local process is the `ssh` client and the
agent's group lives on the worker host, where the remote wrapper stops it when
the ssh channel closes (see `agent.ssh_hosts`). Leftover children in a group
after a normal agent exit, while the daemon keeps running, are not reaped
either.

### What an edit to `WORKFLOW.md` does

Settings saved from the dashboard never reload: each is written as the
daemon's own write and applied in memory. An **operator edit** (your editor,
`git pull`, a deploy) is detected by the file watcher and applied with
**drain, then reload**: admission stops exactly as for a shutdown, in-flight
turns finish (bounded by the same `--shutdown-grace`; past it the remaining
turns are cancelled), and then the new generation loads the file and starts
dispatching again. `/ready` reports `draining` meanwhile. A signal during a
reload drain turns it into a shutdown. Edits made while draining are picked
up by the same reload.

Why not the alternatives: *reload-and-cancel* (the old behaviour) kills every
running turn on any edit, and whether a killed turn resumes is unverified;
*apply without cancelling* would need every load-time field
to be hot-swappable, while only the fields on the runtime-mutable list can be
changed safely under a running generation. Draining keeps the one-generation-
at-a-time invariant and loses no work; the cost is that an edit takes effect
only after the current turns end (or the grace expires), and no new work
starts in between. An edit that makes the file invalid still drains first,
then shows the "config invalid" banner and waits for a fix.

### Log format

`--log-format text|json` (or `ITERVOX_LOG_FORMAT`; the flag wins) selects
the format of the rotating log file **and** of stderr — one JSON object per
log record, for platforms that collect stdout/stderr. Both
sinks go through the same secret redaction (`Bearer` tokens, `lin_api_…`,
`ghp_…`, `sk-ant-…` are written as `***`). Lines printed before logging
starts or outside it (usage text, fatal start-up errors) are plain text in
either format.

### Log retention

The daemon log `<logs-dir>/itervox.log` rotates by size; rotated files are
compressed. Three environment variables tune it (CORE-114):

| Variable | Default | Meaning |
|---|---|---|
| `ITERVOX_LOG_MAX_SIZE_MB` | `10` | Rotate when the file reaches this many megabytes (1–10240) |
| `ITERVOX_LOG_MAX_BACKUPS` | `5` | Rotated files to keep, 0–1000 (`0` keeps all of them, subject to the age limit) |
| `ITERVOX_LOG_MAX_AGE_DAYS` | `0` | Delete rotated files older than this many days, 0–3650 (`0` = no age limit) |

A value that is not a whole number in its range stops the daemon at start
with an error naming the variable and the range (an unbounded size used to
overflow the log writer and make every log write fail). The startup line `logging to file` shows the policy in
effect. Per-issue logs under `<logs-dir>` have their own size cap and
rotation and are not affected.

### GitHub state labels: `itervox doctor --fix`

The GitHub tracker maps every state to an issue label: `active_states`,
`working_state`, `completion_state`, `terminal_states` (except `closed`,
GitHub's native state), `backlog_states` and `failed_state`. A state whose
label does not exist on the repository matches no issue, so nothing is
dispatched or moved and nothing reports why.

`itervox doctor` reads the repository's labels with `tracker.api_key` and
lists each missing one with the command that creates it:

```
ERROR: 2 state label(s) missing on owner/repo — issues in those states are never dispatched or moved. Create them with `itervox doctor --fix`, or:
  gh label create "in-review" --color "d93f0b" --repo owner/repo
  gh label create "backlog" --color "f9f9f9" --repo owner/repo
```

Missing labels make doctor exit `1`. If the API cannot be reached or rejects
the token, doctor prints `github labels: could not check …` and the exit code
is unaffected. When `tracker.api_key` is empty it prints `github labels: not
checked` instead: plain `doctor` does not load `.itervox/.env`, so keep the token
in the environment or run `itervox doctor --deploy`, which loads that file first.
Linear workflows skip the check.

`itervox doctor --fix` creates the missing labels after asking
`Create N label(s) on owner/repo …? [y/N]`. Any answer other than `y`/`yes`,
including no input at all, creates nothing. Pass `--yes` (or `-y`) to skip the
prompt in CI. The token needs write access to the repository.

### Label transitions in `itervox doctor`

With `tracker.label_transitions` set, doctor lists each transition and checks
its labels against the tracker's (Linear: the workspace's labels; GitHub: the
repository's):

```
label transitions: 1 configured
  on Done: remove itervox-compatible; add itervox-built (issues Itervox ran on)
WARNING: label transitions name 1 label(s) the tracker does not have: itervox-built — Itervox never creates labels; a transition that adds a missing label fails and is retried until it exists
```

A missing label is a warning; it does not change the exit code. An API
failure prints `labels not checked — …`. The local tracker's labels are
free-form, so they are not checked.

### Tracker sync status in `itervox doctor`

When a live daemon owns this project's `.itervox/HEARTBEAT.md`, `itervox
doctor` prints its tracker sync status (#117) from the heartbeat's `## Sync`
section — no API token needed:

```text
sync: store · last pull 2026-10-14T10:00:00Z (42s ago) · warns after 5m0s · pending writes 3 (urgent 1, batched 2, retrying 0, degraded 0, rate limited 0) · next push 2026-10-14T10:00:08Z
```

The lag is computed at doctor's own clock. Past the threshold it prints
`WARNING: tracker sync lag 12m0s is past 5m0s — the board and dispatch are
working from tracker data that old; last sync error: network at …: tracker
unreachable (network error)`. It warns, too, when the daemon has never pulled
and its pulls are failing. The threshold is three pull intervals and at least
five minutes: 5 minutes at the default `tracker.store.sync_interval_ms`
(60 s), 30 minutes with `tracker.webhooks` (10-minute safety net), and
`polling.interval_ms` × 3 (at least 5 minutes) without the tracker store. It
is not configurable. A lagging sync is a warning only: it does not change the
exit code. The error is classified (`rate_limited`, `auth`, `not_found`,
`api_status`, `graphql`, `timeout`, `network`, `canceled`, `unknown`) with a
fixed summary, never the tracker's response. The heartbeat is rewritten when
the sync status changes (a pull, a queued or delivered write), so its last
pull time is at most one heartbeat interval (15 s) behind. The same status is
on the dashboard's LiveOps strip and in `GET /api/v1/state` as `syncStatus`.

### Deployment preflight: `itervox doctor --deploy`

`itervox doctor --deploy [--workflow PATH]` runs the normal doctor checks
plus non-mutating deployment probes and prints one
`[ok]` / `[warn]` / `[fail]` / `[skipped]` line each; it exits `1` if any
line is `[fail]`:

| Probe | How |
|---|---|
| `claude credentials` | `ANTHROPIC_API_KEY`, `CLAUDE_CODE_OAUTH_TOKEN` or `ANTHROPIC_AUTH_TOKEN` set (Bedrock/Vertex env accepted), else `~/.claude/.credentials.json` (or `$CLAUDE_CONFIG_DIR`) with its expiry; an expired access token with a refresh token is fine. On macOS the login lives in the Keychain, which doctor does not read (`[warn]`). |
| `codex credentials` | `CODEX_API_KEY` / `OPENAI_API_KEY` set, else the read-only `codex login status`. |
| per SSH host | With `agent.ssh_hosts`, one `[skipped]` line per host and backend: only this machine is probed. |
| `gh auth` | `gh auth status` (missing `gh` is a `[warn]`: PR detection and merges will not work). |
| `git push auth` | `git push --dry-run origin HEAD:refs/heads/itervox-doctor-probe` in the `WORKFLOW.md` directory, with prompts disabled. The dry run never creates the ref; it proves the credentials, not branch protection or receive hooks. |
| `tracker API` | Linear: one `{ viewer { id name } }` query. GitHub: `GET /repos/{owner}/{repo}`, reporting whether the token may push (write labels/states). Through the same client code as the daemon. |
| `daemon /ready` | `GET /api/v1/ready` on the URL in `.itervox/dashboard_url`; `[warn]` when no daemon runs here. |

Probes only backends the configuration uses, loads `.itervox/.env` first like
the daemon, runs each probe with a 10 s timeout, and prints one redacted line
of any CLI output — never raw tokens. It does not check `HEARTBEAT.md`: the
heartbeat is rewritten only when state changes, so its age is not a liveness
signal. Unknown `doctor` flags are now an error (exit `2`) instead of being
ignored.

---

## Environment variable substitution

Any field value of the form `$VAR_NAME` is replaced with `os.Getenv("VAR_NAME")`
at load time. Unset variables resolve to an empty string. Itervox also
auto-loads `.itervox/.env` and `.env` from the current working directory at
startup (existing env vars are never overwritten).

```yaml
tracker:
  api_key: $LINEAR_API_KEY
workspace:
  root: $ITERVOX_WORKSPACES
```

## `.itervox` project files

`itervox init` creates `.itervox/.gitignore`, `.itervox/.env`, starter
profile files and the task-type playbooks in `.itervox/playbooks/` (#218).
Commit `.itervox/agents/**` and `.itervox/playbooks/**`: those files are
project agent definitions. Do not commit `.itervox/.env`, `.itervox/HEARTBEAT.md`, logs,
runtime queue files, or other generated daemon state.

When a daemon starts, it writes `.itervox/HEARTBEAT.md` atomically with the
current workflow path, schema version, dashboard URL, tracker/project,
tracker sync status (`## Sync`: mode, last pull, lag, pending writes, next
push, last sync error), the tracker poll (`- Poll:` under `## Tracker`, #187:
`ok, last took 840ms`, `running for 12s`, `slow, running for 47s`, or
`degraded (3 consecutive transport failures; tracker reads paused until …)`), capacity, automation queue pressure, dependency audit
summary, input-required count, retry count, and last notable error. Agents can read it when they need
current daemon state; it is generated runtime state, not prompt text.
