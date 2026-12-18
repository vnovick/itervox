# Itervox Crew for VS Code and Cursor

Your Itervox agents in the editor. The status bar shows how many are working,
how many wait on you and how many issues wait for your review. When an agent
asks a question or waits for an approval, a notification says so, and you
answer it right there. Finished work opens as diffs in your own checkout:
comment on the lines and send the review to the agent. **Itervox: Show the
crew** opens the crew Floor, the Floor of the dashboard's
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

## Review in your editor

The **Itervox** side bar (the person in the activity bar) has two lists:

- **Ready for review**: the issues whose agent is done, newest first, each
  with its size (`+120 −8`) and the comments in your draft. Expand one for
  the files its branch changes: A, M, D or R, the path, the lines added and
  removed. Click a file to open it side by side, the base on the left and the
  branch on the right.
- **Waiting on you**: who waits on you, as in the status bar; click one to
  answer.

An issue is **ready for review** when no agent is on it (no run is live, and
it is not waiting to retry, waiting on you or resuming; a paused issue
counts), its newest pull request, when the daemon knows one, is not merged,
closed or reverted, and either:

- it is in the tracker's completion state (`tracker.completion_state`, the
  dashboard's "Ready for review"), or
- its newest run left a pull request that is still open, and the issue is in
  no other terminal state.

The diffs come from git in your own checkout, the folder that holds
`.itervox/dashboard_url`. The extension fetches the issue's branch from the
remote (`origin`, else the checkout's only remote). That is the branch the
daemon's worker uses: the tracker's branch name, else
`itervox/<identifier>`. It compares the branch with where it left its base:
the base the daemon diffs the issue against (the pull request's base, a
stacked issue's blocker branch), else the remote's default branch. So the
branch must be pushed. One that is not on the remote yet says so; the app's
or the dashboard's review window shows the agent's worktree instead.

Comment on the lines the diff shows: the changed lines and the three around
them, on either side, as on GitHub. The comments are kept as a draft per issue
in the workspace until you send or discard them, and they show again when the
diff opens.

**Send review to agent** (on the issue, or in the diff's title bar) lists the
draft's comments, all checked, and what you type is the overall note. Below
them, **Move to** the first active state (when no run is live and the issue
is not in an active state) and **Also post on the PR** (when there is one),
both checked. It is the dashboard's review draft
(`POST /api/v1/issues/{identifier}/review-continue`): a live run gets the
review as one message; otherwise a new run continues on the issue's branch
with your review. The comments sent leave the draft; the ones you unchecked
stay. Sending needs an operator token. With a viewer token the lists and the
diffs work, and **Send** says which token it needs.

**Check out branch** fetches the branch and switches to it, as a local branch
that tracks the remote one (brought up to the remote's commit when it is
behind and has nothing of its own). With uncommitted changes to tracked files
it does nothing and says so: it never stashes, resets or discards anything.
**Discard review** removes the draft. **Open pull request** opens it in the
browser.

There are four ways in:

- **Itervox: Review an issue**: pick one; its files show and its first diff
  opens.
- A link: `vscode://itervox.itervox-crew/review?issue=<identifier>`
  (`cursor://` in Cursor) opens that issue's review, ready or not.
- A notification when an issue becomes ready, once per change:
  `ENG-42 is ready for your review: Add CSV export · 3 files, +120 −8`, with
  **Review** and **Open pull request**. What was ready when the editor opened
  is listed, not announced.
- The Floor: whoever has work waiting for your review stands at the help desk
  holding a page. Click them for **Review changes**, **Open pull request**,
  **Check out branch** and **Open on the dashboard**.

## The Floor

| Room | Who is there |
| --- | --- |
| **Local** | Runs on this machine, a desk per slot. |
| **Remote // host** | Runs on an SSH worker host, a room per host (up to three). |
| **Help desk** | Agents waiting on you: a question, or a held guardrail approval (the agent holds a ticket). Beside them, holding a page, whoever has work that waits for your review. |
| **Lobby** | Issues waiting to retry (holding a striped page when the last run failed) and paused issues. |

A worker and the reviewer after it are two people. When something happens,
the Floor plays it once: sparks and a "!" for a failed run, a stamp for a
review verdict, fireworks over the city for a merged pull request, a "?" for
a question, a ticket for a held approval, and the baton, where a finished
worker hands its page to the reviewer coming in. Events older than ten
seconds play nothing, and opening the panel replays nothing.

Click a person to open their issue on the dashboard in your browser
(`<dashboard>/?issue=<identifier>`); at the help desk, to answer them, or,
holding a page, for their review. **Open dashboard** opens the dashboard. The
Floor's bubbles are icons only.

The Floor is also the **Crew** view in the bottom panel, next to the
terminal: the same page, read only while it can be seen.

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
answers that it has not changed. For the review list it reads the state
(`GET /api/v1/state`) when the summary changes and once a minute, and the
issue list (`GET /api/v1/issues`, which asks the tracker) only when a run
starts or stops, retries, waits or leaves a pull request, or every five
minutes. The panel reads the daemon every 2 seconds while it is visible, and
nothing while it is hidden. When there is no daemon, or the daemon refuses
the token, the status bar, the views and the panel say so and what to do.

The extension runs only in a trusted workspace: it sends your token to the
address the workspace's `.itervox/dashboard_url` names, and it runs git in
the workspace.

## The access token

A daemon asks for a token unless it runs with `server.allow_unauthenticated`.
In the project folder, create one:

```bash
itervox token create --name vscode --scope viewer     # watch, and read the diffs
itervox token create --name vscode --scope operator   # also reply, approve, reject and send reviews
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
| `itervox.crew.statusBar` | on | The status bar item: `1 needs you · 2 to review · 3 working` (`2 to review · 3 working` while only reviews wait), drawn as a warning while someone waits on you. |
| `itervox.crew.notifications` | on | A notification for each new question or approval, and for each issue that becomes ready for review. |

With both off, nothing is read in the background, except while the side
bar's views or a Floor are open.

## Commands

| Command | What it does |
| --- | --- |
| **Itervox: Show the crew** | The Floor in a panel beside the editor. |
| **Itervox: Show who needs you** | Every request waiting on you; pick one to answer it. |
| **Itervox: Review an issue** | Pick an issue ready for review: its files show and its first diff opens. |
| **Itervox: Send review to agent** | The draft's comments and a note to the issue's agent (operator token). |
| **Itervox: Check out branch** | The issue's branch as a local branch tracking the remote one; never with uncommitted changes. |
| **Itervox: Discard review** | Removes the issue's draft; nothing is sent. |
| **Itervox: Open pull request** | The issue's pull request in the browser. |
| **Itervox: Refresh the review list** | Reads the list again, and each branch when it is next looked at. |
| **Itervox: Set access token** | Stores the token for the workspace folder (empty: removes it). |

The issue commands act on the issue they are run from (the Ready for review
view, the diff's title bar); from the command palette they ask which.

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
pnpm check:review    # review against real git and a fake daemon
```

`pnpm check:webview` renders the page the extension makes, with its
Content-Security-Policy, in Playwright's Chromium (the `playwright` package,
or `@playwright/test` from `web/`), and checks that the Floor draws, follows
the theme, plays cues and reports clicks, with no console errors, and that
work ready for review stands at the help desk holding its page.

`pnpm check:daemon` starts the `itervox` binary (`ITERVOX_BIN`, else the
repository root's, from `make build`) in a temporary project with the memory
tracker and a stand-in `claude` that asks a question or runs
`terraform apply`, which the guardrails hold for approval. With the
extension's own code, it replies with a viewer token (refused) and an
operator token, approves one command and rejects another, and checks what
the guardrail shim did. Then it checks that the finished issues are ready
for review, and sends a review with a viewer token (refused) and an operator
token. No real agent, tracker or model is used.

`pnpm check:review` makes a bare `origin` with a base branch and an agent's
branch (an added, a modified, a deleted, a renamed and a binary file, paths
with spaces), clones it as your checkout and serves a fake daemon. With the
extension's own code it checks the readiness rule, the changed files and
their counts against the merge base, both sides of each diff, the comments'
quotes and the review sent, a branch that is not pushed, and check out
(refused with an uncommitted change, then a new tracking branch).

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
  styles) and talks to the extension host by messages. `src/floorView.ts`
  puts it in the editor panel and in the bottom panel's Crew view.
- `src/readiness.ts`: which issues are ready for review, and the branch the
  daemon's worker uses (a port of `workspace.ResolveWorktreeBranch`).
  `src/reviewWatcher.ts` reads the list; `src/reviewList.ts` adds the issues
  opened by hand or with a draft, and loads each one's changes.
- `src/git.ts`: git in your checkout, with `execFile` and an args array,
  never a shell; the variables that point git at another repository
  removed; no terminal prompts. A branch name from the daemon reaches git
  only after `git check-ref-format --branch` printed it back unchanged, and
  never when it starts with `-`; paths are literal pathspecs. `src/changes.ts`
  fetches a branch and compares it with its merge base, and checks it out.
- `src/review.ts`: the draft (in the workspace's storage), the request
  (`POST /api/v1/issues/{identifier}/review-continue`, the dashboard's
  fields), the daemon's answers, and the diff documents' URIs
  (`itervox-review:`). `src/reviewComments.ts` is the comment controller,
  `src/reviewTree.ts` the side bar's views, and `src/reviews.ts` the
  commands, the diffs, the link and the notifications.
- `contract/`: the build fails when what the extension sends stops fitting
  `<itervox-floor>`'s types.
