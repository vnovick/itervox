# Backend stream fixtures (synthetic)

Every `.jsonl` file here is SYNTHETIC: written by hand from the documented
output formats below, not captured from a real CLI run (itervox's tests never
start a real agent CLI). Re-check them against a real run when a CLI changes
its format.

| File | CLI | Source of the format | Version checked |
|---|---|---|---|
| `opencode.jsonl` | `opencode run --format json` | `packages/cli/src/run/noninteractive.ts` and `run/run.ts` in https://github.com/sst/opencode (event types `step_start`, `text`, `reasoning`, `tool_use`, `step_finish`, `error`; flags `--format json`, `--session`, `--model`, `--auto`; prompt read from stdin when it is not a TTY) | `@opencode/cli` 2.2.5, commit d9184f2 (2026-11-02) |
| `cursor.jsonl` | `cursor-agent -p --output-format stream-json` | https://cursor.com/docs/cli/reference/output-format and https://cursor.com/docs/cli/headless (`system`/`init`, `user`, `assistant`, `tool_call` `started`/`completed` with `call_id` and a `tool_call` object keyed by tool kind, `result` with `session_id`, `duration_ms`, `is_error`; flags `-p`, `--resume`, `--force`, `--trust`, `--model`; the prompt is an argument) | docs as of 2026-11; the `usage` object on `result` is optional and only read when present |
| `claude.jsonl` | `claude -p --output-format stream-json --verbose` | Claude Code's stream-json events (`system`/`init`, `assistant` with `message.usage`, `user` tool results, `result` with `usage` incl. `cache_read_input_tokens` / `cache_creation_input_tokens` and `total_cost_usd`), as the existing parser (`events.go`) and `cost_test.go` read them | usage-parsing fixture (cost and outcome visibility) |
| `codex.jsonl` | `codex exec --json` | Codex's JSONL events (`thread.started`, `turn.started`, `item.started`/`item.completed`, `turn.completed` with `usage.input_tokens` / `cached_input_tokens` / `output_tokens`), as `codex_events.go` reads them | usage-parsing fixture (cost and outcome visibility) |
| `omp.jsonl` | `omp -p --mode json` (Oh My Pi) | https://github.com/can1357/oh-my-pi: `packages/coding-agent/src/modes/print-mode.ts` (the session header first, then every event through `printableEvent`), `src/session/agent-session-events.ts`, `src/session/loop-end-wire.ts` (`agent_end` with `isTerminal`), `packages/agent/src/types.ts` (`AgentEvent`: `message_end`, `tool_execution_start`/`end`), `packages/ai/src/types.ts` (`AssistantMessage`: `content`, `stopReason`, `errorMessage`, `errorStatus`), `packages/catalog/src/types.ts` (`Usage`, `cost.total`); flags from `docs/cli-reference.md` (`-p`, `--mode json`, `--session-id`, `--no-title`, `--approval-mode`, `--model`; a non-TTY stdin is the prompt) | 19.4.2 |
| `custom.jsonl` | itervox agent protocol v1 | `internal/agent/custom.go` and `site/src/content/docs/guides/backends.mdx` (this repository) | protocol 1 |

`omp.jsonl` also carries two `task` (subagent) calls, in the shapes of
oh-my-pi 19.4.2 (paths under `packages/`):

- `call_t1` ran inline: `tool_execution_update` progress rows, then
  `tool_execution_end` whose `result.details` is a `TaskToolDetails`
  (`coding-agent/src/task/task-details.ts:393-409`): `results[]` are
  `SingleResult`s (`task-details.ts:297-390`) with `id`, `usage` (the
  subagent's own assistant `message_end` usage, summed in
  `coding-agent/src/task/executor.ts:2599-2620` and set at
  `executor.ts:3613`) and `extractedToolData.task` (the subagent's own task
  calls' details, `executor.ts:3615`, registered in
  `coding-agent/src/task/index.ts:2039-2041`); `details.usage` is their sum
  (`index.ts:509-544`, `index.ts:1838`, `index.ts:2028-2033`).
- `call_t2` ran in the background (`async.enabled` defaults to true,
  `coding-agent/src/tools/settings.ts:1342-1347`): its end carries
  `details.async` and no usage (`docs/tools/task.md` "Background response"),
  and the settled cost arrives later in a `tool_execution_update`
  (`agent/src/types.ts:1308`; emitted after the call returned through
  `onDetachedToolUpdate`, `agent/src/agent-loop.ts:3858-3866`,
  `agent/src/agent.ts:2198`) whose `partialResult.details.progress[]` rows
  are `AgentProgress` (`wire/src/index.ts:258-303`: `id`, `status`, `cost`);
  the job body sets a settled row's `cost` to the subagent's
  `usage.cost.total` (`index.ts:1698-1699`, details built at
  `index.ts:1317-1334`). Print mode writes the update unchanged
  (`coding-agent/src/modes/print-mode.ts:125-126`).

The omp session-file fixtures are built in `internal/agent/omp_session_test.go`
(`writeOMPSessionTree`), also SYNTHETIC, in the shapes of oh-my-pi 19.4.2:
`docs/session.md` "File Format" (256-byte title slot, header, entries with
`id`/`parentId`/`timestamp`), "message" and "model_usage"; the subagent
transcript `<artifacts>/<id>.jsonl` (`coding-agent/src/task/executor.ts:5130`)
with the artifacts folder being the session file without `.jsonl`
(`coding-agent/src/session/session-manager.ts:199-202`); the advisor's
`__advisor.jsonl` (`docs/advisor-watchdog.md`, "Transcript persistence and
observability"); and what counts as billed, from `omp stats`
(`stats/src/parser.ts:86-99` assistant messages and `model_usage` entries with
an id, `parser.ts:1059-1076` every `.jsonl` file of the tree except
`.omp-gc-compress-*` scratch copies).

The Cursor docs host was not reachable from the environment the parsers were
written in; the Cursor format was taken from the published docs pages' text
as indexed by search and from the Claude stream-json parser it mirrors.
