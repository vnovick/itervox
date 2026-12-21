# Related work and the manager (draft)

**Status:** built on the branch stacked on this design: related work (§3,
with embeddings fused into text matching under hybrid search and Linear's
duplicates as declared links; GitHub and local issues have no duplicates to
read), research, drafted answers on every surface including Slack's thread
reply, the answers log, the manager template, repeated answers proposing
memory, an answer the manager's drafts keep citing proposing a brief
section, or memory where no brief applies (§5), and the opt-in real Slack
drafts (§4.5, `hub.slack.drafts: personal`; built against Slack's MCP
server as it is reported and tested with fakes only, so see its unknowns).
Decided 2026-12-18: the manager suggests answers and a person sends them
(§4.4).
**Date:** 2026-12-18

Today every Itervox agent works one issue with that issue's context: its
description and comments, the project brief, memory, the playbook, the plan
and earlier handoffs on the same issue. Nothing looks sideways. A worker does
not know that DEMO-12 added a CSV parser last week, that DEMO-15 is editing the
same file right now, or that the question it is about to ask was answered on
DEMO-9. The input responder that can answer a question sees only the asking
issue.

This proposal gives agents the context a person on the team would have, in
three layers, cheapest first:

1. **Related work:** every run gets a short list of the issues that matter to
   it, chosen without a model call.
2. **The manager:** when an agent is stuck, a manager agent researches across
   the project's issues, plans, pull requests and past answers, and drafts an
   answer with its sources for you to send.
3. **Learning:** what the manager learns becomes memory or brief proposals,
   through the approval steps that already exist.

It deliberately stops short of an AI that schedules, orders or approves work
(see §8).

## 1. Goals and non-goals

Goals:

- Every run knows the work next to it: issues that touch the same files, the
  same feature or the same question, at no model cost.
- An agent's question reaches a person with a drafted answer that uses the
  project's context and says where it came from.
- The same question gets the same answer everywhere.
- What the manager learns is kept, but only through the gates that exist
  (memory lessons, brief proposals), never straight into prompts.
- Works with every tracker (Linear, GitHub, local), from data Itervox already
  holds.

Non-goals:

- An AI in the scheduler. What runs next, in what order and with what
  capacity stays deterministic code.
- Agents talking to each other, or to a manager, live.
- Another issue's description or comments in a worker's prompt without
  review.
- Answering guardrail approvals. They stay human-only.
- Research across projects (a hub-level manager, §9).

## 2. What exists, and what each lacks

| Piece | What it gives | What it lacks for this |
|---|---|---|
| Project brief (`internal/knowledge`) | An approved project summary and the issue's goal chain in every prompt | Static, project-level; project-wide reads exist for Linear only (`tracker.ProjectContextReader`) |
| Memory (`internal/memory`) | Curated decisions and lessons, BM25 or hybrid search, `memory_search` for agents | Holds what someone wrote down, not the issues themselves |
| Dependency analyzer | An agent reads open issues together and infers blockers | Used for ordering only |
| Planner (`internal/issueplan`) | A plan per issue: steps, the files each touches, checks | Per issue; `PlannerContextFor` gives it brief, memory and playbook, not other issues |
| Tracker store (`internal/tracker/store`) | A local copy of every tracked issue: title, description, state, labels | No comments in list reads (by-ID reads fetch them fresh) |
| Itervox's records | Run history, PR outcomes (URL, issue, state), plans, handoffs, the event feed | Not searchable as one corpus |
| Input responder automation | A helper that answers a waiting agent and resumes it | One turn, sees only the asking issue |
| MCP server (`itervox mcp`) | Board, issues, blockers, failures, replies and steering for a person's Claude session | For a person at the keyboard, not for agents |

The project brief's rule matters here: project-wide tracker text reaches a
prompt only through the approved brief, and the goal chain names other items
by title and URL only (`TestNoProjectWideTrackerTextWithoutApprovedBrief`).
This design keeps that rule.

## 3. Layer 1: related work in every run

### 3.1 What a run gets

A `## Related work` block after the project context:

```
## Related work
Other issues in this project that may matter to this one: titles and links
only. Open one if you need it; ask before changing what another issue owns.

- DEMO-12 · Add CSV parser · Done · PR #87 (merged) · shares: export, csv
- DEMO-15 · Paginate the orders list · In progress, an agent is running · also edits src/export.ts
- DEMO-9 · Discount rounding · Done · answered here: "Round totals to the cent?"
```

Rules:

- At most `related.max_items` (default 5) items, within
  `related.token_budget`.
- Each item is an identifier, title, state, link and the reason it was picked.
  No description or comment text from another issue (the goal-chain rule).
- Redacted like every other block; omitted when empty.
- A prompt template that prints `{{ related }}` (or a field of it) suppresses
  the automatic block, as `{{ rules }}` and memory do.
- A prompt-digest component (`PromptParts.Related`) only when present, so
  every existing digest is unchanged. The run records the picked identifiers
  (`RunEntry.RelatedIDs` → `CompletedRun`).

### 3.2 How items are picked

Deterministic signals, strongest first:

1. **Declared links:** tracker blockers, parent and sub-issues and duplicates
   (`DependencyAudit`, the goal chain), and inferred edges above their
   confidence threshold. Duplicates come from Linear's "duplicate"
   relations, read from the inverse relations the blockers already come
   from (`domain.Issue.DuplicatedBy`, no extra query), and count both ways:
   "duplicate of this" on the original, "this is a duplicate of it" on each
   duplicate, which the index derives as it derives a blocker's reverse.
   GitHub and local issues have no cheap source for duplicates (GitHub's
   would be a timeline read per issue), so they have none.
2. **File overlap:** files named in this issue's plan steps, or this run's own
   diff on a retry or continuation, against the diffs of the other live runs
   (`WorktreeDiff`) and the files in recent plans.
3. **Answered questions:** entries in the answers log (§4.2) that match this
   issue.
4. **Text similarity:** BM25 over what work changes first (plan step titles,
   handoff titles and the titles of merged PRs), then over the tracker
   store's issue titles and descriptions, so a match on a change outranks a
   match on a description; fused with embeddings by reciprocal rank when
   hybrid search is configured (`memory.search: hybrid` with
   `memory.embeddings.endpoint`; memory's client, int8 vectors and fusion).
   Each issue has one vector, of its title and the start of its description
   (memory's query text form), and a run's issue uses its own: BM25's order
   (a change match first) and the embeddings' order are fused, so an issue
   that means the same but shares no word can be picked ("similar in
   meaning"). A missing vector means BM25, for the whole selection or for
   that one issue, counted in `itervox_related_embedding_fallbacks_total`.
   The descriptions are indexed, never printed.

**What changes, before how it is described.** Two issues worded
differently that edit the same code belong together ("Fix rounding on
invoices" and "Totals off by a cent in exports" both change the money
code); two that read alike may touch unrelated code. That is why file
overlap ranks above text, and why text compares changes before
descriptions. The idea comes from robot-instruction research (an
independent reproduction of a JEPA language-grounding result,
`vanwayplus/open_solved_jepa`): matching commands to the change they cause,
instead of to a still picture of the scene, raised task success from 17.5%
to 46.7%.

**Shared words drown out the one that matters.** The same work found that
"open the white box" and "close the white box" score 0.93 to 0.98 similar
in a standard text model, because the shared words outweigh the one that
differs; subtracting the average of all the instructions brings the
difference back. Here, embeddings are compared after subtracting the
corpus's average vector (centering), once the corpus is large enough for
the average to mean something: from 50 vectors on, plain cosine below.
Lesson matching keeps negation for the same reason (`memory.Similarity`,
fixed in #382, where a rejected "Do not round totals" also blocked "Round
totals"), and the answers check in §5 must too.

Ties go to the most recently active item. Terminal issues older than
`related.max_age_days` (default 90) are left out unless declared.

**How many.** Five is a ceiling, not a target. An item makes the list only
when its signal is strong enough: a declared link always; file overlap when
at least one file is shared; an answered question or a text match only when
its score is at least half the best match's (with embeddings, the fused
score), and no more than two text matches. Most runs should get none to
three items, and an empty list prints no block.

### 3.3 Where it runs

The index is built off the event loop, on the tracker store's sync and when
plans, handoffs or answers change, into a cache with its own lock (not
`State`). `startRun` only reads the cache, like memory's selection reads its
vector cache. An index that is not ready yet gives no block, never a wait.
`related.*` is load-time config, not in the `cfgMu` allowlist.

With embeddings, only the index goroutine calls the endpoint. A build
publishes its index with the vectors already cached, then embeds what they
miss (at most 256 texts, the most recently active issues first, within 10 s,
each request bounded by `memory.embeddings.timeout_ms`) and publishes again.
Vectors are cached by a hash of the embedder and the text, so an unchanged
issue is never embedded again; a failed request leaves the cache as it was
and is counted. The cache survives a restart: the index goroutine reads it
from `.itervox/runtime/related-vectors.json` (gitignored; memory's vector
cache format, which records the embedder, so another model reuses nothing)
once, before its first build, and writes it after a build that added or
dropped vectors: at most 5000, those of the most recently active issues
first, all of one size. A missing, corrupt or unreadable file is an empty
cache; a failed write keeps the cache and is warned about once.

### 3.4 Cost

No model calls without hybrid search. With it, one embeddings request per
64 new or edited issue texts, on the index goroutine, at most 256 texts a
build. Memory: one inverted index over the tracked issues (titles and
descriptions are already in the store file), and with hybrid search one int8
vector per issue that is not finished and old, up to 5000 of them also on
disk.

## 4. Layer 2: the manager answers with research

### 4.1 A research action for agents

A new grant-scoped agent action, `research`, read-only:

- `search_work {query, limit}`: matches across tracked issues, plans, handoff
  titles, PR outcomes, memory and the answers log, each as identifier, kind,
  title, state, link and a short redacted snippet.
- `read_work {id}`: one item in full: an issue's description and its last
  comments (a by-ID read, so it goes to the tracker), a plan, a handoff or an
  answered question.

A second new action, `suggest_input {text, sources}`, attaches a drafted
answer and the items it relied on to the issue's waiting question. It never
answers it: only a person's send does (§4.4).

Results come back as delimited, redacted, size-bounded data blocks marked as
untrusted. Only the agent that asked sees them: they never enter another run's
prompt. Like every agent action, `research` and `suggest_input` reach the daemon through the
token-gated `/api/v1/agent-actions/{id}/` routes and only for a profile whose
`allowed_actions` lists it.

### 4.2 The answers log

Every answered question is kept: the issue, the question (its first lines,
redacted), the answer, who answered (person, Slack, the manager) and when.
With suggest mode, "who answered" is always a person, and the entry also
records whether they sent the manager's draft as it was, edited it, or wrote
their own (a measure of how good the drafts are). It is written by the
`EventProvideInput` handler's hand-off to a goroutine, like memory usage, to
`answers.jsonl` with its own lock (not `State`), bounded (1000 entries, 180
days). It feeds `search_work`, related work (§3.2) and the manager's
consistency check ("this was answered on DEMO-9: …").

Proposed: the log stays on the machine. It is kept with the daemon's other
records (`feed.jsonl`, `input_required.json`) in the project's log directory,
`~/.itervox/logs/` by default, outside the repository, so it cannot reach git.
Answers can hold more than issue text does (a customer's name, a decision not
yet announced), so a team shares them through the existing approval step
instead (§5): a question answered the same way three times proposes a memory
entry, and an approved entry lands in the committable `.itervox/memory.json`.

The log is also why the tracker store needs no comment index: the questions
Itervox asks and their answers are here, and any other comment is read by ID
through `read_work` when the manager needs it.

### 4.3 The manager profile and its rules

`itervox init --template manager` (and `full`) writes:

```yaml
# WORKFLOW.md, agent.profiles
manager:
  command: claude
  soul_file: .itervox/agents/manager/SOUL.md
  instructions_file: .itervox/agents/manager/INSTRUCTIONS.md
  allowed_actions: [comment, suggest_input, create_issue, memory_search, research]
  create_issue_state: Backlog   # follow-ups wait for a person to promote them
  push: daemon                  # it can never push
```

and three automations: `input_required` (draft an answer, without
`auto_resume`, so the daemon also strips any `provide_input` from the run as
it does today), `run_failed` (explain, and file a follow-up if the fix is
separate work) and `pr_merged` (file the leftovers the handoffs name, at most
three). The manager holds no `provide_input`: it cannot resume a run. Today's
version of this setup (the input responder's `comment` and `provide_input`,
the same three automations, `push: daemon`) passes `itervox doctor` on v0.3.3
and on the current branch; `suggest_input` and `research` are new.

### 4.4 How a question flows

```
worker asks ──► Needs you entry ──► manager automation fires
                                        │ research: search_work / read_work
                                        ▼
                   ┌──────────── can the project settle it? ────────────┐
                   │ yes                                                 │ no (product, security,
                   ▼                                                     │ money, data, or unsure)
      suggest_input: the draft and its                                   ▼
      sources on the entry                                comment: the question and what
                   │                                      it would choose; no draft
                   ▼                                                     │
      Needs you row: Send / Edit / Write your own   ◄────────────────────┘
                   │ a person's provide-input
                   ▼
              the run resumes
```

The manager suggests; a person sends. The Needs you row (dashboard, `itervox
watch`, the desktop app, the editor, the phone, Slack) shows the draft and its
sources, and **Send** answers with it as it is; **Edit** opens it in the reply
box. A draft is a field on the input-required entry
(`InputRequiredEntry.Suggestion`: text, sources, drafted at), set by an event
the `suggest_input` route sends to the loop, persisted with the entry in
`input_required.json` and cleared when the question is answered or dismissed.
In Slack the draft arrives as a reply that is ready to send (§4.5); the
tracker works as today. A guardrail approval gets no draft: the manager's
automation does not fire for one, and the event loop already refuses an
agent's provide-input for one.

Proposed: no `answer` mode, where the manager replies by itself. What it
would save is one tap: Send is one tap on every surface, and Enter in Slack.
The questions it would answer are the repeated ones, and §5 removes those
earlier: a question answered the same way three times proposes a memory
entry, and once that is approved the worker has the answer in its prompt and
stops asking. What is left are new questions, the ones a person should see.
If a project still shows a kind of question that memory cannot cover and whose
drafts go out unchanged (§4.2 measures it), the only shape worth considering
is narrow: turned on per project, the draft sends itself after a delay unless
someone stops it, and never for an approval or for a question about product,
security, money or data.

### 4.5 In Slack: a draft ready to send

Today a question reaches Slack at once: the question and a reply box, and
Enter sends what is in the box (`internal/hub/slack`, `requestBlocks`). The
box carries a value the hub signed. A reply counts only from an allow-listed
Slack user, while the question is still pending, on first use, and it reaches
the project as a person's provide-input (`via: "slack"`, never `fromAgent`).
The draft takes the same path:

- **Where the hub reads it.** The member's run context
  (`GET /api/v1/issues/{identifier}/context`), which already carries the
  question, gains `run.suggestion`: the text and the sources. The hub's proxy
  needs nothing new.
- **When it arrives.** The question still goes out at once, and the draft
  usually follows a minute or two later. Setting it adds an `input_suggested`
  event to the feed (ids only, never the text), which the hub routes like any
  other notification kind.
- **How it looks.** The Slack app posts the draft in the question's thread:
  "Suggested answer", a reply box that opens with the draft in it (Block Kit's
  `initial_value`), and the sources as links under it. Enter sends it as it
  is; change the text first to send your edit. The question's own box stays
  empty for writing your own. If the draft is already there when the
  question's message is built (a retry after Slack was unreachable, say), the
  question's own box opens with it and no thread reply is posted.
- **Never under someone's cursor.** Itervox does not rebuild a reply box a
  person may be typing in: Slack does not promise what happens to typed text
  when a message is rebuilt, and a new `initial_value` may be ignored. A new
  message always opens with the draft, so the draft gets its own.
- **One answer.** Either box sends a person's answer through the same checks,
  and the project takes only the first; the other box then gets "already
  handled". Both messages change to "Answered by @person in Slack": the app
  keeps each question's message IDs in memory until its signed value expires
  (7 days). The hub tells the project which box was used, and the project
  compares the text with the draft for the answers log (§4.2): the same text
  is "sent as is", a changed one "edited", the question's own box "their own".
- **Limits.** Slack's box holds 3,000 characters, so `suggest_input` refuses a
  longer draft (an answer to an agent's question should be short anywhere).
  The draft is plain text in the box and escaped where it is shown, so it
  cannot mention a channel or a person. One draft per question: a second
  `suggest_input` is refused. A guardrail approval gets no draft, so its
  message keeps only Approve and Reject.
- **Nothing new to set up.** Replying in a thread needs only `chat:write`,
  which the app's manifest already asks for.

The tracker is unchanged, and a draft cannot be mistaken for an answer there:
anything the manager comments carries Itervox's managed marker, which reply
detection skips (`findReplyAfterQuestion`).

#### Later, opt-in: a real draft in your own message box

Slack can also hold the draft as a real draft: in the person's own message box
in the question's thread, saved to their Drafts & Sent and not sent. Only they
see it until they press Send, they edit it in Slack's own composer, and the
answer is an ordinary message from them in the thread. This comes after the
ready-to-send reply, for the people who turn it on:

- **How Slack offers it.** Only through Slack's MCP server, which lists
  drafting messages as a feature (third-party listings name the tool
  `slack_send_message_draft`). Slack documents no Web API method for drafts. A
  draft belongs to a person, so the hub calls that one tool with the person's
  own user token.
- **Sign-in.** Each person who wants drafts signs in once with their own Slack
  account in the browser, as desktop MCP clients do (`itervox hub slack
  connect`, and `disconnect` to stop). Only people in
  `hub.slack.allowed_users` can. The hub keeps the token with the other Slack
  tokens in `~/.itervox/hub/.env`, never in settings or logs. The app turns
  on Slack's MCP server feature, which workspace admins can block.
- **Where it goes.** With `hub.slack.drafts: personal` (the default stays
  `thread`), every allowed person who has signed in gets the draft in their
  own box, and the bot posts no public draft. Anyone else answers in the
  question's box as today; the dashboard still shows the draft.
- **Taking the answer.** The first message from an allowed person in the
  question's thread, while the question is still pending, is the answer. The
  hub sends it as that person's provide-input (`via: "slack"`), like the reply
  box. It ignores everything else (the bot's own messages, other threads,
  later edits) and logs no text. Here the thread and the sender bind the
  answer, where the reply box uses a signed value. Reading those threads needs
  message events and the history permission for the kinds of channel the app
  posts to, both new to the app.
- **Falling back.** If nobody could get the draft (nobody signed in, tokens
  revoked, the workspace blocks Slack's MCP server, or a draft already sits in
  that thread, which third parties report Slack will not overwrite), the hub
  posts the ready-to-send reply instead.
- **What is known.** Slack's docs site could not be reached from the build
  machine, so this comes from search results quoting it and from other MCP
  clients' setup notes. Slack's MCP server takes the app's own client ID and
  secret (confidential OAuth, no dynamic registration); its user-token
  endpoints are `https://slack.com/oauth/v2_user/authorize` and
  `oauth.v2.user.access`, which takes PKCE's `code_verifier`. An app turns
  the server on under Agents & AI Apps, or with the manifest key
  `settings.is_mcp_enabled`. Third-party catalogs list
  `slack_send_message_draft`, which saves a draft to Drafts & Sent without
  sending it, and community notes say it does not overwrite a draft that is
  already there (error `draft_already_exists`; `attached_draft_exists` was
  not found in any source, and both are handled).
- **Still unknown.** The draft tool's scope: Slack's table lists `chat:write`
  for sending and scheduling, with no row for drafts, so `connect` asks for
  `chat:write` and `--scopes` changes it. The tool's argument names (read
  from `tools/list` at run time). Whether Slack accepts an `http://localhost`
  redirect URL (its docs say `https`; MCP clients are reported to use
  localhost), so the redirect URL is configurable and the browser's address
  can be pasted back. Whether a draft can be taken out of someone's box once
  another person has answered: no tool for it was reported, so the drafts
  stay. Whether workspaces that granted today's three bot permissions will
  accept reading thread messages.
- **How the build copes.** Each of these is read or checked at run time and
  falls back to the ready-to-send reply; `connect` checks the tool with the
  person's own token and says what is missing.

## 5. Layer 3: learning through the existing gates

- A person who corrects or rewrites a manager answer produces a correction the
  lesson detector already watches (#203); its lesson is proposed for approval.
- The detector must count only people. Today `observeInputReply` sees every
  provide-input, an agent's (`FromAgent`, the input responder's) included, so
  an agent's answer is recorded as a human correction. Layer 2 skips agent
  answers there before the manager answers anything.
- A question answered the same way three times proposes a memory entry
  ("Totals round half-up to the cent"). Questions are grouped by
  similarity, but "the same way" is judged on the answers, with negation
  kept, as lesson matching does since #382 (`memory.Similarity`): "Round
  to the cent" and "Do not round to the cent" are two opposite answers,
  never one answer given twice. Plain word overlap, or raw embedding
  similarity, would call them nearly identical, because the shared words
  outweigh the one that differs.
- A project-level fact the manager keeps needing proposes a brief section
  through the knowledge proposals flow. Built as follows:
  - **The signal.** The answers log records, with each answer, the sources
    of the draft it answered (when there was one) and the issue's tracker
    project. When a person sends a draft as it was or edited, and drafts on
    three issues have now cited the same earlier answer (`answer:<id>`,
    `answers.EntryID`, the id research gives it) within the log's window,
    that answer is a fact the manager keeps needing. A person's own answer
    over a draft does not count, nor does an agent's answer, and an issue
    counts once. The cited answer must still be a person's answer in the
    log.
  - **Which brief.** The fact goes to the brief of each project in which
    drafts on three of those issues cited it, with `knowledge.enabled` on.
    The project is the one the log recorded with each answer (the issue's
    Linear project, kept on the waiting question). The brief is per
    project, and the runs of that project's issues are the ones that
    needed it.
  - **The proposal.** A section, `## Answers the manager keeps using`,
    first after the brief's header so a run's token budget does not cut it,
    one line per fact ("When an agent asks “…”: …") under a citation of
    kind `answer` whose id is the answer's id. Deterministic text, no model
    call; at most 10 facts in 4 KiB, the oldest first to go; each line
    redacted and bounded. It never replaces a pending tracker proposal: it
    joins it, or a new proposal of the approved brief (or an empty one), so
    one review decides. Approving it writes the brief; rejecting it records
    each added answer's fingerprint, and that answer is not proposed again.
    A refresh carries the section over, never writes an answer no one
    approved (even with `auto_approve_template`), and never counts an
    answer as stale, removed or new: it is not a tracker source.
  - **No brief.** Where none applies (GitHub, local issues, issues outside
    a Linear project or fewer than three in any one, or briefs off) the fact
    is proposed as a memory entry through the lessons review (trigger
    `manager_fact`), worded like a repeated answer.
  - **One place per answer.** Asked the same way each time, a question
    repeats before the drafts reach three issues (the cited answer counts
    as one), so both checks would propose the same answer. Each answer goes
    to the first place it was proposed: an answer memory holds already
    gets the new evidence there, and a repeated answer that a brief holds
    or proposes is not proposed as memory.
  - **Feed.** `brief_proposed` (the issue, the project, `proposed` or
    `merged`) or `lesson_proposed`, never the text. The hub turns each into
    a notification kind of the same name, off by default and batched: a
    brief proposal reads "<project> has a brief proposal to review".

Nothing the manager learns reaches a prompt without an approval.

## 6. Safety

- **Untrusted text stays contained.** Layer 1 prints titles and links only.
  Other issues' text is read only by the manager, through `research`, as
  delimited data. What leaves the manager is a short draft with its sources,
  and only a person can send it.
- **Approvals stay human.** Enforced today in the event loop (`FromAgent`).
- **A narrow manager.** No `provide_input` (it cannot answer or resume), no
  push (`push: daemon`), no state moves, no dispatch, no merge; its issues
  land in Backlog.
- **One project.** `research` reads the tracked scope and Itervox's own
  records, nothing across projects.
- **Pinned by tests:** `TestRelatedBlockHasNoForeignIssueText`,
  `TestNoRelatedBlockIsByteIdenticalToBefore`,
  `TestResearchResultsAreDelimitedRedactedAndBounded`,
  `TestResearchRefusedWithoutTheAction`, `TestSuggestionNeverAnswersTheQuestion`,
  `TestSuggestedFeedEventCarriesNoText`, `TestSlackDraftOpensInItsOwnReplyBox`,
  `TestSlackDraftSendIsAPersonsAnswer`, `TestApprovedManagerFactReachesThePrompt`,
  for the opt-in Slack drafts `TestSlackThreadMessageAnswersOnce`,
  `TestSlackThreadMessageNeverAnswersAnApprovalOrAnAnsweredQuestion`,
  `TestSlackPersonalDraftFallsBackToTheReadyToSendReply` and
  `TestHubSlackConnectRefusesPeopleOutsideTheAllowList`, and the existing
  `TestNoProjectWideTrackerTextWithoutApprovedBrief`, which now covers an
  answer waiting in a proposal too.

## 7. Cost

- Layer 1: no model calls.
- Layer 2: one manager turn per question, failed run or merged PR, bounded by
  the automation queue and its cooldowns; `research` reads by ID cost tracker
  requests (one per `read_work` of an issue). The manager can run on a smaller
  or local model (`model_server`) since it reads more than it writes.
- Layer 3: no extra runs.

## 8. Is a manager overkill?

The version that would be is an AI in every decision: choosing what runs next,
reordering the queue, approving pushes, with workers waiting on it live. It
would add a model call and a delay to every event, repeat one bad judgment
across the board, and let any issue's text steer every agent. Itervox's
scheduler is deterministic on purpose, and approvals are human on purpose.

What is not overkill is context. Layer 1 is the part every user benefits from,
at no model cost; layer 2 spends a model turn only when an agent is already
stuck and a person would otherwise be interrupted. That is the order to build
in, and layer 2 drafts answers for a person to send.

## 9. Alternatives considered

- **The manager crawls Linear or GitHub itself** (a pack can attach a tracker
  MCP server today): duplicates the tracker store, puts credentials in the
  agent and widens what it can be tricked into reading. Kept for research
  outside the project only.
- **One long-lived manager session** receiving every event as a steering
  message: continuity across events, but a running model per project, one
  point of failure and unbounded context. Revisit if layer 2's one-turn
  manager misses context it needs.
- **Full related issues in every prompt:** tokens on every run and a prompt
  injection path from any issue to every agent.
- **Embeddings only:** needs an endpoint; BM25 works everywhere, and hybrid is
  used when configured.
- **A hub-level manager across a machine's projects:** the hub already sees
  every project, but projects can belong to different teams, trackers and
  customers, and one manager reading across them would mix what Itervox keeps
  apart today. The hub reaches each project only through that project's own
  API and route scopes, by design. Each project keeps its own manager. If two
  projects need each other's context (the backend and the frontend of one
  product, say), the shape to consider is related work only (§3): both
  projects list each other (`related.projects`), and the block shows titles
  and links, never research or drafts across them.

## 10. Rollout

1. **Layer 1** behind `related.enabled` (off by default for one release, then
   on), with a **Related** section in the dashboard's issue detail from the
   same data (`GET /api/v1/issues/{identifier}/related`, viewer scope).
2. **Layer 2:** the answers log, the `research` and `suggest_input` actions,
   the manager template, and the draft on every Needs you surface, Slack's
   thread reply included (§4.5).
3. **Layer 3:** repeated-answer and brief proposals.
4. **Later, opt-in:** real Slack drafts in people's own message boxes (§4.5),
   once the unknowns listed there are settled.

## 11. Open questions

Each earlier question now has a proposed answer: the answers log stays on the
machine (§4.2), no `answer` mode (§4.4), a relevance bar with five as the
ceiling (§3.2), and one manager per project (§9). What is left:

- The relevance bar, and when related work turns on by default.
- The unknowns for real Slack drafts (§4.5).
