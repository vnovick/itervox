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
//
// Open worktree: when the daemon names the issue's worktree on this
// machine (worktree.ts checks the folder), it opens in a window of its
// own (or this one, by setting), handed over the daemon and the issue
// (handoff.ts), and that window opens the issue's review at once. There,
// the issue's changes are read in the worktree, and the right side of
// each diff is the file itself, which you can edit (a link or other
// special file is never opened). A worktree window checks out no branch
// (not there, and not in the project folder, which may be open in another
// window), and its comments on lines not committed go to the agent only:
// "Also post on the PR" is not checked there, and takes only comments on
// the pull request's own lines (review.ts agentOnlyReason).

import { homedir } from 'node:os';
import { join } from 'node:path';
import * as vscode from 'vscode';
import {
  checkoutBranch,
  daemonDiff,
  diffFailedText,
  failureShort,
  failureText,
  type LoadFailure,
} from './changes';
import { daemonClient, parseJSON } from './client';
import type { Found, FoundDaemon } from './discovery';
import { fileAt, fileHunks, gitIn, workingFileState, type Git, type Hunks } from './git';
import { leaveHandoff, type HandoffStorage } from './handoff';
import { isIssueId, issueLink } from './messages';
import { EACH_MAX, noIcons, plainText } from './needsYou';
import { ReadyTracker, readIssues, type IssueRow, type ReadyIssue } from './readiness';
import {
  Drafts,
  REVIEW_SCHEME,
  agentOnlyReason,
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
import { samePath, segmentsBelow } from './registry';
import { OPERATOR_TOKEN_COMMAND } from './status';
import {
  WORKTREE_PROBLEM_TEXT,
  checkWorktree,
  identifyWorktree,
  worktreeHunks,
  type WorktreeFS,
  type WorktreeIdentity,
} from './worktree';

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
  /** The editor's global storage: the handoff to a window opened on a worktree. */
  global: HandoffStorage;
  /** Real paths and folders, for checking a worktree before it opens. */
  fs: WorktreeFS;
  /** The home folder (never opened as a worktree). */
  home?: string;
  /** The issue the window that opened this one handed over. */
  handedOver?(): string | undefined;
  /** Opens a folder in a new window, or in this one. */
  openFolder(path: string, newWindow: boolean): Promise<void>;
  now?: () => number;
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
  /**
   * Which issue's worktree this window is on, asked of the daemon per daemon
   * and folder: kept once known, asked again a minute after the daemon said
   * none is, and at once after it did not answer.
   */
  #identity:
    | {
        key: string;
        at: number;
        p: Promise<WorktreeIdentity | undefined>;
        settled?: 'found' | 'none';
      }
    | undefined;
  /** The answer, once known (the comments need it at once). */
  #here: WorktreeIdentity | undefined;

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
      // In a worktree window, issues other than its own are read from the project's folder.
      dir: (found) =>
        found.worktree && found.project
          ? found.project.dir
          : vscode.Uri.parse(found.folder.id).fsPath,
      gitAt: deps.gitAt ?? ((dir) => gitIn(dir)),
      client: (found) => daemonClient(found.base, found.token, deps.fetch, DIFF_MS),
      onLoad: (id) => {
        this.#tree.refresh(id);
        // This worktree's files, open before its changes were read (a reload): their drafts now.
        if (id === this.#here?.identifier && this.list.loadState(id)?.kind === 'loaded')
          for (const d of vscode.workspace.textDocuments)
            if (d.uri.scheme === 'file') this.#comments.showDrafts(d);
      },
      worktreeOf: (found) => this.worktreeOf(found),
    });
    this.#tree = new ReadyTree({
      list: this.list,
      drafts: this.drafts,
      state: () => this.watcher.state,
      here: () => this.#here?.identifier,
    });
    this.#view = vscode.window.createTreeView('itervox.crew.ready', {
      treeDataProvider: this.#tree,
      showCollapseAll: true,
    });
    this.#comments = new ReviewComments({
      drafts: this.drafts,
      doc: (uri) => this.#docFor(uri),
      hunks: (d) => this.#hunksOf(d),
      worktreeState: async (d) => {
        const co = await this.list.checkoutFor(d.identifier);
        return co.ok ? workingFileState(co.value.git, d.head, d.path) : undefined;
      },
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
      // A worktree file saved: its changed lines are read again.
      vscode.workspace.onDidSaveTextDocument((d) => this.#saved(d.uri)),
      vscode.window.registerUriHandler({ handleUri: (uri) => this.handleUri(uri) }),
      cmd('itervox.crew.review', () => this.reviewAnIssue()),
      cmd('itervox.crew.review.refresh', () => this.refresh()),
      cmd('itervox.crew.review.openFile', (id, path) =>
        typeof id === 'string' && typeof path === 'string' ? this.openFile(id, path) : undefined,
      ),
      cmd('itervox.crew.review.send', (arg) => this.send(arg)),
      cmd('itervox.crew.review.checkout', (arg) => this.checkout(arg)),
      cmd('itervox.crew.review.openWorktree', (arg) => this.openWorktree(arg)),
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
    this.#identity = undefined;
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
    const co = await this.list.checkoutFor(doc.identifier);
    if (!co.ok) throw new Error(`Itervox: ${failureText(co.failure)}`);
    return new TextDecoder('utf-8').decode(await fileAt(co.value.git, rev, docFile(doc)));
  }

  #hunksOf(doc: ReviewDoc): Promise<Hunks | null> {
    const key = [
      doc.worktree ? 'wt' : '',
      doc.mergeBase,
      doc.head,
      doc.oldPath ?? '',
      doc.path,
    ].join('\n');
    let p = this.#hunks.get(key);
    if (!p) {
      if (this.#hunks.size > 200) this.#hunks.clear();
      p = this.list
        .checkoutFor(doc.identifier)
        .then((co) => {
          if (!co.ok) return null;
          if (!doc.worktree)
            return fileHunks(co.value.git, doc.mergeBase, doc.head, doc.path, doc.oldPath);
          const st = this.list.loadState(doc.identifier);
          const f =
            st?.kind === 'loaded' ? st.changes.files.find((x) => x.path === doc.path) : undefined;
          return worktreeHunks(co.value.git, co.value.root, doc.mergeBase, f ?? doc);
        })
        .catch(() => null);
      this.#hunks.set(key, p);
    }
    return p;
  }

  /** A saved file of this window's worktree: its hunks are read again when next wanted. */
  #saved(uri: vscode.Uri): void {
    const doc = uri.scheme === 'file' ? this.#docFor(uri) : null;
    if (!doc) return;
    for (const k of [...this.#hunks.keys()])
      if (k.startsWith('wt\n') && k.endsWith(`\n${doc.path}`)) this.#hunks.delete(k);
  }

  // --- The worktree this window is on -----------------------------------------

  /**
   * Which issue's worktree this window's folder is, when the daemon was
   * found through its workspace root: asked of the daemon (worktree.ts),
   * once per daemon and folder; when it said none is, asked again after a
   * minute; when it did not answer, rejects and is asked again next time.
   */
  worktreeOf(found: FoundDaemon): Promise<WorktreeIdentity | undefined> {
    const wt = found.worktree;
    if (!wt) return Promise.resolve(undefined);
    const key = `${found.base}\n${wt.folder}`;
    const now = this.#deps.now?.() ?? Date.now();
    const known = this.#identity;
    if (known && known.key === key && (known.settled !== 'none' || now - known.at < 60_000))
      return known.p;
    const client = daemonClient(found.base, found.token, this.#deps.fetch, DIFF_MS);
    const p: Promise<WorktreeIdentity | undefined> = identifyWorktree({
      folder: wt.folder,
      root: wt.root,
      handedOver: this.#deps.handedOver?.(),
      worktreePath: async (id) => {
        const d = await daemonDiff(client, id, 'worktree');
        if (!d.ok) throw new Error(`the daemon ${diffFailedText(d)}`);
        return d.worktreePath;
      },
      identifiers: async () =>
        (this.watcher.state.issues ?? (await this.watcher.readNow()).issues ?? []).map(
          (r) => r.identifier,
        ),
      realpath: (path) => this.#deps.fs.realpath(path),
    }).then(
      (id) => {
        const mine = this.#identity;
        if (mine?.p === p) {
          mine.settled = id ? 'found' : 'none';
          this.#here = id;
          if (id) this.#deps.log(`review: this window is ${id.identifier}'s worktree`);
          this.#drawn();
        }
        return id;
      },
      (err: unknown) => {
        // Not known: not kept as "none", so the next look asks again.
        if (this.#identity?.p === p) this.#identity = undefined;
        this.#deps.log(`review: which issue this worktree is: ${String(err)}`);
        throw err;
      },
    );
    this.#identity = { key, at: now, p };
    return p;
  }

  /** An issue was handed over since: which issue this worktree is is asked again, unless known. */
  handedOverChanged(): void {
    if (this.#identity?.settled !== 'found') this.#identity = undefined;
  }

  /** Whether this window is on a worktree (its folder is in a daemon's workspace root). */
  #inWorktree(found: FoundDaemon): boolean {
    return found.worktree !== undefined;
  }

  /** The issue whose worktree this window is on, once known. */
  get here(): WorktreeIdentity | undefined {
    return this.#here;
  }

  /**
   * The review document `uri` is: a diff side, or, in a window on an
   * issue's worktree, one of its changed files on disk (the head side).
   */
  #docFor(uri: vscode.Uri): ReviewDoc | null {
    if (uri.scheme === REVIEW_SCHEME) return readDocQuery(uri.query);
    const here = this.#here;
    if (uri.scheme !== 'file' || !here) return null;
    const st = this.list.loadState(here.identifier);
    const ch = st?.kind === 'loaded' ? st.changes : undefined;
    if (!ch?.worktree) return null;
    const rel = segmentsBelow(ch.worktree, uri.fsPath).join('/');
    const f = rel ? ch.files.find((x) => x.path === rel && x.status !== 'D') : undefined;
    if (!f) return null;
    return { ...docsFor(here.identifier, ch.mergeBase, ch.head, f, true).head };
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
    if (f.special) {
      void vscode.window.showInformationMessage(
        plainText(
          `Itervox: ${path} is not a regular file (a link, say), so it is not opened.`,
          300,
        ),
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
    const docs = docsFor(identifier, ch.mergeBase, ch.head, f, Boolean(ch.worktree));
    const uri = (d: ReviewDoc) =>
      vscode.Uri.from({ scheme: REVIEW_SCHEME, path: `/${docFile(d)}`, query: docQuery(d) });
    // In the issue's worktree the right side is the file itself (one it
    // deleted has none; a link is shown as git has it, never followed).
    const onDisk = ch.worktree ? join(ch.worktree, ...f.path.split('/')) : undefined;
    const right =
      onDisk && f.status !== 'D' && (await (this.#deps.fs.regularFile?.(onDisk) ?? true))
        ? vscode.Uri.file(onDisk)
        : uri(docs.head);
    await vscode.commands.executeCommand(
      'vscode.diff',
      uri(docs.base),
      right,
      diffTitle(f.path, identifier),
      { preview: true },
    );
  }

  async #loadFailed(identifier: string, f: LoadFailure): Promise<void> {
    // Not pushed yet, but its worktree is here: review it there.
    const wt =
      f.why === 'not-pushed' &&
      Boolean(this.list.worktreePath(identifier)) &&
      this.#here?.identifier !== identifier;
    const p = await vscode.window.showWarningMessage(
      `Itervox: ${identifier}: ${failureText(f, wt)}`,
      ...(wt ? ['Open worktree'] : []),
      'Open on the dashboard',
    );
    if (p === 'Open worktree') await this.openWorktree(identifier);
    else if (p) await this.#openOnDashboard(identifier);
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
    type Act = 'review' | 'pr' | 'worktree' | 'checkout' | 'dashboard';
    type Item = vscode.QuickPickItem & { act: Act };
    const qp = vscode.window.createQuickPick<Item>();
    const title = plainText(e.title, 80);
    qp.title = noIcons(title ? `${identifier} · ${title}` : identifier);
    qp.placeholder = 'Ready for review: fetching the branch…';
    qp.busy = true;
    const here = this.#here?.identifier === identifier;
    const known = this.watcher.state.found;
    // A worktree window checks out no branch (checkout says why when asked).
    const noCheckout = here || (known.kind === 'found' && this.#inWorktree(known));
    const items = (worktree: boolean): Item[] => [
      { label: '$(diff) Review changes', act: 'review' },
      ...(e.pr ? [{ label: '$(git-pull-request) Open pull request', act: 'pr' as const }] : []),
      ...(worktree && !here
        ? [
            {
              label: '$(folder-opened) Open worktree',
              description: 'where its agent worked',
              act: 'worktree' as const,
            },
          ]
        : []),
      ...(noCheckout
        ? []
        : [
            {
              label: '$(git-branch) Check out branch',
              description: noIcons(plainText(e.branch, 80)),
              act: 'checkout' as const,
            },
          ]),
      { label: '$(link-external) Open on the dashboard', act: 'dashboard' },
    ];
    qp.items = items(Boolean(this.list.worktreePath(identifier)));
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
      if (this.list.worktreePath(identifier) && !qp.items.some((i) => i.act === 'worktree'))
        qp.items = items(true);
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
      case 'worktree':
        return this.openWorktree(identifier);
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
    const comments = this.drafts.get(identifier)?.comments ?? [];
    const hasPR = Boolean(entry?.pr);
    // Comments written on a worktree's files go on the pull request only on
    // its head's own lines: which commit that is, GitHub says (through the daemon).
    let prHead: string | undefined;
    if (hasPR && comments.some((c) => c.worktree !== undefined)) {
      const d = await daemonDiff(
        daemonClient(found.base, found.token, this.#deps.fetch, DIFF_MS),
        identifier,
      );
      prHead = d.ok ? d.headSha : undefined;
    }
    const pick = await this.#pickSend(identifier, comments, moveTo, hasPR, {
      prHead,
      // In a worktree window the PR is not the default: lines there may not be pushed.
      checkPR: !this.#inWorktree(found),
    });
    if (!pick) return;
    const req = reviewRequest(pick.comments, pick.note, {
      moveToActive: moveTo ? pick.move : true,
      alsoPostOnPR: hasPR && pick.alsoPR,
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
   * <first active state>" (no run live, the issue not active), checked, and
   * "Also post on the PR" (with a PR), checked unless `checkPR` is false (a
   * worktree window). A comment that may not go on the PR (agentOnlyReason)
   * says "agent only" and why; sending one with "Also post on the PR" is
   * refused in the pick until one of them is unchecked.
   */
  #pickSend(
    identifier: string,
    comments: readonly DraftComment[],
    moveTo: string | undefined,
    hasPR: boolean,
    pr: { prHead?: string; checkPR: boolean },
  ): Promise<SendChoice | undefined> {
    type Item = vscode.QuickPickItem & { comment?: DraftComment; option?: 'move' | 'pr' };
    const qp = vscode.window.createQuickPick<Item>();
    qp.title = `Send review to agent: ${identifier}`;
    qp.placeholder = 'Overall note (optional)';
    qp.canSelectMany = true;
    qp.ignoreFocusOut = true;
    qp.matchOnDescription = false;
    qp.matchOnDetail = false;
    const agentOnly = (c: DraftComment) => (hasPR ? agentOnlyReason(c, pr.prHead) : null);
    const commentItems: Item[] = inReadingOrder(comments).map((c) => {
      const why = agentOnly(c);
      return {
        label: noIcons(commentPlace(c)),
        description: noIcons(plainText(c.body, 120)),
        ...(why ? { detail: `agent only, not on the PR: ${why}` } : {}),
        alwaysShow: true,
        comment: c,
      };
    });
    const someAgentOnly = comments.some((c) => agentOnly(c) !== null);
    const prOption: Item = {
      label: 'Also post on the PR',
      ...(someAgentOnly ? { description: 'not with a comment marked agent only' } : {}),
      alwaysShow: true,
      option: 'pr',
    };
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
      ...(hasPR ? [prOption] : []),
    ];
    qp.items = [
      ...commentItems,
      ...(options.length > 0
        ? [{ label: 'when it is sent', kind: vscode.QuickPickItemKind.Separator }, ...options]
        : []),
    ];
    qp.selectedItems = [
      ...commentItems,
      ...options.filter((o) => o.option !== 'pr' || (pr.checkPR && !someAgentOnly)),
    ];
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
        if (chosen.some((i) => i.option === 'pr') && picked.some((c) => agentOnly(c) !== null)) {
          qp.placeholder =
            'Comments marked agent only cannot go on the PR: uncheck them, or uncheck Also post on the PR';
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

  /**
   * "Open worktree": the folder the issue's agent worked in, when the
   * daemon names one on this machine and it checks out (worktree.ts), in a
   * new window (or this one, by setting) that is handed the daemon and the
   * issue and opens its review at once. While an agent still works there,
   * it asks first. Without a worktree, it offers to check out the branch.
   */
  async openWorktree(arg?: unknown): Promise<void> {
    const identifier = await this.#issueArg(arg, 'Open an issue’s worktree');
    if (!identifier) return;
    const found = await this.#found();
    if (!found) {
      void vscode.window.showWarningMessage('Itervox: no Itervox daemon found for this workspace.');
      return;
    }
    if (this.#here?.identifier === identifier) {
      await this.openReview(identifier);
      return;
    }
    const client = daemonClient(found.base, found.token, this.#deps.fetch, DIFF_MS);
    const diff = await daemonDiff(client, identifier);
    if (!diff.ok) {
      // Not "no worktree": the daemon did not say. What was known stays.
      void vscode.window.showWarningMessage(
        `Itervox: the daemon ${diffFailedText(diff)} when asked where ${identifier}'s worktree is, so nothing was opened. Try again in a moment.`,
      );
      return;
    }
    const raw = diff.worktreePath;
    this.list.noteWorktree(identifier, raw);
    this.#drawn();
    if (!raw) {
      // A worktree window checks out no branch: it offers none.
      const p = await vscode.window.showInformationMessage(
        `Itervox: ${identifier} has no worktree on this machine (itervox cleared it, or its agent ran on another host).`,
        ...(this.#inWorktree(found) ? [] : ['Check out branch']),
      );
      if (p) await this.checkout(identifier);
      return;
    }
    const checked = await checkWorktree(this.#deps.fs, raw, {
      // A daemon found by its dashboard_url runs the folder's own project.
      projectDir: found.project?.dir ?? found.folder.path,
      home: this.#deps.home ?? homedir(),
    });
    if (!checked.ok) {
      void vscode.window.showWarningMessage(
        plainText(
          `Itervox: the daemon names ${raw} as ${identifier}'s worktree, but ${WORKTREE_PROBLEM_TEXT[checked.why]}, so it was not opened.`,
          400,
        ),
      );
      return;
    }
    const folder = found.folder.path ? await this.#deps.fs.realpath(found.folder.path) : null;
    if (folder && samePath(folder, checked.path)) {
      await this.openReview(identifier);
      return;
    }
    // Whether an agent works there now: read again, not as last read.
    const snap = (await this.watcher.readNow()).snapshot;
    if (snap?.running.some((r) => r.identifier === identifier)) {
      const sure = await vscode.window.showWarningMessage(
        `An agent is still working on ${identifier}.`,
        {
          modal: true,
          detail: `Its worktree is ${checked.path}. What you change there can clash with what the agent does, and itervox may remove the worktree when ${identifier} is done (workspace.auto_clear).`,
        },
        'Open worktree',
      );
      if (sure !== 'Open worktree') return;
    }
    const newWindow =
      vscode.workspace
        .getConfiguration('itervox.crew')
        .get<string>('openWorktreeIn', 'newWindow') !== 'currentWindow';
    await leaveHandoff(
      this.#deps.global,
      {
        target: checked.path,
        base: found.project?.base ?? found.base,
        ...(found.project ? { workflow: found.project.workflow } : {}),
        // The folder whose stored token this window uses (the one handed to
        // it, from a worktree window), so the next window has it too.
        source: found.storedFor ?? found.folder.id,
        identifier,
      },
      this.#deps.now?.() ?? Date.now(),
    );
    this.#deps.log(`review: opening ${identifier}'s worktree`);
    await this.#deps.openFolder(checked.path, newWindow);
  }

  /**
   * "Check out branch": fetch it and switch to it; never with uncommitted
   * changes, and never from a worktree window (not in its worktree, and not
   * in the project folder, which may be open in another window).
   */
  async checkout(arg?: unknown): Promise<void> {
    const identifier = await this.#issueArg(arg, 'Check out an issue’s branch');
    if (!identifier) return;
    const e = this.list.entry(identifier);
    if (!e) return;
    if (this.#here?.identifier === identifier) {
      void vscode.window.showInformationMessage(
        plainText(
          `Itervox: this window is ${identifier}'s worktree: ${e.branch} is checked out here.`,
          300,
        ),
      );
      return;
    }
    const found = await this.#found();
    if (found && this.#inWorktree(found)) {
      await this.#noCheckoutHere(identifier, found);
      return;
    }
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

  /** Check out branch, asked in a worktree window: refused, naming the folder; its worktree or the project instead. */
  async #noCheckoutHere(identifier: string, found: FoundDaemon): Promise<void> {
    const here = this.#here?.identifier;
    const dir = found.project?.dir;
    const p = await vscode.window.showWarningMessage(
      plainText(
        `Itervox: this window is ${here ? `${here}'s` : 'an issue’s'} worktree, so ${identifier}'s branch is not checked out here, nor in the project folder${dir ? ` ${dir}` : ''}, which may be open in another window. Open ${identifier}'s worktree, or the project, and work there.`,
        500,
      ),
      ...(this.list.worktreePath(identifier) ? ['Open worktree'] : []),
      ...(dir ? ['Open project'] : []),
    );
    if (p === 'Open worktree') await this.openWorktree(identifier);
    else if (p === 'Open project' && dir) {
      const where = vscode.workspace
        .getConfiguration('itervox.crew')
        .get<string>('openProjectIn', 'newWindow');
      await this.#deps.openFolder(dir, where !== 'currentWindow');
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
