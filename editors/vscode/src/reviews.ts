// Review in the editor. The "Ready for review" view (reviewTree.ts) lists
// the issues ready for review (reviewList.ts); each expands to the files
// its branch changes in your own checkout, and a file opens side by side
// (vscode.diff of two read-only documents served from git, scheme
// itervox-review). Comments on the diff's lines are kept as a draft
// (reviewComments.ts) and sent to the agent together ("Send review to
// agent", operator scope). Also here: check out the branch, discard the
// draft, open the pull request; the ways in ("Itervox: Review an issue",
// a vscode://itervox.itervox-crew/review?issue=<identifier> link, a
// notification when an issue becomes ready, someone holding a page at the
// Floor's help desk); and the reads that keep the list current
// (reviewWatcher.ts).

import * as vscode from 'vscode';
import { checkoutBranch, failureShort, failureText, type LoadFailure } from './changes';
import { daemonClient, parseJSON } from './client';
import type { Found } from './discovery';
import { fileAt, fileHunks, gitIn, type Git, type Hunks } from './git';
import { isIssueId, issueLink } from './messages';
import { EACH_MAX, noIcons, plainText } from './needsYou';
import { ReadyTracker, readIssues, type IssueRow, type ReadyIssue } from './readiness';
import {
  Drafts,
  REVIEW_SCHEME,
  commentPlace,
  commentsText,
  diffTitle,
  docFile,
  docQuery,
  docRev,
  docsFor,
  filesText,
  inReadingOrder,
  readDocQuery,
  readyText,
  reviewRequest,
  sendReview,
  sentText,
  type DraftComment,
  type ReviewDoc,
  type SendFailure,
} from './review';
import { DraftNote, ReviewComments } from './reviewComments';
import { ReviewList, type ReviewEntry } from './reviewList';
import { ReadyTree, entryDescription, type ReviewNode } from './reviewTree';
import { ReviewWatcher, type ReviewState } from './reviewWatcher';
import { OPERATOR_TOKEN_COMMAND } from './status';

/** How long sending a review may take (ms): the daemon may move the issue and post on the PR first. */
export const SEND_MS = 30_000;
/** How long the daemon's diff (for the base it uses) may take (ms). */
export const DIFF_MS = 20_000;
/** How long a ready notification waits for the review's size before it goes without (ms). */
export const NOTIFY_WAIT_MS = 10_000;

export interface ReviewsDeps {
  /** The workspace's storage, for the drafts. */
  storage: vscode.Memento;
  discover(): Promise<Found>;
  /** The token's scope as the summary watcher read it (undefined: unknown). */
  scope(): string | undefined;
  /** Opens a link in the browser. */
  open(url: string): Promise<void>;
  log(line: string): void;
  /** The ready list changed (the status bar, the Floor). */
  onReadyChange(): void;
  /** Reads the summary again (after a review was sent). */
  refreshSummary(): void;
  /** The Ready for review view was shown or hidden. */
  onVisibility(): void;
  fetch?: typeof fetch;
  gitAt?: (dir: string) => Git;
  watch?: { intervalMs?: number; issuesMaxAgeMs?: number; pokeMs?: number };
}

type SendChoice = {
  comments: DraftComment[];
  note: string;
  move: boolean;
  alsoPR: boolean;
};

export class Reviews implements vscode.Disposable {
  readonly #deps: ReviewsDeps;
  readonly watcher: ReviewWatcher;
  readonly drafts: Drafts;
  readonly list: ReviewList;
  readonly #tree: ReadyTree;
  readonly #view: vscode.TreeView<ReviewNode>;
  readonly #comments: ReviewComments;
  readonly #tracker = new ReadyTracker();
  readonly #hunks = new Map<string, Promise<Hunks | null>>();
  readonly #subs: vscode.Disposable[] = [];
  #notifications = true;

  constructor(deps: ReviewsDeps) {
    this.#deps = deps;
    this.drafts = new Drafts(deps.storage);
    this.watcher = new ReviewWatcher({
      discover: deps.discover,
      onChange: (s) => this.#changed(s),
      fetch: deps.fetch,
      log: deps.log,
      ...deps.watch,
    });
    this.list = new ReviewList({
      state: () => this.watcher.state,
      discover: deps.discover,
      drafts: () => this.drafts.all(),
      dir: (found) => vscode.Uri.parse(found.folder.id).fsPath,
      gitAt: deps.gitAt ?? ((dir) => gitIn(dir)),
      client: (found) => daemonClient(found.base, found.token, deps.fetch, DIFF_MS),
      onLoad: (id) => this.#tree.refresh(id),
    });
    this.#tree = new ReadyTree({
      list: this.list,
      drafts: this.drafts,
      state: () => this.watcher.state,
    });
    this.#view = vscode.window.createTreeView('itervox.crew.ready', {
      treeDataProvider: this.#tree,
      showCollapseAll: true,
    });
    this.#comments = new ReviewComments({
      drafts: this.drafts,
      hunks: (d) => this.#hunksOf(d),
      meta: (id) => {
        const e = this.list.entry(id);
        return e ? { ...(e.title ? { title: e.title } : {}), branch: e.branch } : {};
      },
      onChange: () => this.#drawn(),
    });
    const cmd = (id: string, fn: (...args: unknown[]) => unknown) =>
      vscode.commands.registerCommand(id, fn);
    this.#subs.push(
      this.#tree,
      this.#view,
      this.#comments,
      this.#view.onDidChangeVisibility(() => {
        this.#tree.eager = this.#view.visible;
        if (this.#view.visible) this.#tree.refresh();
        deps.onVisibility();
      }),
      vscode.workspace.registerTextDocumentContentProvider(REVIEW_SCHEME, {
        provideTextDocumentContent: (uri) => this.#content(uri),
      }),
      vscode.workspace.onDidOpenTextDocument((d) => this.#comments.showDrafts(d)),
      vscode.window.registerUriHandler({ handleUri: (uri) => this.handleUri(uri) }),
      cmd('itervox.crew.review', () => this.reviewAnIssue()),
      cmd('itervox.crew.review.refresh', () => this.refresh()),
      cmd('itervox.crew.review.openFile', (id, path) =>
        typeof id === 'string' && typeof path === 'string' ? this.openFile(id, path) : undefined,
      ),
      cmd('itervox.crew.review.send', (arg) => this.send(arg)),
      cmd('itervox.crew.review.checkout', (arg) => this.checkout(arg)),
      cmd('itervox.crew.review.discard', (arg) => this.discard(arg)),
      cmd('itervox.crew.review.openPR', (arg) => this.openPR(arg)),
      cmd('itervox.crew.review.comment', (reply) =>
        this.#comments.add(reply as vscode.CommentReply),
      ),
      cmd('itervox.crew.review.deleteComment', (note) =>
        note instanceof DraftNote ? this.#comments.remove(note) : undefined,
      ),
    );
    for (const d of vscode.workspace.textDocuments) this.#comments.showDrafts(d);
    this.#tree.eager = this.#view.visible;
    this.#view.message = this.#tree.message();
  }

  dispose(): void {
    this.watcher.stop();
    for (const s of this.#subs) s.dispose();
  }

  /** Whether the Ready for review view can be seen. */
  get visible(): boolean {
    return this.#view.visible;
  }

  /** The notifications setting. */
  configure(notifications: boolean): void {
    this.#notifications = notifications;
  }

  /** The issues ready for review, as last read. */
  ready(): readonly ReadyIssue[] {
    return this.watcher.state.ready;
  }

  isReady(identifier: string): boolean {
    return this.ready().some((r) => r.identifier === identifier);
  }

  /** Reads everything again: the list, and each issue's changes when next looked at. */
  refresh(): void {
    this.list.invalidate();
    this.#hunks.clear();
    if (this.watcher.running) this.watcher.refresh();
    else void this.watcher.readNow();
    this.#drawn();
  }

  #drawn(): void {
    this.#tree.refresh();
    this.#view.message = this.#tree.message();
    this.#deps.onReadyChange();
  }

  #changed(state: ReviewState): void {
    this.#drawn();
    if (state.problem || !state.issues) return;
    const { first, fresh } = this.#tracker.update(state.ready);
    if (first || !this.#notifications || fresh.length === 0) return;
    if (fresh.length > EACH_MAX) void this.#notifyMany(fresh.length);
    else for (const r of fresh) void this.#notifyReady(r);
  }

  async #notifyReady(r: ReadyIssue): Promise<void> {
    let timer: ReturnType<typeof setTimeout> | undefined;
    const st = await Promise.race([
      this.list.load(r.identifier),
      new Promise<undefined>((res) => {
        timer = setTimeout(() => res(undefined), NOTIFY_WAIT_MS);
      }),
    ]).finally(() => clearTimeout(timer));
    if (!this.#notifications) return;
    const files = st?.kind === 'loaded' ? st.changes.files : undefined;
    const buttons = ['Review', ...(r.pr ? ['Open pull request'] : [])];
    const picked = await vscode.window.showInformationMessage(
      readyText(r.identifier, r.title, files),
      ...buttons,
    );
    if (picked === 'Review') await this.openReview(r.identifier);
    else if (picked === 'Open pull request') await this.openPR(r.identifier);
  }

  async #notifyMany(n: number): Promise<void> {
    const p = await vscode.window.showInformationMessage(
      `${String(n)} issues are ready for your review.`,
      'Show',
    );
    if (p) await vscode.commands.executeCommand('itervox.crew.ready.focus');
  }

  // --- The documents ------------------------------------------------------

  async #content(uri: vscode.Uri): Promise<string> {
    const doc = readDocQuery(uri.query);
    if (!doc) throw new Error('Itervox: this is not a review document.');
    const rev = docRev(doc);
    if (!rev) return '';
    const co = await this.list.checkout();
    if (!co.ok) throw new Error(`Itervox: ${failureText(co.failure)}`);
    return new TextDecoder('utf-8').decode(await fileAt(co.value.git, rev, docFile(doc)));
  }

  #hunksOf(doc: ReviewDoc): Promise<Hunks | null> {
    const key = [doc.mergeBase, doc.head, doc.oldPath ?? '', doc.path].join('\n');
    let p = this.#hunks.get(key);
    if (!p) {
      if (this.#hunks.size > 200) this.#hunks.clear();
      p = this.list
        .checkout()
        .then((co) =>
          co.ok ? fileHunks(co.value.git, doc.mergeBase, doc.head, doc.path, doc.oldPath) : null,
        )
        .catch(() => null);
      this.#hunks.set(key, p);
    }
    return p;
  }

  // --- Opening a review ---------------------------------------------------

  /** A vscode://itervox.itervox-crew/review?issue=<identifier> link. */
  handleUri(uri: vscode.Uri): void {
    const issue = new URLSearchParams(uri.query).get('issue') ?? '';
    if (uri.path.replace(/\/+$/, '') !== '/review' || !isIssueId(issue)) {
      void vscode.window.showWarningMessage('Itervox: that link does not name an issue to review.');
      return;
    }
    void this.openReview(issue);
  }

  /** "Itervox: Review an issue": pick one, then open its review. */
  async reviewAnIssue(): Promise<void> {
    const id = await this.#issueArg(undefined, 'Review an issue');
    if (id) await this.openReview(id);
  }

  async #readIssue(identifier: string): Promise<IssueRow | undefined> {
    const found = await this.#found();
    if (!found) return undefined;
    const res = await daemonClient(found.base, found.token, this.#deps.fetch).get(
      `/api/v1/issues/${encodeURIComponent(identifier)}`,
    );
    return res?.status === 200 ? readIssues([parseJSON(res.body)])?.[0] : undefined;
  }

  async #found(): Promise<Extract<Found, { kind: 'found' }> | undefined> {
    const known = this.watcher.state.found;
    if (known.kind === 'found') return known;
    const found = await this.#deps.discover();
    return found.kind === 'found' ? found : undefined;
  }

  /**
   * Opens an issue's review: lists it (even when it is not ready), shows it
   * in the Ready for review view with its files, and opens the first file's
   * diff.
   */
  async openReview(identifier: string): Promise<void> {
    if (!this.list.entry(identifier)) {
      const st = this.watcher.state.issues ? this.watcher.state : await this.watcher.readNow();
      if (!this.list.entry(identifier)) {
        const row =
          st.issues?.find((r) => r.identifier === identifier) ??
          (await this.#readIssue(identifier));
        if (!row) {
          void vscode.window.showWarningMessage(
            st.found.kind === 'found'
              ? `Itervox: the daemon has no issue ${identifier}.`
              : 'Itervox: no Itervox daemon found for this workspace.',
          );
          return;
        }
        this.list.open(row);
        this.#drawn();
      }
    }
    try {
      await this.#view.reveal(this.#tree.issueNode(identifier), {
        select: true,
        focus: false,
        expand: true,
      });
    } catch (err) {
      this.#deps.log(`review: could not show ${identifier} in the list: ${String(err)}`);
    }
    const st = await this.list.load(identifier);
    if (st.kind === 'failed') {
      await this.#loadFailed(identifier, st.failure);
      return;
    }
    if (st.kind !== 'loaded') return;
    const first = st.changes.files.find((f) => !f.binary) ?? st.changes.files[0];
    if (!first) {
      void vscode.window.showInformationMessage(
        plainText(
          `Itervox: ${identifier} has no changes on ${st.changes.branch} against ${st.changes.base}.`,
          300,
        ),
      );
      return;
    }
    await this.openFile(identifier, first.path);
  }

  /** Opens one changed file side by side: the base on the left, the branch on the right. */
  async openFile(identifier: string, path: string): Promise<void> {
    if (!isIssueId(identifier)) return;
    let st = this.list.loadState(identifier);
    if (st?.kind !== 'loaded') st = await this.list.load(identifier);
    if (st.kind === 'failed') {
      await this.#loadFailed(identifier, st.failure);
      return;
    }
    if (st.kind !== 'loaded') return;
    const ch = st.changes;
    const f = ch.files.find((x) => x.path === path);
    if (!f) {
      void vscode.window.showWarningMessage(
        plainText(`Itervox: ${path} is not among ${identifier}'s changes.`, 300),
      );
      return;
    }
    if (f.binary) {
      void vscode.window.showInformationMessage(
        plainText(
          `Itervox: ${path} is a binary file, which the editor does not show as a diff. Check out the branch to open it.`,
          300,
        ),
      );
      return;
    }
    const docs = docsFor(identifier, ch.mergeBase, ch.head, f);
    const uri = (d: ReviewDoc) =>
      vscode.Uri.from({ scheme: REVIEW_SCHEME, path: `/${docFile(d)}`, query: docQuery(d) });
    await vscode.commands.executeCommand(
      'vscode.diff',
      uri(docs.base),
      uri(docs.head),
      diffTitle(f.path, identifier),
      { preview: true },
    );
  }

  async #loadFailed(identifier: string, f: LoadFailure): Promise<void> {
    const p = await vscode.window.showWarningMessage(
      `Itervox: ${identifier}: ${failureText(f)}`,
      'Open on the dashboard',
    );
    if (p) await this.#openOnDashboard(identifier);
  }

  async #openOnDashboard(identifier: string): Promise<void> {
    const found = await this.#found();
    if (found) await this.#deps.open(issueLink(found.base, identifier));
  }

  /**
   * Someone holding a page at the Floor's help desk was clicked: what to do
   * with their issue, the review's size as the placeholder once it is known.
   */
  async floorMenu(identifier: string): Promise<void> {
    const e = this.list.entry(identifier);
    if (!e) {
      await this.#openOnDashboard(identifier);
      return;
    }
    type Act = 'review' | 'pr' | 'checkout' | 'dashboard';
    type Item = vscode.QuickPickItem & { act: Act };
    const qp = vscode.window.createQuickPick<Item>();
    const title = plainText(e.title, 80);
    qp.title = noIcons(title ? `${identifier} · ${title}` : identifier);
    qp.placeholder = 'Ready for review: fetching the branch…';
    qp.busy = true;
    qp.items = [
      { label: '$(diff) Review changes', act: 'review' },
      ...(e.pr ? [{ label: '$(git-pull-request) Open pull request', act: 'pr' as const }] : []),
      {
        label: '$(git-branch) Check out branch',
        description: noIcons(plainText(e.branch, 80)),
        act: 'checkout',
      },
      { label: '$(link-external) Open on the dashboard', act: 'dashboard' },
    ];
    const chosen = new Promise<Item | undefined>((resolve) => {
      qp.onDidAccept(() => {
        resolve(qp.selectedItems[0] ?? qp.activeItems[0]);
        qp.hide();
      });
      qp.onDidHide(() => resolve(undefined));
    });
    qp.show();
    void this.list.load(identifier).then((st) => {
      qp.busy = false;
      qp.placeholder =
        st.kind === 'loaded'
          ? `Ready for review: ${filesText(st.changes.files)}`
          : st.kind === 'failed'
            ? `Ready for review: ${failureShort(st.failure)}`
            : 'Ready for review';
    });
    const item = await chosen;
    qp.dispose();
    switch (item?.act) {
      case 'review':
        return this.openReview(identifier);
      case 'pr':
        return this.openPR(identifier);
      case 'checkout':
        return this.checkout(identifier);
      case 'dashboard':
        return this.#openOnDashboard(identifier);
      default:
        return undefined;
    }
  }

  /**
   * The issue a command was given (a tree node, an identifier, or a review
   * diff's URI from the editor's title bar), else one picked from the list.
   */
  async #issueArg(
    arg: unknown,
    title: string,
    filter: (e: ReviewEntry) => boolean = () => true,
    none = 'Itervox: no issue is ready for review.',
  ): Promise<string | undefined> {
    if (arg instanceof vscode.Uri)
      return arg.scheme === REVIEW_SCHEME ? readDocQuery(arg.query)?.identifier : undefined;
    const given =
      typeof arg === 'string' ? arg : (arg as { identifier?: unknown } | undefined)?.identifier;
    if (typeof given === 'string') return isIssueId(given) ? given : undefined;
    if (!this.watcher.state.issues) await this.watcher.readNow();
    const entries = this.list.entries().filter(filter);
    if (entries.length === 0) {
      void vscode.window.showInformationMessage(none);
      return undefined;
    }
    type Item = vscode.QuickPickItem & { identifier: string };
    const items: Item[] = entries.map((e) => {
      const t = plainText(e.title, 120);
      return {
        label: noIcons(t ? `${e.identifier} ${t}` : e.identifier),
        description: noIcons(
          entryDescription(e, this.list.loadState(e.identifier), this.drafts.count(e.identifier)),
        ),
        identifier: e.identifier,
      };
    });
    const picked = await vscode.window.showQuickPick(items, {
      title,
      placeHolder: 'Pick an issue',
      matchOnDescription: true,
    });
    return picked?.identifier;
  }

  // --- The actions --------------------------------------------------------

  async #needsOperator(): Promise<void> {
    const p = await vscode.window.showWarningMessage(
      `Itervox: sending a review to the agent needs an operator token, so nothing was sent; your draft is kept. Create one with ${OPERATOR_TOKEN_COMMAND}, then set it here.`,
      'Set access token',
    );
    if (p) await vscode.commands.executeCommand('itervox.crew.setToken');
  }

  /** "Send review to agent": pick the comments and options, then POST review-continue. */
  async send(arg?: unknown): Promise<void> {
    const identifier = await this.#issueArg(
      arg,
      'Send review to agent',
      (e) => this.drafts.count(e.identifier) > 0,
      'Itervox: there is no draft review to send. Comment on a diff first.',
    );
    if (!identifier) return;
    if (this.#deps.scope() === 'viewer') {
      await this.#needsOperator();
      return;
    }
    const state = this.watcher.state.snapshot ? this.watcher.state : await this.watcher.readNow();
    const found = state.found;
    if (found.kind !== 'found') {
      void vscode.window.showWarningMessage(
        'Itervox: no daemon to send the review to, so nothing was sent.',
      );
      return;
    }
    const snap = state.snapshot;
    if (snap?.capabilities && !snap.capabilities.includes('review_continue')) {
      void vscode.window.showWarningMessage(
        'Itervox: this daemon does not take reviews from the editor (it is older than this extension), so nothing was sent. Update itervox, or send it from the dashboard.',
      );
      return;
    }
    const entry = this.list.entry(identifier);
    const live = snap?.running.some((r) => r.identifier === identifier) ?? false;
    const first = snap?.activeStates[0];
    const active =
      entry !== undefined &&
      entry.state !== '' &&
      (snap?.activeStates.some((s) => s.toLowerCase() === entry.state.toLowerCase()) ?? false);
    const moveTo = !live && !active && first ? first : undefined;
    const pick = await this.#pickSend(
      identifier,
      this.drafts.get(identifier)?.comments ?? [],
      moveTo,
      Boolean(entry?.pr),
    );
    if (!pick) return;
    const req = reviewRequest(pick.comments, pick.note, {
      moveToActive: moveTo ? pick.move : true,
      alsoPostOnPR: Boolean(entry?.pr) && pick.alsoPR,
    });
    const res = await vscode.window.withProgress(
      {
        location: vscode.ProgressLocation.Notification,
        title: `Sending your review to ${identifier}…`,
      },
      () =>
        sendReview(
          daemonClient(found.base, found.token, this.#deps.fetch, SEND_MS),
          identifier,
          req,
        ),
    );
    if (!res.ok) {
      await this.#sendFailed(identifier, res, found.base);
      return;
    }
    const ids = pick.comments.map((c) => c.id);
    await this.drafts.remove(identifier, ids);
    this.#comments.forget(identifier, ids);
    this.#drawn();
    this.watcher.refresh();
    this.#deps.refreshSummary();
    if (req.alsoPostOnPR && res.pr && !res.pr.posted) {
      void vscode.window.showWarningMessage(
        `Itervox: your review was not posted on the pull request: ${res.pr.message ?? 'GitHub did not take it'}.`,
      );
    }
    const buttons = [...(entry?.pr ? ['Open pull request'] : []), 'Show the crew'];
    const p = await vscode.window.showInformationMessage(sentText(identifier, res), ...buttons);
    if (p === 'Open pull request') await this.openPR(identifier);
    else if (p === 'Show the crew') await vscode.commands.executeCommand('itervox.crew.show');
  }

  /**
   * One multi-select pick: the draft's comments (all checked), the typed
   * value as the overall note, then what happens when it is sent: "Move to
   * <first active state>" (no run live, the issue not active) and "Also
   * post on the PR" (with a PR), both checked.
   */
  #pickSend(
    identifier: string,
    comments: readonly DraftComment[],
    moveTo: string | undefined,
    hasPR: boolean,
  ): Promise<SendChoice | undefined> {
    type Item = vscode.QuickPickItem & { comment?: DraftComment; option?: 'move' | 'pr' };
    const qp = vscode.window.createQuickPick<Item>();
    qp.title = `Send review to agent: ${identifier}`;
    qp.placeholder = 'Overall note (optional)';
    qp.canSelectMany = true;
    qp.ignoreFocusOut = true;
    qp.matchOnDescription = false;
    qp.matchOnDetail = false;
    const commentItems: Item[] = inReadingOrder(comments).map((c) => ({
      label: noIcons(commentPlace(c)),
      description: noIcons(plainText(c.body, 120)),
      alwaysShow: true,
      comment: c,
    }));
    const options: Item[] = [
      ...(moveTo
        ? [
            {
              label: noIcons(`Move to ${plainText(moveTo, 60)}`),
              alwaysShow: true,
              option: 'move' as const,
            },
          ]
        : []),
      ...(hasPR ? [{ label: 'Also post on the PR', alwaysShow: true, option: 'pr' as const }] : []),
    ];
    qp.items = [
      ...commentItems,
      ...(options.length > 0
        ? [{ label: 'when it is sent', kind: vscode.QuickPickItemKind.Separator }, ...options]
        : []),
    ];
    qp.selectedItems = [...commentItems, ...options];
    return new Promise((resolve) => {
      let done = false;
      qp.onDidAccept(() => {
        const chosen = qp.selectedItems;
        const picked = chosen.flatMap((i) => (i.comment ? [i.comment] : []));
        const note = qp.value.trim();
        if (picked.length === 0 && note === '') {
          qp.placeholder = 'Check a comment, or type a note, to send a review';
          return;
        }
        done = true;
        resolve({
          comments: picked,
          note,
          move: chosen.some((i) => i.option === 'move'),
          alsoPR: chosen.some((i) => i.option === 'pr'),
        });
        qp.hide();
      });
      qp.onDidHide(() => {
        if (!done) resolve(undefined);
        qp.dispose();
      });
      qp.show();
    });
  }

  async #sendFailed(identifier: string, res: SendFailure, base: string): Promise<void> {
    const id = identifier;
    const warn = (text: string) => vscode.window.showWarningMessage(text);
    switch (res.why) {
      case 'unauthorized': {
        const p = await vscode.window.showWarningMessage(
          'Itervox: the daemon refused the token, so nothing was sent; your draft is kept.',
          'Set access token',
        );
        if (p) await vscode.commands.executeCommand('itervox.crew.setToken');
        return;
      }
      case 'scope':
        return this.#needsOperator();
      case 'waiting': {
        const p = await vscode.window.showWarningMessage(
          `Itervox: ${id}'s agent waits for your answer first, so nothing was sent. Answer it, then send the review.`,
          'Show who needs you',
        );
        if (p) await vscode.commands.executeCommand('itervox.crew.needsYou');
        return;
      }
      case 'run-changed':
        void warn(
          `Itervox: ${id}'s run changed while sending, so nothing was sent. Send it again.`,
        );
        return;
      case 'run-ended':
        void warn(
          `Itervox: ${id}'s run ended while your review was being sent. Check ${id} on the dashboard before you send it again; your draft is kept.`,
        );
        return;
      case 'draining':
        void warn(
          'Itervox: the daemon is stopping or reloading, so nothing was sent. Send it again once it is back.',
        );
        return;
      case 'cannot-continue':
        void warn(
          `Itervox: ${id} cannot be continued, so nothing was sent${res.message ? `: ${res.message}` : '.'}`,
        );
        return;
      case 'not-found':
        void warn(`Itervox: the daemon has no issue ${id}, so nothing was sent.`);
        return;
      case 'busy':
        void warn(
          res.code === 'not_configured'
            ? 'Itervox: this daemon does not take reviews from the editor, so nothing was sent.'
            : 'Itervox: the daemon is busy, so nothing was sent. Try again in a moment.',
        );
        return;
      case 'invalid':
        void warn(
          `Itervox: the daemon refused the review, so nothing was sent${res.message ? `: ${res.message}` : '.'}`,
        );
        return;
      case 'unreachable':
        void vscode.window.showErrorMessage(
          `Itervox: no answer from the daemon at ${base} after sending. Check ${id} on the dashboard before you send it again; your draft is kept.`,
        );
        return;
      case 'refused':
        void vscode.window.showErrorMessage(
          `Itervox: the daemon refused the review (${String(res.status)}${res.code ? ` ${res.code}` : ''}), so nothing was sent.`,
        );
        return;
    }
  }

  /** "Check out branch": fetch it and switch to it; never with uncommitted changes. */
  async checkout(arg?: unknown): Promise<void> {
    const identifier = await this.#issueArg(arg, 'Check out an issue’s branch');
    if (!identifier) return;
    const e = this.list.entry(identifier);
    if (!e) return;
    const co = await this.list.checkout();
    if (!co.ok) {
      void vscode.window.showWarningMessage(`Itervox: ${failureText(co.failure)}`);
      return;
    }
    const res = await vscode.window.withProgress(
      {
        location: vscode.ProgressLocation.Notification,
        title: plainText(`Checking out ${e.branch}…`, 160),
      },
      () => checkoutBranch(co.value, e.branch),
    );
    if (!res.ok) {
      await this.#loadFailed(identifier, res.failure);
      return;
    }
    const branch = plainText(e.branch, 160);
    const remote = `${co.value.remote}/${branch}`;
    const r = res.value;
    if (!r.ok) {
      if (r.why === 'dirty') {
        void vscode.window.showWarningMessage(
          `Itervox: your checkout has uncommitted changes, so ${branch} was not checked out. Commit them or set them aside first; nothing was stashed, reset or discarded.`,
        );
      } else {
        void vscode.window.showErrorMessage(
          `Itervox: git did not check out ${branch}: ${r.detail}`,
        );
      }
      return;
    }
    switch (r.how) {
      case 'created':
        void vscode.window.showInformationMessage(`Checked out ${branch}, tracking ${remote}.`);
        return;
      case 'switched':
        void vscode.window.showInformationMessage(`Switched to ${branch}.`);
        return;
      case 'fast-forwarded':
        void vscode.window.showInformationMessage(
          `Switched to ${branch} and brought it up to ${remote}.`,
        );
        return;
      case 'diverged':
        void vscode.window.showWarningMessage(
          `Switched to ${branch}. It has commits ${remote} does not have, so it was left as it is.`,
        );
        return;
    }
  }

  /** "Discard review": the issue's draft comments go; nothing is sent. */
  async discard(arg?: unknown): Promise<void> {
    const identifier = await this.#issueArg(
      arg,
      'Discard a review',
      (e) => this.drafts.count(e.identifier) > 0,
      'Itervox: there is no draft review to discard.',
    );
    if (!identifier) return;
    const n = this.drafts.count(identifier);
    if (n === 0) {
      void vscode.window.showInformationMessage(
        `Itervox: there is no draft review of ${identifier}.`,
      );
      return;
    }
    const sure = await vscode.window.showWarningMessage(
      `Discard your review of ${identifier}?`,
      {
        modal: true,
        detail: `${n === 1 ? 'Its comment is' : `Its ${commentsText(n)} are`} removed. Nothing is sent.`,
      },
      'Discard',
    );
    if (sure !== 'Discard') return;
    await this.drafts.clear(identifier);
    this.#comments.forget(identifier);
    this.#drawn();
  }

  /** "Open pull request": the issue's PR in the browser. */
  async openPR(arg?: unknown): Promise<void> {
    const identifier = await this.#issueArg(
      arg,
      'Open a pull request',
      (e) => Boolean(e.pr),
      'Itervox: no issue in the list has a pull request.',
    );
    if (!identifier) return;
    const url = this.list.entry(identifier)?.pr?.url ?? '';
    let ok = false;
    try {
      const u = new URL(url);
      ok = u.protocol === 'https:' || u.protocol === 'http:';
    } catch {
      ok = false;
    }
    if (!ok) {
      void vscode.window.showInformationMessage(
        `Itervox: the daemon knows no pull request for ${identifier}.`,
      );
      return;
    }
    await this.#deps.open(url);
  }
}
