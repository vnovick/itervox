<div align="center">

<img src="https://raw.githubusercontent.com/vnovick/itervox/main/site/public/logo/visor-hex-app-icon.svg" width="96" alt="Itervox logo: an agent's visor inside a hex nut" />

# itervox

### Hand your backlog to a crew of coding agents

Itervox picks up issues from Linear, GitHub or plain Markdown, runs Claude Code, Codex, Cursor and more side by side, and brings back pull requests. You watch them work, answer their questions and approve what matters.

[![Go CI](https://github.com/vnovick/itervox/actions/workflows/ci-go.yml/badge.svg)](https://github.com/vnovick/itervox/actions/workflows/ci-go.yml)
[![Web CI](https://github.com/vnovick/itervox/actions/workflows/ci-web.yml/badge.svg)](https://github.com/vnovick/itervox/actions/workflows/ci-web.yml)
[![Go Report Card](https://goreportcard.com/badge/github.com/vnovick/itervox)](https://goreportcard.com/report/github.com/vnovick/itervox)
[![Latest Release](https://img.shields.io/github/v/release/vnovick/itervox)](https://github.com/vnovick/itervox/releases/latest)
[![License](https://img.shields.io/badge/license-Apache%202.0-blue)](LICENSE)
[![Discord](https://img.shields.io/badge/Discord-Join-5865F2?logo=discord&logoColor=white)](https://discord.gg/ATU5n3yZNX)

**[itervox.dev](https://itervox.dev)** · **[How it works](https://itervox.dev/how-it-works/)** · **[Docs](https://itervox.dev/getting-started/)** · **[What's new in v0.3.4](https://itervox.dev/guides/whats-new-v034/)**
<a href="https://itervox.dev/how-it-works/"><img src="https://raw.githubusercontent.com/vnovick/itervox/main/site/public/videos/how-it-works.gif" width="900" alt="How Itervox works, animated: one issue goes from the backlog to a merged pull request. A planner drafts a plan, an agent picks it up, reads, edits and runs the tests, asks a question at the help desk, waits for an approval, fails and retries, is reviewed by another agent, and the pull request merges." /></a>

<sub>One issue, from your backlog to a merged pull request, through every state an agent can be in. <a href="https://itervox.dev/how-it-works/">Step through it</a> or <a href="https://itervox.dev/videos/how-it-works.mp4">watch the video</a>.</sub>

</div>

---

Itervox is a long-running Go daemon that polls Linear, GitHub Issues or Markdown issue files in the repository, spawns Claude Code, Codex, OpenCode, Cursor or Oh My Pi (omp) agents per issue, and gives you a live web dashboard and terminal commands (`itervox watch`, `itervox logs -f`) while they work. One `WORKFLOW.md` per project, one static binary, no runtime. It's a full Go implementation of the [OpenAI Symphony spec](https://github.com/openai/symphony/blob/main/SPEC.md) — formerly known as "Symphony Go".

## See it in action

Short recordings of the real dashboard and CLI (scripted agents and generated demo data; nothing calls a model). Click one for its guide, where the full-length video plays.

<p align="center"><picture><source media="(prefers-color-scheme: dark)" srcset="https://raw.githubusercontent.com/vnovick/itervox/main/site/public/screenshots/itervox-live-dashboard-dark.png" /><img src="https://raw.githubusercontent.com/vnovick/itervox/main/site/public/screenshots/itervox-live-dashboard-light.png" width="900" alt="Itervox dashboard: live overview of running agent sessions" /></picture></p>

<table>
  <tr>
    <td width="50%" valign="top"><a href="https://itervox.dev/getting-started/"><img src="https://raw.githubusercontent.com/vnovick/itervox/main/site/public/videos/cli/quickstart.gif" width="440" alt="itervox quickstart" /></a><br/><b>itervox quickstart</b> — From a fresh repository to a first run: quickstart shows what it found and what it will write, asks once, then prints the first-run command.</td>
    <td width="50%" valign="top"><a href="https://itervox.dev/guides/terminal/"><img src="https://raw.githubusercontent.com/vnovick/itervox/main/site/public/videos/cli/demo-watch.gif" width="440" alt="itervox demo and itervox watch" /></a><br/><b>itervox demo and itervox watch</b> — A scripted demo board in the background, the live terminal panel, and answering the agent that asked a question with itervox reply.</td>
  </tr>
  <tr>
    <td width="50%" valign="top"><a href="https://itervox.dev/guides/automations/"><img src="https://raw.githubusercontent.com/vnovick/itervox/main/site/public/videos/automations/create-an-automation.gif" width="440" alt="Create an automation" /></a><br/><b>Create an automation</b> — Add a cron automation that runs the qa profile on issues in Ready for QA, save it, and watch it fire.</td>
    <td width="50%" valign="top"><a href="https://itervox.dev/guides/now-and-changes/"><img src="https://raw.githubusercontent.com/vnovick/itervox/main/site/public/videos/lanes/held-push-lanes-view.gif" width="440" alt="A held push in the Lanes view" /></a><br/><b>A held push in the Lanes view</b> — A push that changes CI is held for a person; the Lanes view shows each file’s lane and the finding, with file and line, that put it there.</td>
  </tr>
  <tr>
    <td width="50%" valign="top"><a href="https://itervox.dev/guides/new-task/"><img src="https://raw.githubusercontent.com/vnovick/itervox/main/site/public/videos/new-task/create-a-task-and-watch-it-run.gif" width="440" alt="Create a task and watch it run" /></a><br/><b>Create a task and watch it run</b> — Create a task from the dashboard, start it, and follow the agent in the Now panel and the Changes tab.</td>
    <td width="50%" valign="top"><a href="https://itervox.dev/guides/desktop-app/"><img src="https://raw.githubusercontent.com/vnovick/itervox/main/site/public/videos/desktop/desktop-project-tabs.gif" width="440" alt="Projects as tabs" /></a><br/><b>Projects as tabs</b> — Each project is a tab with its health, running agents and waiting requests. A tab opens that project's embedded dashboard, right-click gives the tab menu, and + adds a project.</td>
  </tr>
</table>

## Spec conformance

Itervox is the reference implementation of the
[Orchestrated Coding spec](https://github.com/vnovick/orchestrated-coding) and
conforms at **L3** — every L1–L3 MUST verified against code with named
regression tests run under `-race`. Evidence: the audited conformance map in
[IMPLEMENTATIONS.md](https://github.com/vnovick/orchestrated-coding/blob/main/IMPLEMENTATIONS.md)
and the closed-gaps ledger in [`v0.2.0/gaps_must.md`](./v0.2.0/gaps_must.md).
Itervox is also a conforming [OpenAI Symphony](https://github.com/openai/symphony) runtime.

## Install

```bash
# Homebrew (macOS / Linux)
brew install vnovick/tap/itervox

# Or: go install
go install github.com/vnovick/itervox/cmd/itervox@latest
```

Pre-built binaries for macOS and Linux are available on the [latest release](https://github.com/vnovick/itervox/releases/latest).

Need only the CI referee (an agent may change what CI checks, never how CI checks) and not the daemon? `brew install vnovick/tap/referee` installs the standalone `referee` binary; every `itervox` install already includes it as `itervox referee`. See the [referee guide](https://itervox.dev/guides/referee/). **AI may change what CI checks. Never how.** Why: [Agents in CI](https://itervox.dev/guides/agents-in-ci/).

On a Mac you can install the menu bar app instead: the `.dmg` from the [latest release](https://github.com/vnovick/itervox/releases/latest), or `brew install --cask vnovick/tap/itervox-app` once a signed release has published the cask. It carries its own `itervox` daemon, so you need only one of the two; see the [desktop app guide](https://itervox.dev/guides/desktop-app/#install). The desktop app also comes for Linux (AppImage and `.deb`, x86_64 and arm64) and Windows (MSI and setup `.exe`; local projects need WSL or a remote daemon for now) on the [latest release](https://github.com/vnovick/itervox/releases/latest).

### Authenticating the agent CLI

Itervox shells out to `claude` or `codex` and does **not** manage agent credentials itself. Before running Itervox, authenticate the agent CLI once on every machine where it will execute (including any SSH worker hosts):

```bash
claude login    # for Claude Code
codex login     # for Codex
```

For headless / CI environments, follow the upstream [Claude Code](https://docs.anthropic.com/en/docs/claude-code) or [Codex](https://github.com/openai/codex) docs — the auth flow is owned by those tools, not Itervox. The same applies to Claude Code on Bedrock or Vertex: set the env vars the upstream CLI expects and Itervox will pass them through to the subprocess.

---

## Why Itervox

You already have the agents. Now orchestrate them. Coding agents are powerful — but running them manually, one issue at a time, doesn't scale. Itervox turns them into a fleet.

| Manual Claude Code / Codex | With Itervox |
|---|---|
| Open terminal, pick an issue | Issues appear in your tracker |
| Create branch, `cd` into repo | Agents spawn in parallel per issue |
| Run `claude` with a prompt | Each agent gets an isolated worktree |
| Wait for the agent, review, open PR | PRs submitted, issues transitioned |
| Repeat, one at a time | You review and merge — that's it |

Pluggable agent backends — Claude Code and Codex are supported today; new backends require a small Go integration. OpenCode and Gemini CLI are on the roadmap.

---

## Built for autonomous agents at scale

- **Concurrent agents** — run up to N agents in parallel with per-state concurrency limits. Scale from 1 to 50+ without config changes.
- **Retry queue** — failed agents auto-retry with exponential backoff (10s, 20s, 40s… capped at 5 min).
- **Pause & resume** — free up a slot; resume later via `--resume` and continue the same session from exactly where it stopped.
- **Input required** — agents can request human input. The preferred contract is the explicit `<!-- itervox:needs-input -->` marker, but Itervox also has a best-effort English-oriented fallback for successful final messages that end in a real blocking decision or confirmation prompt. The question is posted as a tracker comment; reply from Linear/GitHub or the dashboard to resume.
- **Automations** — trigger helper runs from fourteen event types: `cron`, `input_required`, `tracker_comment_added` (with optional `body_contains` / `body_regex` filters), `issue_entered_state`, `issue_moved_to_backlog`, `run_failed`, `pr_opened`, `pr_merged`, the GitHub PR events on Itervox-managed PRs (`pr_check_completed`, `pr_synchronized`, `pr_review_submitted`, `pr_mergeable_changed`), `rate_limited`, and `blockers_resolved` (dependency audit). Reuse normal profiles, filters, and permissions instead of inventing a separate workflow engine.
- **Built-in `merge-bot` profile** — ships embedded in the binary; reference it with `agent.profiles.merge-bot: {}` and the daemon resolves SOUL/INSTRUCTIONS from the embedded registry. The new `merge_pr` agent action runs `gh pr view` / `gh pr checks --required` / `gh pr merge` with required-check + block-label guards.
- **Auto-clear workspaces** — delete cloned workspaces after successful completion. Disk stays clean, logs are preserved.
- **Project filters** — filter issues by Linear project when working across multiple repos.
- **Stall detection** — no output inside the stall window? Worker is killed and retried automatically.
- **Auto-pause on open PR** — an existing open PR is detected and the agent pauses to prevent duplicate work.
- **Per-issue profile overrides** — route different issue types through different profiles, models, and machines.
- **API auth** — protect the local HTTP server with a shared token.

---

## Web dashboard

A real-time dashboard with everything you need to watch, steer, and debug a fleet of agents.

<table>
  <tr>
    <td align="center" valign="top">
      <picture><source media="(prefers-color-scheme: dark)" srcset="https://raw.githubusercontent.com/vnovick/itervox/main/site/public/screenshots/itervox-kanban-board-dark.png" /><img src="https://raw.githubusercontent.com/vnovick/itervox/main/site/public/screenshots/itervox-kanban-board-light.png" width="440" alt="Kanban board" /></picture><br/>
      <sub><b>Kanban board</b> — drag issues across tracker states</sub>
    </td>
    <td align="center" valign="top">
      <picture><source media="(prefers-color-scheme: dark)" srcset="https://raw.githubusercontent.com/vnovick/itervox/main/site/public/screenshots/itervox-steer-the-run-dark.png" /><img src="https://raw.githubusercontent.com/vnovick/itervox/main/site/public/screenshots/itervox-steer-the-run-light.png" width="440" alt="Steer a run while it works" /></picture><br/>
      <sub><b>Steer a run while it works</b> — see the current step and changed files, send the agent a message, review the diff</sub>
    </td>
  </tr>
  <tr>
    <td align="center" valign="top">
      <picture><source media="(prefers-color-scheme: dark)" srcset="https://raw.githubusercontent.com/vnovick/itervox/main/site/public/screenshots/itervox-review-continue-dark.png" /><img src="https://raw.githubusercontent.com/vnovick/itervox/main/site/public/screenshots/itervox-review-continue-light.png" width="440" alt="Review and continue" /></picture><br/>
      <sub><b>Review and continue</b> — comment on diff lines, collect a draft review, send it to the agent in one action</sub>
    </td>
    <td align="center" valign="top">
      <picture><source media="(prefers-color-scheme: dark)" srcset="https://raw.githubusercontent.com/vnovick/itervox/main/site/public/screenshots/itervox-issue-view-dark.png" /><img src="https://raw.githubusercontent.com/vnovick/itervox/main/site/public/screenshots/itervox-issue-view-light.png" width="440" alt="Issue view" /></picture><br/>
      <sub><b>Issue view</b> — one page per issue: its runs, status changes, decisions and changes</sub>
    </td>
  </tr>
  <tr>
    <td align="center" valign="top">
      <picture><source media="(prefers-color-scheme: dark)" srcset="https://raw.githubusercontent.com/vnovick/itervox/main/site/public/screenshots/itervox-system-visibility-dark.png" /><img src="https://raw.githubusercontent.com/vnovick/itervox/main/site/public/screenshots/itervox-system-visibility-light.png" width="440" alt="System visibility" /></picture><br/>
      <sub><b>System visibility</b> — CPU, memory, processes and disk for every run, plus an audit of commands, files and connections</sub>
    </td>
    <td align="center" valign="top">
      <picture><source media="(prefers-color-scheme: dark)" srcset="https://raw.githubusercontent.com/vnovick/itervox/main/site/public/screenshots/itervox-dependency-graph-dark.png" /><img src="https://raw.githubusercontent.com/vnovick/itervox/main/site/public/screenshots/itervox-dependency-graph-light.png" width="440" alt="See what blocks what" /></picture><br/>
      <sub><b>See what blocks what</b> — tracker relations and inferred edges in one graph, with a per-issue override</sub>
    </td>
  </tr>
  <tr>
    <td align="center" valign="top">
      <picture><source media="(prefers-color-scheme: dark)" srcset="https://raw.githubusercontent.com/vnovick/itervox/main/site/public/screenshots/itervox-command-palette-dark.png" /><img src="https://raw.githubusercontent.com/vnovick/itervox/main/site/public/screenshots/itervox-command-palette-light.png" width="440" alt="Command palette" /></picture><br/>
      <sub><b>Command palette</b> — Ctrl/⌘+K finds issues, actions, settings, profiles and automations</sub>
    </td>
    <td align="center" valign="top">
      <picture><source media="(prefers-color-scheme: dark)" srcset="https://raw.githubusercontent.com/vnovick/itervox/main/site/public/screenshots/itervox-new-task-dark.png" /><img src="https://raw.githubusercontent.com/vnovick/itervox/main/site/public/screenshots/itervox-new-task-light.png" width="440" alt="New task" /></picture><br/>
      <sub><b>New task</b> — a one-off task with its own instructions, no tracker issue needed</sub>
    </td>
  </tr>
  <tr>
    <td align="center" valign="top">
      <picture><source media="(prefers-color-scheme: dark)" srcset="https://raw.githubusercontent.com/vnovick/itervox/main/site/public/screenshots/itervox-sessions-dark.png" /><img src="https://raw.githubusercontent.com/vnovick/itervox/main/site/public/screenshots/itervox-sessions-light.png" width="440" alt="Sessions" /></picture><br/>
      <sub><b>Sessions</b> — every agent session, including tmux sessions you start yourself</sub>
    </td>
    <td align="center" valign="top">
      <picture><source media="(prefers-color-scheme: dark)" srcset="https://raw.githubusercontent.com/vnovick/itervox/main/site/public/screenshots/itervox-hub-dark.png" /><img src="https://raw.githubusercontent.com/vnovick/itervox/main/site/public/screenshots/itervox-hub-light.png" width="440" alt="Every project, one hub" /></picture><br/>
      <sub><b>Every project, one hub</b> — the hub lists every project on the machine and what needs you</sub>
    </td>
  </tr>
  <tr>
    <td align="center" valign="top">
      <picture><source media="(prefers-color-scheme: dark)" srcset="https://raw.githubusercontent.com/vnovick/itervox/main/site/public/screenshots/itervox-memory-dark.png" /><img src="https://raw.githubusercontent.com/vnovick/itervox/main/site/public/screenshots/itervox-memory-light.png" width="440" alt="Memory" /></picture><br/>
      <sub><b>Memory</b> — what agents learned, reviewable and editable before it is used</sub>
    </td>
    <td align="center" valign="top">
      <picture><source media="(prefers-color-scheme: dark)" srcset="https://raw.githubusercontent.com/vnovick/itervox/main/site/public/screenshots/itervox-desktop-app-dark.png" /><img src="https://raw.githubusercontent.com/vnovick/itervox/main/site/public/screenshots/itervox-desktop-app-light.png" width="440" alt="Desktop app" /></picture><br/>
      <sub><b>Desktop app</b> — your fleet from the menu bar or system tray, each dashboard in its own window</sub>
    </td>
  </tr>
</table>

### Hot-reconfigurable settings

Every setting below is live-editable from the dashboard. No daemon restart, no WORKFLOW.md hand-edit, no lost runs. Changes persist to your settings files automatically.

<table>
  <tr>
    <td align="center" valign="top">
      <picture><source media="(prefers-color-scheme: dark)" srcset="https://raw.githubusercontent.com/vnovick/itervox/main/site/public/screenshots/itervox-agent-profiles-dark.png" /><img src="https://raw.githubusercontent.com/vnovick/itervox/main/site/public/screenshots/itervox-agent-profiles-light.png" width="440" alt="Agent profiles" /></picture><br/>
      <sub><b>Agent profiles</b> — identity, instructions, backend and model per profile</sub>
    </td>
    <td align="center" valign="top">
      <picture><source media="(prefers-color-scheme: dark)" srcset="https://raw.githubusercontent.com/vnovick/itervox/main/site/public/screenshots/itervox-automations-dark.png" /><img src="https://raw.githubusercontent.com/vnovick/itervox/main/site/public/screenshots/itervox-automations-light.png" width="440" alt="Automations" /></picture><br/>
      <sub><b>Automations</b> — cron and event-driven helper runs on your own profiles, from starter templates</sub>
    </td>
  </tr>
  <tr>
    <td align="center" valign="top">
      <picture><source media="(prefers-color-scheme: dark)" srcset="https://raw.githubusercontent.com/vnovick/itervox/main/site/public/screenshots/itervox-automation-editor-dark.png" /><img src="https://raw.githubusercontent.com/vnovick/itervox/main/site/public/screenshots/itervox-automation-editor-light.png" width="440" alt="Automation editor" /></picture><br/>
      <sub><b>Automation editor</b> — trigger, filter, profile and permissions for one rule</sub>
    </td>
    <td align="center" valign="top">
      <picture><source media="(prefers-color-scheme: dark)" srcset="https://raw.githubusercontent.com/vnovick/itervox/main/site/public/screenshots/itervox-rules-dark.png" /><img src="https://raw.githubusercontent.com/vnovick/itervox/main/site/public/screenshots/itervox-rules-light.png" width="440" alt="Rules" /></picture><br/>
      <sub><b>Rules</b> — project rules every agent follows</sub>
    </td>
  </tr>
</table>

### Desktop app (macOS, Linux, Windows)

A menu-bar app (download the `.dmg` from the releases, `brew install --cask vnovick/tap/itervox-app` once a signed release has published the cask, or build it with `make desktop`) lists every project's daemon with its running agents, starts, stops and restarts them, notifies you when an agent needs input or a run fails, and opens each dashboard in a window, with no terminal needed. The same app runs in the Linux and Windows system tray (AppImage, `.deb`, MSI and setup `.exe` on the releases). A release is signed, notarized and updates itself only when it was built with the Apple signing secrets; until then the Mac build is unsigned (see [Opening an unsigned build](https://itervox.dev/guides/desktop-app/#opening-an-unsigned-build)) and new versions are installed by hand. Guide: **[itervox.dev/guides/desktop-app/](https://itervox.dev/guides/desktop-app/)**.

### View from your phone, anywhere

The dashboard runs on your machine. Reach it from your phone over LAN, SSH tunnel, Tailscale, ngrok, or self-hosted Piko. Full guide: **[itervox.dev/guides/remote-access/](https://itervox.dev/guides/remote-access/)**.

<div align="center">
  <picture><source media="(prefers-color-scheme: dark)" srcset="https://raw.githubusercontent.com/vnovick/itervox/main/site/public/screenshots/itervox-phone-dashboard-dark.png" /><img src="https://raw.githubusercontent.com/vnovick/itervox/main/site/public/screenshots/itervox-phone-dashboard-light.png" width="280" alt="Itervox dashboard on a phone" /></picture>
  <picture><source media="(prefers-color-scheme: dark)" srcset="https://raw.githubusercontent.com/vnovick/itervox/main/site/public/screenshots/itervox-hub-phone-dark.png" /><img src="https://raw.githubusercontent.com/vnovick/itervox/main/site/public/screenshots/itervox-hub-phone-light.png" width="280" alt="The hub on a phone: every project and what needs you" /></picture>
</div>

---

## Or stay in the terminal

`itervox watch` is a read-only live panel for any terminal, over SSH, in tmux or in a pipe: a status header, one lane per running issue with its latest (redacted) activity, tokens and cost, the feed's events as they happen, and every question or guardrail approval waiting for you with the exact command that answers it.

```text
itervox · 2/2 running · 0 queued · 0 retrying · 2 waiting for you · 1 waiting for a slot · 0 blocked by dependencies · 0 paused

● ENG-142    Fix the login race in the session s… coder · claude    1m05s  turn 3   12.0k tok  $0.42
    › [Bash] go test ./internal/auth/... — Running the auth tests

NEEDS YOU
  ! ENG-140    approval: Agent wants to run: `vercel --prod`
      → itervox approve ENG-140
  ? ENG-137    question: Which database should the migration target?
      → itervox reply ENG-137 "<your answer>"

EVENTS
  14:02:09 #1842 ENG-139    started (codex · reviewer)
```

`--issue ENG-142` follows one issue's full log, `--events-only` and `--json` are for scripts, and `--since` resumes the event stream where it stopped. `itervox logs -f <issue>` follows a run log, and `itervox pause|resume|dispatch|workers|reply|approve` act. Watch never reads stdin or changes the terminal mode. The full-screen terminal UI was removed in v0.3 (`--tui` now points here). See the [terminal guide](https://itervox.dev/guides/terminal/) and the [CLI reference](https://itervox.dev/cli/).

---

## Agent profiles

Define named agent profiles with their own command, backend, and operating instructions. Different issue types get different profiles — a senior reviewer for security work, a fast haiku model for typo fixes, a Codex long-horizon runner for research.

Since v0.2.0, profile content lives in **file-backed agents** under `.itervox/agents/<name>/`:

```text
.itervox/agents/
  implementer/
    SOUL.md          # compact identity — who this agent is, what it values
    INSTRUCTIONS.md  # full operating rules, checklists, Liquid template
  reviewer/
    SOUL.md
    INSTRUCTIONS.md
```

The profiles (`agent.profiles` in `.itervox/settings.jsonc`, or in the front matter of a schema `2` `WORKFLOW.md`) reference these via `agent.profiles.<name>.soul_file` and `instructions_file`. Reference issue data with `{{ issue.identifier }}`, `{{ issue.title }}`, etc. directly in `INSTRUCTIONS.md`. `.itervox/agents/**` is checked into git (the patched root `.gitignore` allows it); `.itervox/HEARTBEAT.md`, logs, and `.env` stay ignored.

**Migrating from v0.1.x:** inline `agent.profiles.<name>.prompt` is rejected by schema 2. Run `itervox init --update --workflow WORKFLOW.md` once to extract inline prompts into `INSTRUCTIONS.md`, generate starter `SOUL.md` files, patch `.gitignore`, and stamp `itervox_schema_version: 2`. The migrator writes `WORKFLOW.md.bak` next to your workflow; review the result and delete the backup when satisfied. See the [Agent Profiles guide](https://itervox.dev/guides/agent-profiles/) for full configuration.

**Rate-limit reassignment use case:** when a provider rate-limits one profile mid-run, Itervox retries the issue on a different profile — your fleet keeps moving instead of grinding to a halt.

---

## Operational files

On startup Itervox writes `.itervox/HEARTBEAT.md` and refreshes it on state changes at a bounded interval. It is a human-readable view of daemon liveness — workflow path, schema version, dashboard URL, capacity, automation queue pressure, dependency audit summary, input-required count, retry count, and last notable error. Useful for ops dashboards and "is the daemon stuck?" diagnostics. The file is gitignored as transient runtime state.

---

## Human in the Loop

Autonomous, not unsupervised. Agents do the work. You stay in control at every checkpoint.

- **AI Code Review.** Configure a `reviewer_profile` and optionally `auto_review` to dispatch a second worker for PR review. As of v0.2.0, `agent.auto_review` and `workspace.auto_clear` safely coexist — `auto_clear` now fires only on terminal tracker states, so the reviewer gets the implementer's workspace and the clear is deferred until after the reviewer also completes.
- **Agent asks for help.** When an agent needs input it pauses and posts a comment directly on the Linear or GitHub issue. Explicit `<!-- itervox:needs-input -->` remains the recommended way for prompts and skills to signal this. Itervox also catches common plain-English blocking questions like final choice or confirmation requests with a deterministic fallback detector, but that fallback is heuristic and English-oriented. If your prompts or skills use non-English wording or unusual phrasing, emit the explicit marker. Reply from the dashboard or from your tracker — the agent picks up your response and resumes automatically in the same session.
- **Automation helpers stay sandboxed by profile permissions.** If an automation should comment, move state, create follow-up issues, or auto-resume a blocked run, enable only the required `allowed_actions` on that profile. The daemon issues short-lived action grants per run instead of handing the agent your dashboard API token.
- **You merge the PR.** Agents submit PRs and post a session summary as a comment — they never merge. PR links are auto-commented on the tracker issue.

---

## Integrations

| Tracker | What you get |
|---|---|
| **Linear** | GraphQL API, automatic state transitions, project filtering, branch name hints |
| **GitHub Issues** | Issues + PRs with label-based routing, auto PR detection, PR link comments |

Full setup guides: **[Linear](https://itervox.dev/guides/linear-setup/)** · **[GitHub Issues](https://itervox.dev/guides/github-issues/)**.

**Claude Code plugin:** `/plugin marketplace add vnovick/itervox`, then `/plugin install itervox@itervox`, adds skills to set up, run and troubleshoot Itervox, and the `itervox mcp` server. Guide: **[itervox.dev/guides/claude-code-plugin/](https://itervox.dev/guides/claude-code-plugin/)**.

---

## Remote access & bearer-token auth

By default, on every bind — including loopback (`127.0.0.1`) — the dashboard and REST API require an `Authorization: Bearer <token>` header on every request. Set `ITERVOX_API_TOKEN` in the environment, or Itervox auto-generates an ephemeral token at startup and prints a dashboard URL carrying it (`?token=…`) to stderr once — only when stderr is a terminal or `ITERVOX_PRINT_TOKEN=1` (`--no-print-token` always suppresses it). Headless (systemd, containers, redirected stderr), an auto-generated token is written to `<logs-dir>/api-token` (mode 0600; default logs dir is per-project under `~/.itervox/logs`) and the log line carries only that path and a `sha256:` fingerprint. The dashboard captures the token from the URL query on first load and persists it via `sessionStorage` (or `localStorage` with the Remember checkbox). `GET /api/v1/health` is auth-exempt for load-balancer probes. For trusted, fully local setups where you accept the risk, set `server.allow_unauthenticated: true` (renamed from `allow_unauthenticated_lan`, which still parses as a deprecated alias) to bypass auth entirely — never do this on a deployment behind a reverse proxy or tunnel, since it rides on the same bearer auth. In that mode a CSRF guard still refuses state-changing requests from other origins (403 `cross_origin_forbidden`); curl and scripts are unaffected. A DNS-rebinding guard also refuses any request addressed to a host name other than `localhost`, `server.host` or one listed in `server.allowed_hosts` (403 `host_not_allowed`; IP addresses always pass), so a proxy or tunnel hostname must be listed there.

Full guide: **[itervox.dev/guides/remote-access/](https://itervox.dev/guides/remote-access/)**.

---

## SSH remote workers & Fleet Logs

Set `agent.ssh_hosts` in `WORKFLOW.md` and every agent turn runs on a remote machine over SSH. Round-robin dispatch with automatic failover to the next host on connection failure. Combine with NFS, `rsync` hooks, or per-host `git clone` to provision workspaces. Works with Docker-on-remote via `docker exec` inside a `before_run` hook.

Fleet Logs capture the full subagent tree — parent plus every spawned sub-agent, every tool call — via `CLAUDE_CODE_LOG_DIR`. Works identically whether the agent ran locally or across the SSH fleet.

```yaml
# WORKFLOW.md (SSH section)
agent:
  ssh_hosts:
    - build-worker-1.internal
    - build-worker-2.internal:2222
  dispatch_strategy: round-robin  # or: least-loaded
```

Full reference: **[itervox.dev/configuration/](https://itervox.dev/configuration/)** (`ssh_hosts`, `dispatch_strategy`) and per-profile examples in **[itervox.dev/guides/agent-profiles/](https://itervox.dev/guides/agent-profiles/)**.

---

## Lifecycle hooks

Shell scripts run at lifecycle events inside each workspace, via `bash -lc`.

| Hook | Runs | On failure |
|---|---|---|
| `after_create` | Once, right after the workspace directory is created | Fatal — aborts the run attempt |
| `before_run` | Once per worker invocation, before the first agent turn of that attempt | Fatal — aborts the run attempt |
| `after_run` | After each completed agent turn | Logged and ignored |
| `before_remove` | Before the workspace is removed (`auto_clear` or manual clear/remove) | Logged and ignored |

`before_run` is intentionally per-attempt, not per-turn, so setup hooks like `git reset --hard` do not wipe agent progress between turns. On an in-place `input_required` resume, Itervox skips `before_run`; if the workspace had to be recreated first, the normal setup hooks run again.

```yaml
hooks:
  after_create: |
    git clone git@github.com:org/repo.git .
    pnpm install --frozen-lockfile
  before_run: |
    git fetch origin
    git checkout main
    git reset --hard origin/main
  after_run: |
    git status --short
  before_remove: |
    tar -czf ../workspace-backup.tgz .
  timeout_ms: 120000
```

---

## Quick Start

```bash
# 1. Install
brew install vnovick/tap/itervox

# Optional: see it work first — fake issues, scripted agent, no keys needed
itervox demo

# 2. From your repository to a running board
cd path/to/your/project
itervox quickstart
```

`itervox quickstart` shows what it found — the tracker (Linear when `LINEAR_API_KEY` is set, GitHub when `origin` is on github.com and `gh` is logged in or `GITHUB_TOKEN` is set, otherwise local Markdown issues), the agent CLIs on your `PATH`, local model servers, CI, and your test and lint commands — and what it will write, and asks before writing anything. With local issues it adds a small demo issue and prints the command for a first run, `itervox run --issue DEMO-1 --worktree`. With Linear or GitHub it offers your `gh` token, creates missing GitHub state labels (it asks first), starts the daemon in the background and prints the dashboard URL. Either way it runs the `itervox doctor` checks and prints only what fails, with the fix. Re-running it is safe. For Linear, put `LINEAR_API_KEY=lin_api_...` in `.itervox/.env` first.

Prefer to do it by hand? `itervox init --tracker linear` (or `github`), put the key in `.itervox/.env`, run `itervox`, and read the dashboard URL from `.itervox/dashboard_url` (the scaffold uses an OS-assigned port).

<div align="center">
  <img src="https://raw.githubusercontent.com/vnovick/itervox/main/site/public/screenshots/cli-init-output.png" width="720" alt="itervox init terminal output" />
</div>

### Common commands

| Command | Description |
|---|---|
| `itervox demo` | Try Itervox in about a minute: a throwaway board with fake issues and a scripted agent, no tracker, keys or agent CLI; everything stays in a temporary directory |
| `itervox quickstart` | One command from a repository to a first run: show what it detected and will write (asks first), write or migrate `WORKFLOW.md`, set up the token and GitHub labels, run the doctor checks; then a demo issue with its `itervox run` command (local issues) or the daemon in the background |
| `itervox` | Start the orchestrator (reads `WORKFLOW.md` in the current directory) |
| `itervox run --issue <id>` | Run one issue and exit, for CI: agent turns, reviewers, push, PR, issue comment; exit codes 0 / 2 failed / 3 needs input / 4 budget / 5 config. A GitHub Action wraps it (`uses: vnovick/itervox/action@<ref>`); see [Running in CI](site/src/content/docs/guides/ci.mdx) |
| `itervox init --tracker <linear\|github>` | Scaffold a `WORKFLOW.md` from your repo metadata |
| `itervox init --template <name>` | Starter template: `minimal` (one implementer), `full` (four profiles, auto-review chain, common automations), `rate-limit-fallback` (backend fallback plus a `rate_limited` switch), `pr-review` (PR reviewer automations), `daily-qa` (daily cron QA). Without it, the standard four-profile scaffold. See the [CLI reference](site/src/content/docs/cli.mdx#starter-templates) |
| `itervox init --update --workflow WORKFLOW.md` | Migrate a v0.1.x workflow to schema 2 (writes `WORKFLOW.md.bak`) |
| `itervox doctor` | Preflight: validate `WORKFLOW.md`, report binary-resolution drift, list built-in profiles, surface any `.itervox/STARTUP_ERROR.md`, and on a GitHub tracker list missing state labels (`--fix` creates them) |
| `itervox status [--all] [--json]` | List running daemons for this project (`--all`: every daemon on the host); `--json` prints path, pid, URL, version, start time and token posture per daemon for supervisors such as the macOS app |
| `itervox stop` | Gracefully stop a running daemon (signals only a daemon holding the project's pid lock; `--legacy` for pre-v0.2.1 daemons) |
| `itervox action <subcommand>` | Daemon-backed agent actions: `comment`, `comment-pr`, `merge-pr`, `create-issue`, `move-state`, `provide-input` |
| `itervox clear [IDENTIFIER…]` | Remove workspace directories (all, or specific issues) |
| `itervox --version` | Print version, commit, and build date |
| `itervox help` | Show all commands and run-mode flags |

Full CLI reference: **[itervox.dev/cli/](https://itervox.dev/cli/)**.

---

## WORKFLOW.md at a glance

One file per project. YAML front matter plus a Liquid prompt template.

```markdown
---
itervox_schema_version: 2

tracker:
  kind: linear                     # or: github
  api_key: $LINEAR_API_KEY
  project_slug: your-project-slug
  active_states: ["Todo", "In Progress"]
  completion_state: "In Review"

agent:
  command: claude --model claude-opus-4-6
  max_concurrent_agents: 5
  max_turns: 20
  profiles:
    code-reviewer:
      command: claude --model claude-opus-4-6
      soul_file: .itervox/agents/code-reviewer/SOUL.md
      instructions_file: .itervox/agents/code-reviewer/INSTRUCTIONS.md

workspace:
  root: ~/.itervox/workspaces
  auto_clear: true

server:
  port: 8090
---

You are working on {{ issue.identifier }} — {{ issue.title }}.

{{ issue.description }}

Implement the change, run tests, and open a PR.
```

Profile content lives in companion files. For the `code-reviewer` profile above:

```markdown
# .itervox/agents/code-reviewer/SOUL.md
You are a senior code reviewer.
```

```markdown
# .itervox/agents/code-reviewer/INSTRUCTIONS.md
## Workflow
- Focus on correctness and test coverage.
- Flag race conditions, missing error handling, and security issues.
- Group findings by severity (Critical / Important / Minor).
```

`itervox init` scaffolds these files automatically. `.itervox/agents/**` is committable to git; runtime files like `.itervox/.env` and `.itervox/HEARTBEAT.md` stay ignored.

The prompt template has access to `issue.*` fields (`identifier`, `title`, `description`, `state`, `priority`, `labels`, `blocked_by`, …) and the `attempt` counter on retries.

Full field reference: **[itervox.dev/configuration/](https://itervox.dev/configuration/)**.

`workspace.auto_clear: true` was redefined in v0.2.0 to fire only when the issue reaches a terminal tracker state (`completion_state` after success, or `failed_state` after retries are exhausted). The workspace persists across retries, input-required pauses, and pipeline mid-states — so chained profiles can share `.itervox/handoff/` files on the same branch, and `auto_clear` now safely coexists with `agent.auto_review` (the clear is deferred until the reviewer also completes).

---

## Architecture

Itervox is a single static Go binary that runs a continuous orchestration loop.

```
  WORKFLOW.md ──▶ Orchestrator (single-goroutine state machine)
                    │
                    ├─ every poll_interval_ms:
                    │    reconcile running sessions · fetch candidate issues
                    │    render Liquid prompt · spawn claude / codex subprocess
                    │
                    └─ per-issue worker goroutines stream stream-json events
                       back into the event loop. No locks on the hot path.
```

**Key design decisions:**

- **Single-goroutine state machine.** All orchestrator state mutations happen in one goroutine. Workers communicate back via a buffered event channel — no locks on the hot path.
- **New subprocess per turn.** Claude Code uses `--resume <session-id>` for continuity instead of a persistent app-server process. Conversation history lives server-side.
- **Isolated workspaces.** Each issue gets its own directory under `workspace.root`. Path containment is enforced via `filepath.EvalSymlinks` before every launch — symlink escapes are rejected at runtime.
- **Live config reload.** `WORKFLOW.md` is watched with a 1-second content-hash poller. Config changes hot-reload without restarting in-flight sessions.
- **Embedded dashboard.** The Vite/React bundle is embedded into the Go binary. No sidecar process, no Docker.

### Security posture

Itervox is designed for **high-trust local environments**:

- Claude runs with `--dangerously-skip-permissions`. Only run against code you trust.
- API tokens are never logged. Use `$ENV_VAR` references in config; values are resolved at runtime.
- The HTTP server binds `127.0.0.1` by default. Optional shared-token API auth for remote access.
- Hook scripts run with full shell access in the workspace directory. Treat them as trusted code.
- SSH workers use standard host key verification via `~/.ssh/known_hosts`.

### Platform support

| Surface | macOS | Linux | Windows |
|---|---|---|---|
| Orchestrator + web dashboard | Supported | Supported | Supported (native x64 and Arm64; `itervox demo` smoke-tested in CI) |
| Terminal commands (`itervox watch`, quick actions) | Supported | Supported | Builds; not CI-tested |
| Local agent execution | Supported | Supported | Supported (hooks need Git Bash) |
| SSH worker hosts | Supported | Supported | Builds; not CI-tested (the remote host runs Linux or macOS) |
| tmux control in the Sessions panel | Supported | Supported | Not available |

The Windows daemon ships as a zip in each release. Hooks run under Git for Windows' bash; tmux control and the "is this hand-started session still running" check are Linux and macOS only. See [Running on Windows](https://itervox.dev/guides/windows/).

---

## Contributing

See [CONTRIBUTING.md](CONTRIBUTING.md) for the dev loop, the `make` targets, the web dashboard HMR workflow, the QA lanes, and the pre-commit hook policy. The project uses `make verify` as the main CI-equivalent gate (fmt, vet, lint, Go tests with `-race`, web coverage/build, `web-spelling`, `size-budget`, and `no-os-exit`), with `make qa-current` covering the current-functionality Playwright baseline. Every commit must be signed off (`git commit -s`), and first-time external contributors sign the [CLA](CLA.md) by commenting on their pull request; see [CONTRIBUTING.md](CONTRIBUTING.md#developer-certificate-of-origin-dco). Before tagging a release, run `make release-check` after committing release changes; it adds `govulncheck`, `goreleaser check`, and the GoReleaser hook dirty-worktree guard.

Bug reports, feature requests, and PRs are welcome. Join the [Discord](https://discord.gg/ATU5n3yZNX) to show your `WORKFLOW.md`, ask questions, or propose ideas.

---

## Sponsor

If Itervox saves you time, please consider sponsoring development: **[github.com/sponsors/vnovick](https://github.com/sponsors/vnovick)**. Sponsorships fund new agent backends, tracker integrations, and operator tooling.

---

## License

Apache 2.0. See [LICENSE](LICENSE).

Contributions are accepted under the [Developer Certificate of Origin](DCO) (sign off every commit with `git commit -s`) and, for external contributors, the [Contributor License Agreement](CLA.md) ([corporate version](CLA-CORPORATE.md)). The CLA is a license grant, not a copyright assignment: you keep your copyright, and the project owner may also distribute contributions under licenses other than Apache 2.0.
