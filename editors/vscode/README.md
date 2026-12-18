# Itervox Crew for VS Code and Cursor

The crew Floor of the open project, in an editor panel. Every agent the
project's Itervox daemon runs is a pixel person: at a desk while it works, at
the help desk while it waits on you, in the lobby while it waits its turn.
It is the Floor of the dashboard's [crew mode](https://itervox.dev/guides/crew-mode/),
and it only watches: nothing in the panel changes what Itervox does.

## What it shows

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
(`<dashboard>/?issue=<identifier>`). **Open dashboard** opens the dashboard.

Bubbles are icons only: the panel never shows agent output or the text of a
question.

## Use it

1. Start `itervox` in your project (the folder that holds `WORKFLOW.md`). The
   daemon writes its address to `.itervox/dashboard_url`.
2. Open that folder in VS Code or Cursor.
3. Run **Itervox: Show the crew** from the command palette. The panel opens
   beside the editor.

The panel uses the first workspace folder that has `.itervox/dashboard_url`.
While it is visible it asks the daemon every 2 seconds; while it is hidden it
asks nothing. When there is no daemon, or the daemon refuses the token, the
panel says so and what to do.

The extension runs only in a trusted workspace: it sends your token to the
address the workspace's `.itervox/dashboard_url` names.

## The access token

A daemon asks for a token unless it runs with `server.allow_unauthenticated`.
A viewer token is enough, and can change nothing. In the project folder:

```bash
itervox token create --name vscode --scope viewer
```

It prints the token once. Run **Itervox: Set access token** and paste it. The
token is kept in the editor's secret storage, one per workspace folder; set an
empty value to remove it.

Without a stored token the panel uses `ITERVOX_API_TOKEN` from the editor's
environment, then `ITERVOX_API_TOKEN=` in `.itervox/.env`, the first two
places the `itervox` terminal commands look. The token goes to the daemon
only, in the `Authorization` header; the panel's page never sees it.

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
```

`pnpm check:webview` renders the page the extension makes, with its
Content-Security-Policy, in Playwright's Chromium (the `playwright` package,
or `@playwright/test` from `web/`), and checks that the Floor draws, follows
the theme, plays cues and reports clicks, with no console errors.

To package:

```bash
npx @vscode/vsce package --no-dependencies
```

CI does all of this (`.github/workflows/vscode-extension.yml`) for changes to
the extension or to `web/packages/pixel-crew`, and keeps the `.vsix` as the
run's artifact.

## Publishing

The `publisher` in `package.json` is `itervox`. Publishing to the VS Code
Marketplace or Open VSX needs a publisher of that name, created by the
project's owner on each; nothing in this repository publishes.

## How it works

- `src/discovery.ts`: the daemon's address and the token.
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
