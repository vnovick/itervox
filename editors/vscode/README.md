# Itervox Crew for VS Code and Cursor

Your Itervox agents in the editor. The status bar shows how many are working
and how many wait on you. When an agent asks a question or waits for an
approval, a notification says so, and you answer it right there. **Itervox:
Show the crew** opens the crew Floor, the Floor of the dashboard's
[crew mode](https://itervox.dev/guides/crew-mode/), in a panel beside the code.

## Who needs you

The status bar item reads `3 working` while nobody waits on you. When someone
does, it turns to the warning colour and reads `1 needs you · 3 working`;
hover it to see who and on what, click it to answer.

Each new request gets a notification, and so does what was already waiting
when the editor opened. More than three at once get one notification
together.

| The agent waits on | Answers |
| --- | --- |
| A question | **Reply…** opens a box for your answer; the agent resumes with it. |
| An approval (a guardrail command such as `terraform apply`) | **Approve…** asks again in a dialog that shows the command; the held command then runs once. **Reject** refuses it. |
| A push held because it changes pipeline files | **Approve…** lets the push through (its pull request stays yours to merge); **Reject** refuses it. |

**Open** shows the issue on the dashboard. **Itervox: Show who needs you**
lists every waiting request, and clicking a person at the help desk on the
Floor offers the same answers.

Answers are the dashboard's own (`POST /api/v1/issues/{identifier}/provide-input`),
with two safeguards:

- Before an answer is sent, the extension reads the daemon's list again and
  sends it only if the issue still waits on the same request. A reply typed
  for a question never reaches an approval that took its place.
- Typed text never goes to an approval: the daemon approves a reply whose
  first word is `ok`, `yes` or `approve`. Approvals get only the Approve and
  Reject buttons.

Answering needs an operator token (below). With a viewer token, the alerts
show with **Open** only. Text from agents and the tracker is shown as plain
text, never as a link.

## The Floor

| Room | Who is there |
| --- | --- |
| **Local** | Runs on this machine, a desk per slot. |
| **Remote // host** | Runs on an SSH worker host, a room per host (up to three). |
| **Help desk** | Agents waiting on you: a question, or a held guardrail approval (the agent holds a ticket). |
| **Lobby** | Issues waiting to retry (holding a striped page when the last run failed) and paused issues. |

A worker and the reviewer after it are two people. When something happens,
the Floor plays it once: sparks and a "!" for a failed run, a stamp for a
review verdict, fireworks over the city for a merged pull request, a "?" for
a question, a ticket for a held approval, and the baton, where a finished
worker hands its page to the reviewer coming in. Events older than ten
seconds play nothing, and opening the panel replays nothing.

Click a person to open their issue on the dashboard in your browser
(`<dashboard>/?issue=<identifier>`), or, at the help desk, to answer them.
**Open dashboard** opens the dashboard. The Floor's bubbles are icons only.

## Use it

1. Start `itervox` in your project (the folder that holds `WORKFLOW.md`). The
   daemon writes its address to `.itervox/dashboard_url`.
2. Open that folder in VS Code or Cursor. The extension starts in a folder
   with `WORKFLOW.md` or `.itervox/dashboard_url`; the status bar item
   appears once the daemon answers.
3. Run **Itervox: Show the crew** from the command palette to open the Floor
   beside the editor.

The extension uses the first workspace folder that has
`.itervox/dashboard_url`. In the background it reads the daemon's summary
(`GET /api/v1/summary`, a few hundred bytes) every 5 seconds; an idle daemon
answers that it has not changed. The panel reads the daemon every 2 seconds
while it is visible, and nothing while it is hidden. When there is no daemon,
or the daemon refuses the token, the status bar and the panel say so and
what to do.

The extension runs only in a trusted workspace: it sends your token to the
address the workspace's `.itervox/dashboard_url` names.

## The access token

A daemon asks for a token unless it runs with `server.allow_unauthenticated`.
In the project folder, create one:

```bash
itervox token create --name vscode --scope viewer     # watch only
itervox token create --name vscode --scope operator   # also reply, approve and reject
```

It prints the token once. Run **Itervox: Set access token** and paste it. The
token is kept in the editor's secret storage, one per workspace folder; set an
empty value to remove it.

Without a stored token the extension uses `ITERVOX_API_TOKEN` from the
editor's environment, then `ITERVOX_API_TOKEN=` in `.itervox/.env`, the first
two places the `itervox` terminal commands look. The token goes to the daemon
only, in the `Authorization` header; the panel's page never sees it.

## Settings

| Setting | Default | What it does |
| --- | --- | --- |
| `itervox.crew.statusBar` | on | The status bar item. |
| `itervox.crew.notifications` | on | A notification for each new question or approval. |

With both off, nothing is read in the background.

## Install

There is no Marketplace release yet: build a `.vsix` (below) and install it.

- **VS Code:** `code --install-extension itervox-crew-0.1.0.vsix`, or run
  **Extensions: Install from VSIX...** from the command palette.
- **Cursor:** run **Extensions: Install from VSIX...** from the command
  palette and pick the same file.

## Build and test

The panel draws with `<itervox-floor>` from `web/packages/pixel-crew`, so
build that first:

```bash
cd web && pnpm install --frozen-lockfile && pnpm build:pixel-crew
cd ../editors/vscode && pnpm install --frozen-lockfile
pnpm build           # src/ to out/, the type check against <itervox-floor>, media/itervox-floor.js
pnpm test            # the build, then the unit tests (Node's test runner)
pnpm check:webview   # the panel's page in Chromium (needs Playwright)
pnpm check:daemon    # reply, approve and reject against a real itervox (needs `make build`)
```

`pnpm check:webview` renders the page the extension makes, with its
Content-Security-Policy, in Playwright's Chromium (the `playwright` package,
or `@playwright/test` from `web/`), and checks that the Floor draws, follows
the theme, plays cues and reports clicks, with no console errors.

`pnpm check:daemon` starts the `itervox` binary (`ITERVOX_BIN`, else the
repository root's, from `make build`) in a temporary project with the memory
tracker and a stand-in `claude` that asks a question or runs
`terraform apply`, which the guardrails hold for approval. With the
extension's own code, it replies with a viewer token (refused) and an
operator token, approves one command and rejects another, and checks what
the guardrail shim did. No real agent, tracker or model is used.

To package:

```bash
npx @vscode/vsce package --no-dependencies
```

CI does all of this (`.github/workflows/vscode-extension.yml`) for changes to
the extension, to `web/packages/pixel-crew` or to the daemon files it reads,
and keeps the `.vsix` as the run's artifact.

## Publishing

The `publisher` in `package.json` is `itervox`. Publishing to the VS Code
Marketplace or Open VSX needs a publisher of that name, created by the
project's owner on each; nothing in this repository publishes.

## How it works

- `src/discovery.ts`: the daemon's address and the token.
- `src/watcher.ts`: `GET /api/v1/summary` every 5 s with its ETag, and
  `GET /api/v1/whoami` once per token for its scope.
- `src/needsYou.ts`: which requests are new, the status bar's text, what a
  notification says and which answers each request gets.
- `src/answer.ts`: an answer, sent only after `GET /api/v1/state` shows the
  same request still waiting.
- `src/alerts.ts`: the status bar item, the notifications, the quick picks
  and the dialogs.
- `src/poller.ts`: `GET /api/v1/state` every 2 s while the panel is visible,
  and `GET /api/v1/feed?since=<seq>` when the snapshot's `feedSeq` moves (it
  starts at the head). Runs in the extension host, never in the page.
- `src/floorInput.ts` and `src/cues.ts`: the snapshot as the Floor's input,
  and feed events as cues; ports of the dashboard's
  (`web/src/components/itervox/pixel/floorInput.ts`, `choreographer.ts`).
- `src/webview.ts` and `media/`: the page. It loads only the extension's own
  files (`default-src 'none'`, scripts only with the page's nonce, no inline
  styles) and talks to the extension host by messages.
- `contract/`: the build fails when what the extension sends stops fitting
  `<itervox-floor>`'s types.
