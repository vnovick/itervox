# Itervox UI QA — 2026-12-18 — crew mode, the Floor and the editor extension (PR #380)

## Summary

- **Commit:** `625b22af` (PR #380). Fixes from this pass: `f5accc61`, `a7815a69`, `169d21a7`, `680e6950`, `419825ca`.
- **Branch:** `claude/crew-mode-prototype`
- **Lane:** both, plus a real editor:
  - route-mocked (`playwright.ui.config.ts`);
  - real daemon (`playwright.config.ts`, and a live `itervox` with a stand-in agent);
  - the editor extension in a real VS Code build (code-server 4.117.0, VS Code 1.117.0).
- **Viewports:** desktop 1440×900, tablet 1024×768, mobile 390×844, plus 768 and 1280 where a spec asks for them.
- **Scenarios driven:**
  - all nine (`empty`, `quickstart`, `activeRun`, `inputRequired`, `retryAndPaused`, `configInvalid`, `timelineLogs`, `settingsMatrix`, `mobileShell`);
  - on `/`, `/timeline`, `/logs`, `/agents`, `/automations`, `/settings` and `/sessions`;
  - crew mode off everywhere, and on for `/`, `/sessions` and `/agents`;
  - 270 checkpoints. Each recorded a screenshot, console errors, failed API calls, horizontal scroll, stuck loaders, and `undefined` / `NaN` / `[object Object]` in the text.
- **`make qa-current` baseline:** FAIL. Every failure left is from before this PR or comes from this machine.

| Part | Before the fixes | After |
|---|---|---|
| `make verify` | Stops at `lint-go`: this machine's golangci-lint is built with Go 1.25 and refuses Go 1.26 code | CI's v2.12.2 (`go run`) reports 0 issues. With `make -k`, every other step passes except `test`: the 8 tests that fail on #373's base here too (root ignores read-only files; one locale test). A second full run also hit a data race in a test this PR does not touch (P2 #13) |
| `make qa-current-ui` | 305 passed, 11 failed, 2 skipped; 3 of the failures came from this PR | 308 passed, 8 failed, 2 skipped. The 8 fail the same way on `7e825755`, the commit before this PR |
| `make qa-daemon` | The 10 real-daemon specs pass; 19 guide-video specs ran under the wrong config and failed | 10 of 10; the guide-video specs are no longer picked up |

Web tests: 324 files and 2,648 tests pass, with coverage 86.55 / 81.16 / 89.66 / 87.58. The bundle is 2,415.0 / 2,420 KiB.

Extension: 153 tests pass, as do `check:webview`, `check:review` and `check:daemon` against the fixed daemon.

## Findings

### P0 — release-blockers

None. The editor run found no crash, no data loss (a checkout over uncommitted changes was refused and the edit kept) and no auth bypass (viewer actions were refused).

### P1 — must-fix

1. **Fixed (`680e6950`). The editor listed and announced an issue as ready for review up to 5 minutes late.**
   - Where: VS Code, an issue whose run finishes while the editor is open.
   - Expected: it joins **Ready for review**, the status bar's "N to review" goes up, and "X is ready for your review" appears within seconds.
   - Actual: DEMO-9 reached "In Review" at 08:04:26 and was announced at 08:09:30. DEMO-3 was 5 min 21 s late.
   - Cause:
     - The daemon writes tracker moves through a batch (about 10 s), so `/api/v1/issues` still showed "In Progress" when the extension read it.
     - The extension then read the list again only when runs changed, or every 5 minutes (`reviewWatcher.ts`).
   - Fix: after runs start or stop, the list is read on every state read for 30 s, and the state every 5 s.
   - Tests: `catches a tracker move that lags the end of a run` (fails without the fix) and `reads the state every few seconds while a change settles`.
   - Screenshot: `vscode/vscode-notification-ready.webp`.

### P2 — should-fix

**Caused by this PR, fixed:**

2. **The Crew button pushed "+ New task" off the screen at tablet width** (`f5accc61`).
   - Where: `/`, 768×900, every scenario, crew mode on or off. The page was 783 px wide in a 768 px window.
   - Expected: no horizontal scroll (`ui-current-v020-responsive.spec.ts:198`).
   - Fix: the Crew button shows its word only from 1440 px; below that it is the avatar alone, still named "Crew".
3. **At 1280 px the "↻ 1 retrying" pill was hidden** behind "+1", for the same reason (`f5accc61`).
   - Where: `/logs`, `retryAndPaused`.
   - Expected: the pill shows and opens the retry queue (`ui-current-logs-url.spec.ts:152`, CORE-086).
   - Fixed by the same change.
4. **Crew cards were named "reviewer SOUL", "implementer SOUL"** in every project `itervox init` made (`f5accc61`).
   - Cause: the name comes from SOUL.md's first heading, and the scaffold writes `# <profile> SOUL`.
   - Fix: a heading ending in "SOUL" names nothing, so the profile's name shows. A test fails without it.
   - Screenshots: `agents-desktop-settingsMatrix-crew-before-fix.webp`, `agents-tablet-settingsMatrix-crew.webp`.
5. **A run held for an approval showed twice under the Floor** ("DEMO-2 Approval held" twice) (`f5accc61`).
   - Found against the real daemon. The run is both running and at the help desk; its two entries shared one key, which also makes React warn in development builds.
   - Fix: a run at the help desk is not seated too. A test fails without it.
   - Screenshot: `floor-desktop-live-daemon-before-fix.webp`.
6. **A run's first tool call never reached its activity bubble or the "Now" panel**, nor did any call soon after another (`169d21a7`, `419825ca`).
   - Cause: the reporter's one-update-a-second limit dropped what it held back until the agent's next event.
   - Effect: a long command showed the tool before it, and a command held for approval showed nothing for its whole wait.
   - Fix: the held update is sent when the second is up, and never less than a second after the update before it, including the one a turn's end sends (`419825ca`).
   - Tests: `TestRunContextSendsHeldUpdateWhenIntervalEnds` (fails without the fix) and `TestRunContextTrailingFlushIsRaceFree` (`-race`).
   - On the real daemon, every run's first tool now shows within a second.

**From the editor run, fixed (`680e6950`):**

7. **When the daemon stopped, the status bar item vanished.** It now shows "⊘ Itervox", says the daemon is not running and how to start it, and opens the crew panel. Screenshot of the old state: `vscode/vscode-daemon-stopped.webp`.
8. **The side bar's views said what was wrong but not what to do** ("The daemon needs an access token."). The message now carries the hint too.
   - Still open: a clickable "Set access token" in the view, through `viewsWelcome`.

**From the editor run, open:**

9. **Review diffs are not restored after "Developer: Reload Window"**; drafts are.
   - Cause: editors from a `TextDocumentContentProvider` are not saved by VS Code.
   - Proposal: serve `itervox-review:` from a read-only file system provider, which would also allow image diffs. Screenshot: `vscode/vscode-after-reload.webp`.
10. **The Floor is hard to read at common editor sizes.**
    - At full editor width (about 1060 px) it draws at 1×: people about 16 px tall, labels unreadable.
    - In the bottom-panel Crew view the help desk is below the fold.
    - Beside the editor, empty desks push the help desk down.
    - Screenshots: `vscode/vscode-crew-panel-dark.webp`, `vscode/vscode-crew-view-bottom-panel.webp`.
11. **code-server only (environment):** "Open on the dashboard" goes through code-server's proxy, which drops the path and `?issue=`. Desktop VS Code was not checked.

**From before this PR** (fails the same way on `7e825755`):

12. **CORE-079: Back does not close the issue slide** (`ui-current-attention-url.spec.ts:38`). The dialog stays after `page.goBack()`. Not looked into further.

**Not from this PR, seen once:**

13. **`TestTmuxSendAuditLogNeverContainsText` has a data race** (`cmd/itervox/sessions_tmux_test.go:372–384`).
    - Seen in 1 of the 2 full `go test -race` runs of this pass; not in 40 runs of the test alone.
    - Cause: the test points the process-wide slog default at a plain `bytes.Buffer` while the orchestrator its rig started still logs through that default (`applyTrackerPoll`'s debug line), then reads `buf.String()` without a lock.
    - This PR does not change the test or that code: `git diff 7e825755..HEAD` is empty for `sessions_tmux_test.go` and `event_loop.go`.
    - Fix (one line): `var buf syncBuf`, the locked buffer `stderr_secrets_sinks_test.go` already defines in the same package.

### P3 — nice-to-have

- **The Floor cannot be used from the keyboard in the embed or the editor.** In `<itervox-floor>` and the editor's Crew panel, people are drawn on a canvas, so only a pointer can pick them. The dashboard adds a list of buttons under its Floor. The editor's side bar and quick picks work from the keyboard.
- **Editor tooltips are hard to read.** They strip the code marks, and commands wrap in the middle of a flag ("create --⏎name vscode").
- **A viewer's "Open on the dashboard" detail is cut** before `--scope operator`.
- **A comment selection that runs outside a hunk is cut silently.** Lines 7–12 were stored as 7–8.
- **The Floor's ticker overcounts "WAITING".** It counts the people holding a review page with those waiting on you ("6 WAITING" against "1 waiting on you · 5 to review").
- **Copy:** the tree's note "its branch itervox/demo-3 is not on origin yet…" starts in lower case. "The daemon refused the token stored with Itervox: Set access token." reads oddly.
- **Answers sent from the editor look like dashboard answers.** The daemon's feed records them as `via: "dashboard"`.
- **The browser suites' fake API still lacks three routes**, all from before this PR: `/api/v1/tokens`, `/api/v1/settings/schema` and `/api/v1/settings/layers`. They fail `ui-current-settings-smoke` and `ui-current-ssh-hosts-smoke`. This PR's routes are now stubbed (`a7815a69`).
- **The visual tour's `embedded-more-menu` stop is stale.** It looks for the "More" / "All pages" menu that #304 removed. It fails 4 of 4, on the base too.
- **`ui-current-offline-fonts.spec.ts:77`** (CORE-098) cannot find `.react-js-cron`. It fails on the base too; not looked into further.
- **On a phone, `/timeline` and `/logs` show no page heading.** Their first heading is hidden at that width and the issue picker leads. The pages work (`logs-mobile-retryAndPaused.webp`).
- **This repository's browser suites cannot start on this machine as they are.** The pinned `@playwright/test` 1.59.1 wants Chromium build 1217, and the machine has 1243. This pass pointed them at the installed browser with a temporary config, which is not committed. CI installs its own browser.

### P4 — subjective polish

- On a phone the dashboard's Floor is far below the fold. The status chips and the seven-tile hero come first.
- In the editor:
  - Added and deleted files show a stray red or green line 1 on the empty side.
  - Notifications shown to a viewer keep "Open" only after the token is switched to an operator one.
  - The binary-file message has no "Check out branch".
  - "Open dashboard" is offered while the daemon is not answering.
  - Desks reshuffle when the panel is hidden and shown.
  - The activity bar badge goes stale while nothing is read.
  - The "Sending…" toast lingers beside the result.

## Checked and working

- **Crew mode, route-mocked:**
  - the Floor draws in every scenario at the three widths, and is portrait on a phone;
  - crew cards show on `/agents`;
  - no horizontal scroll anywhere after the fixes;
  - no console errors besides the missing stubs above.
- **Crew mode, real daemon** (memory tracker, a stand-in `claude`, a stub `terraform`):
  - **Desks:** runs sit at desks with their bubbles (Reading, Editing, Delegating with a sub-agent hologram).
  - **Help desk and lobby:** questions and a held approval at the help desk; queued and paused issues in the lobby.
  - **Reply:** "Reply & Resume Agent" resumed DEMO-1's own session (`--resume`), which finished in 4 s.
  - **Approve:** ran DEMO-7's held `terraform apply` once (`guardrails: approved … via=dashboard`, `terraform exit 0`), and DEMO-7 walked back to a desk.
  - No console errors and no failed API calls.
- **Reduced motion:** the Floor's canvases are identical 1.2 s apart with it on, and change with it off.
- **Landing page:**
  - The Floor's code (`crewDemo.*.js`) loads only when its section scrolls near.
  - Without JavaScript the still picture shows.
  - Reduced motion gives one still frame.
  - On a phone it is portrait (332×491) with no overflow.
  - The crew-mode guide's images all load, with no errors.
- **`<itervox-floor>`:**
  - The attribute draws it, with its label.
  - JSON text set as the property (as React 19 sets it) draws, and other text is ignored.
  - Attribute changes update it, and it is portrait under 600 px.
  - No console errors.
- **The editor, in a real VS Code:**
  - **Activation and token:** it activates on `.itervox/dashboard_url`; a stored token survives reloads.
  - **Status bar:** reads "N needs you · M to review · K working", or "M to review · K working" when nobody waits.
  - **Notifications:**
    - a viewer gets "Open" only;
    - Reply… resumes the agent with the typed text;
    - Approve… shows the command in a modal, and the held command ran exactly once;
    - Reject did not run it;
    - four questions at once give one "4 agents need you.";
    - an answer to a question already answered elsewhere sends nothing.
  - **Side bar:** lists issues ready for review and those waiting. Diffs open side by side with syntax colouring, including a rename, a deletion, a file with a space in its name and a binary file (refused with a reason).
  - **Comments and Send review:**
    - comments work on either side, and drafts survive a reload;
    - "Send review to agent" sends the checked comments and the note;
    - "Move to Todo" works, and "Also post on the PR" is offered only with a PR;
    - a live run gets it as one message; a viewer is refused and the draft kept.
  - **Check out branch:** switches on a clean tree, refuses over an uncommitted change without stashing, and fast-forwards a local branch that is behind.
  - **Floor:** people with a review page stand at the help desk, and a click offers Review changes / Open pull request / Check out branch / Open on the dashboard.
  - **Other ways in:** "Itervox: Review an issue" and the review link work.
  - **Settings off:** with both off, no request reaches the daemon.
  - **Logs:** the extension host logged no exceptions.

## Not checked

- **The desktop app's own pages** (`welcome.html`, `sessions.html`, `tabs.html`). They get their content from the Tauri shell and are blank in a plain browser. `make ui-drift` passes, so their copy of `@itervox/ui` matches the package.
- **In the editor:**
  - desktop VS Code and Cursor;
  - "pipeline change" approvals;
  - untrusted and multi-root workspaces;
  - a token from the environment or `.itervox/.env`;
  - an extension host behind HTTPS_PROXY;
  - Linear and GitHub trackers (the delay in finding 1 was seen with the memory tracker);
  - SSH rooms;
  - the Floor's animations beyond a glance.

## Repeated findings (promotion candidates)

None: this is the first report under `docs/qa-reports/`.

| Finding | First seen | Promotion target |
|---|---|---|

## Screenshots

Stored under `docs/qa-reports/screenshots/2026-12-18/` as WebP, named `<route>-<viewport>-<scenario>.webp`. The editor's are under `vscode/`, named `vscode-<surface>-<state>.webp`.

## Notes

- **QA set-ups with made-up pull request URLs should block outbound traffic.** The daemon's PR watcher reads every pull request a run records from GitHub, so during the editor run it sent a few unauthenticated reads about a made-up one. Nothing was written. The editor run then restarted the daemon with outbound traffic blocked.
- **"Reconnecting…" in the route-mocked screenshots is expected.** The route-mocked lane's event stream sends one frame and closes. The real-daemon screenshots do not show it.
- **The round palm-tree button in the route-mocked screenshots is the TanStack Query devtools.** It shows only in the Vite dev server.
