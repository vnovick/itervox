# Itervox Crew for VS Code and Cursor

Your Itervox agents in the editor. It finds the `itervox` daemons running on
your machine and connects on its own. The status bar shows how many agents
are working, how many wait on you and how many issues wait for your review.
When an agent asks a question or waits for an approval, a notification says
so, and you answer it right there. Finished work opens as diffs in your own
checkout, or in the worktree the agent worked in: comment on the lines and
send the review to the agent. The **Projects** view lists every project on
the machine, like the hub, and opens any of them in a window of its own.
**Itervox: Show the crew** opens the crew Floor, the Floor of the dashboard's
[crew mode](https://itervox.dev/guides/crew-mode/), in a panel beside the code.
The guide [Use Itervox in VS Code and Cursor](https://itervox.dev/guides/editor/)
walks through all of it with screenshots.

## Connects on its own

Every `itervox` daemon lists itself in `~/.itervox/daemons/` while it runs
(the registry `itervox status` reads). The extension finds the daemon for
the folder you have open there: the one whose project folder (the folder
that holds `WORKFLOW.md`) is your folder or holds it, else the one whose
`workspace.root` holds it, when your folder is an issue's worktree. An entry
counts only while its process runs as you, and only once the daemon
answers its health check as that process: itervox answers with its pid and
start time, which must be the entry's. An entry left behind by a daemon
that was killed is skipped, and nothing (no token above all) is sent to
another program that listens at its address since. The hub (`hub.lock`) is
checked the same way before the hub token goes to it. A daemon older than
that answer is taken on its process alone; one whose entry names a
`workspace_root` is not that old, so a health answer without its pid and
start time is not taken from it. A folder with `.itervox/dashboard_url`
works as before.

The token comes from, in order:

1. the one stored for the folder with **Itervox: Set access token**;
2. where the daemon's own token comes from: one it generated is read from
   the file it wrote it to (`<logs folder>/api-token`, only when that is a
   small file of yours in the daemon's logs folder); one it was started with
   (`ITERVOX_API_TOKEN`) is taken from the editor's environment, then from
   the project's `.itervox/.env`;
3. the hub, once you connected the editor to it (below): the project is then
   reached through the hub;
4. none, for a daemon that needs none (`server.allow_unauthenticated`).

A daemon started by the Itervox app keeps its token to itself: the status
bar says so and offers **Connect to the hub** or **Set access token**. Hover
the status bar item to see which project the window is connected to and
where its token came from (never the token).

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

## Projects

The **Projects** view, at the top of the Itervox side bar, lists every
project running on this machine, as the hub's project switcher does: its
name, how its agents are (`2 running · 1 needs you`), and **this window**
on the one this window is on. Hover a row for its folder and address.

- **Open project** opens its folder in a new window (VS Code brings forward
  a window already on it); the `itervox.crew.openProjectIn` setting opens it
  in this one instead. The new window connects to the project's daemon with
  no prompt.
- **Open dashboard** opens its dashboard in the browser.
- **Refresh** reads the list again; while the view is visible it is read
  every 10 seconds, and never while it is hidden.

While a hub serves on the machine, the first row offers **Connect to the
hub**. After a dialog that shows the command it runs, the extension runs
`itervox token create --hub --name itervox-vscode --scope operator` (the
binary of the daemon that serves the hub, else the `itervox.crew.itervoxPath`
setting, else `itervox` on your `PATH`; with `execFile`, never a shell),
checks that the hub takes the token, and keeps it in the editor's secret
storage. It goes to the hub only. Then the list comes from the hub, and a
project whose token the editor cannot read is reached through it. Nothing
runs without your yes. **Itervox: Disconnect from the hub** forgets the
token; `itervox token list --hub` and `itervox token revoke --hub <id>`
take it back.

With no daemon running, the view says how to start one.

## Review in your editor

The **Itervox** side bar (the person in the activity bar) also has two lists:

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
branch must be pushed. One that is not on the remote yet says so; **Open
worktree** (below) reviews it where its agent worked when that worktree is on
this machine, and the app's or the dashboard's review window shows it
otherwise.

Comment on the lines the diff shows: the changed lines and the three around
them, on either side, as on GitHub. The comments are kept as a draft per issue
in the workspace until you send or discard them, and they show again when the
diff opens.

**Send review to agent** (on the issue, or in the diff's title bar) lists the
draft's comments, all checked, and what you type is the overall note. Below
them, **Move to** the first active state (when no run is live and the issue
is not in an active state) and **Also post on the PR** (when there is one),
both checked (in a worktree window, **Also post on the PR** is not). The
daemon posts the comments at the pull request's head commit, so a comment
written in a worktree goes there only when its file had no lines that were
not committed and that commit is the pull request's head; one on a new file
git does not track never does. Such a comment is marked *agent only* with
the reason, and the review is not sent with it and **Also post on the PR**
both checked. It is the dashboard's review draft
(`POST /api/v1/issues/{identifier}/review-continue`): a live run gets the
review as one message; otherwise a new run continues on the issue's branch
with your review. The comments sent leave the draft; the ones you unchecked
stay. Sending needs an operator token. With a viewer token the lists and the
diffs work, and **Send** says which token it needs.

**Open worktree** opens the folder the issue's agent worked in, when the
daemon names one on this machine (its diff's `worktreePath`): in a new
window by default, or in this one with the `itervox.crew.openWorktreeIn`
setting. The folder must be a git checkout, and neither the project folder,
your home folder nor the root of the disk. While an agent still works on
the issue, a dialog asks first. When the daemon does not answer (a
timeout, say), it says so and opens nothing; what it knew of the worktree
stays. The new window connects to the same daemon with no prompt (the
window that opened it hands over the daemon's project and the folder whose
stored token it uses, which may go to that project's daemon only, at
whatever address it has; never the token; kept a week at most, and dropped
once the new window finds its daemon on its own) and opens the issue's
review at once. There the changes are read in the worktree itself: the
working tree against its merge base, uncommitted and new files included,
nothing fetched; the right side of each diff is the file itself, which you
can edit, and its changed lines take comments in any editor. New files are
read as the daemon reads them: a link, a FIFO or another special file is
listed but never read or opened, a file over 1 MiB is not counted, and only
the first 200 new files are listed (the list says how many more there
are). Itervox may remove the worktree when the issue is done
(`workspace.auto_clear`): commit and push what you want to keep. When a
window is already open on the worktree, VS Code brings it forward and the
review opens there (the handoff may reach that window a moment after the
focus does: it looks for it for a few seconds). An issue whose branch is
not pushed yet, but whose worktree is on this machine, says so in the list
and offers the worktree.

**Check out branch** fetches the branch and switches to it, as a local branch
that tracks the remote one (brought up to the remote's commit when it is
behind and has nothing of its own). With uncommitted changes to tracked files
it does nothing and says so: it never stashes, resets or discards anything.
It is there when the issue has no worktree on this machine (cleared, or run
on an SSH worker). A worktree window checks out no branch: not in its
worktree, and not in the project folder, which may be open in another
window with unsaved work. It says which folder, and offers the issue's
worktree or the project instead. **Discard review** removes the draft. **Open pull
request** opens it in the browser.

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
  **Open worktree** (when it has one here), **Check out branch** (not in a
  worktree window) and **Open on the dashboard**.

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

1. Start `itervox` in your project (the folder that holds `WORKFLOW.md`).
2. Open that folder, or a folder inside it, in VS Code or Cursor; or pick the
   project in the Itervox side bar's **Projects** view. The status bar item
   appears once the daemon answers. In a window on something that is not an
   itervox project, it stays away.
3. Run **Itervox: Show the crew** from the command palette to open the Floor
   beside the editor.

The extension uses the first workspace folder that has a daemon. In the
background it reads the daemon's summary
(`GET /api/v1/summary`, a few hundred bytes) every 5 seconds; an idle daemon
answers that it has not changed. For the review list it reads the state
(`GET /api/v1/state`) when the summary changes and once a minute, and the
issue list (`GET /api/v1/issues`, which asks the tracker) only when a run
starts or stops, retries, waits or leaves a pull request, or every five
minutes. The panel reads the daemon every 2 seconds while it is visible, and
nothing while it is hidden. When there is no daemon, or the daemon refuses
the token, the status bar, the views and the panel say so and what to do.

The extension runs only in a trusted workspace: it sends your token to the
address the daemon registry or the workspace's `.itervox/dashboard_url`
names, runs git in the workspace, and runs `itervox` to make a hub token
when you ask it to. A token read from a file goes only to the daemon of the
registry entry (or the folder) it was found for.

## The access token

A daemon asks for a token unless it runs with `server.allow_unauthenticated`.
In the project folder, create one:

```bash
itervox token create --name vscode --scope viewer     # watch, and read the diffs
itervox token create --name vscode --scope operator   # also reply, approve, reject and send reviews
```

It prints the token once. Run **Itervox: Set access token** and paste it. The
token is kept in the editor's secret storage, one per workspace folder; set an
empty value to remove it. You need this only for a daemon whose token the
extension cannot find on its own (above), or to answer agents with a token
of your own.

The token goes to the daemon only, in the `Authorization` header; the panel's
page never sees it, and it is never logged or shown.

## Settings

| Setting | Default | What it does |
| --- | --- | --- |
| `itervox.crew.statusBar` | on | The status bar item: `1 needs you · 2 to review · 3 working` (`2 to review · 3 working` while only reviews wait), drawn as a warning while someone waits on you. |
| `itervox.crew.notifications` | on | A notification for each new question or approval, and for each issue that becomes ready for review. |
| `itervox.crew.openProjectIn` | `newWindow` | Where **Open project** opens a project: a new window, or `currentWindow`. |
| `itervox.crew.openWorktreeIn` | `newWindow` | Where **Open worktree** opens an issue's worktree: a new window, or `currentWindow`. |
| `itervox.crew.itervoxPath` | empty | The `itervox` binary **Connect to the hub** runs when the hub's daemon does not say where its own is (empty: `itervox` on `PATH`). Machine setting: a workspace cannot set it. |

With both off, nothing is read in the background, except while the side
bar's views or a Floor are open.

## Commands

| Command | What it does |
| --- | --- |
| **Itervox: Show the crew** | The Floor in a panel beside the editor. |
| **Itervox: Show who needs you** | Every request waiting on you; pick one to answer it. |
| **Itervox: Review an issue** | Pick an issue ready for review: its files show and its first diff opens. |
| **Itervox: Send review to agent** | The draft's comments and a note to the issue's agent (operator token). |
| **Itervox: Open worktree** | The folder the issue's agent worked in, in a window that opens its review. |
| **Itervox: Check out branch** | The issue's branch as a local branch tracking the remote one; never with uncommitted changes. |
| **Itervox: Discard review** | Removes the issue's draft; nothing is sent. |
| **Itervox: Open pull request** | The issue's pull request in the browser. |
| **Itervox: Refresh the review list** | Reads the list again, and each branch when it is next looked at. |
| **Itervox: Set access token** | Stores the token for the workspace folder (empty: removes it). |
| **Itervox: Connect to the hub** | After a dialog, makes the editor's own hub token with the itervox CLI and keeps it. |
| **Itervox: Disconnect from the hub** | Forgets the editor's hub token. |
| **Itervox: Refresh the projects** | Reads the Projects view again. |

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
pnpm check:projects  # discovery, the hub and a worktree against two real itervox daemons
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
token. No real agent, tracker or model is used. The daemon runs with `HOME`
set to the temporary folder, without the hub, and its outbound HTTP(S) goes
to a closed local port.

`pnpm check:projects` starts two daemons the same way, both in a temporary
`HOME` (so their registry, the hub and its token store stay there): one in
worktree mode that generates its token, one started with a token the editor
cannot read (`ITERVOX_SUPERVISOR_TOKEN`). With the extension's own code it
checks that each daemon's health answer, and the hub's, names the pid and
start time of its registry entry (`hub.lock`), that each project's folder
(and a folder inside it) finds its daemon and connects with the generated
token, that the second says its token
cannot be read, that `itervox token create --hub` makes a token the hub
takes and the hub lists both projects, that the second is then reached
through the hub, and that an issue's `worktreePath` from the daemon passes
the checks, connects as a window of its own, is confirmed by the daemon and
reads its review in place.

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

- `src/registry.ts`: the daemon registry (`~/.itervox/daemons/<pid>.json`)
  and `hub.lock`, read as untrusted input: which entries count, the
  generated token file's checks, and whether a health answer is the
  entry's own process. `src/machine.ts` reads them from the disk and asks
  the daemons' health, with short-lived memories.
- `src/discovery.ts`: the daemon for the window's folder, its address and
  the token.
- `src/hub.ts`: the hub's projects, its token check, the route to a member,
  and making the editor's hub token (`execFile`, an argument list, a time
  limit). `src/hubConnect.ts` is the dialog and the secret storage;
  `src/projects.ts` and `src/projectsView.ts` the Projects view.
- `src/worktree.ts`: an issue's worktree: the checks before it opens, which
  issue a worktree window is (asked of the daemon), and its review read in
  place. `src/handoff.ts`: what a window hands the window it opens on it.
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
