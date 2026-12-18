// The Itervox side bar's two views. "Ready for review": the issues ready for
// review (reviewList.ts), each expanding to the files its branch changes
// (status letter, path, +/−); a click on a file opens its diff. "Waiting on
// you": who waits on you (the summary's Needs you rows); a click answers.
// Text from the daemon, the tracker or agents is shown as plain text.

import * as vscode from 'vscode';
import { failureText } from './changes';
import type { ChangedFile } from './git';
import { KIND_LABEL, noIcons, plainText, waitedFor } from './needsYou';
import { NOT_READY_TEXT } from './readiness';
import { commentsText, linesText, type Drafts } from './review';
import type { LoadState, ReviewEntry, ReviewList } from './reviewList';
import type { ReviewState } from './reviewWatcher';
import type { NeedsYouKind, NeedsYouRow } from './summary';
import { problemMessage, welcomeFor } from './status';
import type { WatchState } from './watcher';
import { notListedText } from './worktree';

export type ReviewNode =
  | { kind: 'issue'; identifier: string }
  | { kind: 'file'; identifier: string; path: string }
  | { kind: 'note'; identifier: string; text: string; icon: string; command?: string };

const STATUS: Record<ChangedFile['status'], { word: string; icon: string; color: string }> = {
  A: { word: 'Added', icon: 'diff-added', color: 'gitDecoration.addedResourceForeground' },
  M: { word: 'Modified', icon: 'diff-modified', color: 'gitDecoration.modifiedResourceForeground' },
  D: { word: 'Deleted', icon: 'diff-removed', color: 'gitDecoration.deletedResourceForeground' },
  R: { word: 'Renamed', icon: 'diff-renamed', color: 'gitDecoration.renamedResourceForeground' },
};

/** A file's line in the tree: "M +12 −3" (a rename says where from). */
export function fileDescription(f: ChangedFile, comments: number): string {
  const parts = [
    f.special
      ? `${f.status} not a regular file`
      : f.binary
        ? `${f.status} binary`
        : `${f.status} ${linesText([f])}`,
  ];
  if (f.oldPath) parts.push(`from ${f.oldPath}`);
  if (comments > 0) parts.push(commentsText(comments));
  return parts.join(' · ');
}

const SHORT_NOT_READY: Record<NonNullable<ReviewEntry['notReady']>, string> = {
  working: 'agent working',
  retrying: 'retrying',
  waiting: 'waits on you',
  resuming: 'resuming',
  busy: 'busy',
  'pr-done': 'PR closed',
  'not-done': 'not done',
};

/** An issue's line in a list: "+120 −8 · 2 comments", or what is known before its changes are. */
export function entryDescription(
  e: ReviewEntry | undefined,
  st: LoadState | undefined,
  comments: number,
): string {
  const parts: string[] = [];
  if (e && !e.ready) parts.push(e.notReady ? SHORT_NOT_READY[e.notReady] : 'not listed');
  if (st?.kind === 'loaded') parts.push(linesText(st.changes.files));
  else if (st?.kind === 'loading') parts.push('fetching…');
  else if (st?.kind === 'failed')
    parts.push(st.failure.why === 'not-pushed' ? 'not pushed' : 'not loaded');
  else if (e?.state && e.ready) parts.push(plainText(e.state, 40));
  if (comments > 0) parts.push(commentsText(comments));
  return parts.join(' · ');
}

export interface ReadyTreeDeps {
  list: ReviewList;
  drafts: Drafts;
  state(): ReviewState;
  /** The issue whose worktree this window is on. */
  here?(): string | undefined;
}

export class ReadyTree implements vscode.TreeDataProvider<ReviewNode>, vscode.Disposable {
  readonly #deps: ReadyTreeDeps;
  readonly #changed = new vscode.EventEmitter<ReviewNode | undefined>();
  readonly onDidChangeTreeData = this.#changed.event;
  readonly #issues = new Map<string, ReviewNode>();
  /** Load the changes of what is listed (while the view is visible). */
  eager = false;

  constructor(deps: ReadyTreeDeps) {
    this.#deps = deps;
  }

  dispose(): void {
    this.#changed.dispose();
  }

  /** The issue's node (the same object each time, so the tree can reveal it). */
  issueNode(identifier: string): ReviewNode {
    let n = this.#issues.get(identifier);
    if (!n) {
      n = { kind: 'issue', identifier };
      this.#issues.set(identifier, n);
    }
    return n;
  }

  /** Draws the issue again (or the whole list). */
  refresh(identifier?: string): void {
    this.#changed.fire(identifier ? this.issueNode(identifier) : undefined);
  }

  /**
   * What the view says above the list, or undefined when the list says it
   * all, or when the list is empty and the view's welcome text offers the
   * fix (a token, the hub, starting a daemon) with its buttons.
   */
  message(): string | undefined {
    const st = this.#deps.state();
    if (st.problem)
      return welcomeFor(st) && this.#deps.list.entries().length === 0
        ? undefined
        : problemMessage(st.problem);
    if (st.found.kind === 'found' && st.issues && this.#deps.list.entries().length === 0)
      return 'No issue is ready for review.';
    return undefined;
  }

  getChildren(node?: ReviewNode): ReviewNode[] {
    const list = this.#deps.list;
    if (!node) {
      const entries = list.entries();
      if (this.eager) for (const e of entries.slice(0, 10)) this.#ensureLoaded(e.identifier);
      return entries.map((e) => this.issueNode(e.identifier));
    }
    if (node.kind !== 'issue') return [];
    const id = node.identifier;
    const st = list.loadState(id);
    if (!st) {
      this.#ensureLoaded(id);
      return [{ kind: 'note', identifier: id, text: 'Fetching the branch…', icon: 'loading~spin' }];
    }
    if (st.kind === 'loading')
      return [{ kind: 'note', identifier: id, text: 'Fetching the branch…', icon: 'loading~spin' }];
    if (st.kind === 'failed') {
      // A branch not pushed yet, with its worktree here: the note opens the worktree.
      const wt =
        st.failure.why === 'not-pushed' &&
        Boolean(list.worktreePath(id)) &&
        this.#deps.here?.() !== id;
      return [
        {
          kind: 'note',
          identifier: id,
          text: failureText(st.failure, wt),
          icon: wt ? 'folder-opened' : 'warning',
          ...(wt ? { command: 'itervox.crew.review.openWorktree' } : {}),
        },
      ];
    }
    if (st.changes.files.length === 0) {
      const text = `No changes on ${st.changes.branch} against ${st.changes.base}.`;
      return [{ kind: 'note', identifier: id, text: plainText(text, 200), icon: 'info' }];
    }
    const files: ReviewNode[] = st.changes.files.map((f) => ({
      kind: 'file',
      identifier: id,
      path: f.path,
    }));
    const more = st.changes.notListed ?? 0;
    return more > 0
      ? [...files, { kind: 'note', identifier: id, text: notListedText(more), icon: 'info' }]
      : files;
  }

  getParent(node: ReviewNode): ReviewNode | undefined {
    return node.kind === 'issue' ? undefined : this.issueNode(node.identifier);
  }

  #ensureLoaded(identifier: string): void {
    if (this.#deps.list.loadState(identifier)) return;
    void this.#deps.list.load(identifier);
  }

  getTreeItem(node: ReviewNode): vscode.TreeItem {
    switch (node.kind) {
      case 'issue':
        return this.#issueItem(node.identifier);
      case 'file':
        return this.#fileItem(node.identifier, node.path);
      case 'note': {
        const item = new vscode.TreeItem(node.text, vscode.TreeItemCollapsibleState.None);
        item.iconPath = new vscode.ThemeIcon(node.icon);
        item.tooltip = node.text;
        item.contextValue = 'reviewNote';
        if (node.command)
          item.command = {
            command: node.command,
            title: 'Open worktree',
            arguments: [{ identifier: node.identifier }],
          };
        return item;
      }
    }
  }

  #issueItem(identifier: string): vscode.TreeItem {
    const e = this.#deps.list.entry(identifier);
    const title = plainText(e?.title ?? '', 200);
    const item = new vscode.TreeItem(
      title ? `${identifier} ${title}` : identifier,
      vscode.TreeItemCollapsibleState.Collapsed,
    );
    item.id = `review:${identifier}`;
    const comments = this.#deps.drafts.count(identifier);
    const st = this.#deps.list.loadState(identifier);
    item.description = entryDescription(e, st, comments);
    const lines = [title ? `${identifier} · ${title}` : identifier];
    if (e?.state) lines.push(`Tracker state: ${plainText(e.state, 60)}`);
    if (e?.ready === 'completion-state') lines.push('Ready: in the completion state.');
    else if (e?.ready === 'open-pr') lines.push('Ready: its pull request is open.');
    else if (e?.notReady) lines.push(`Not ready: ${NOT_READY_TEXT[e.notReady]}.`);
    if (e) lines.push(`Branch: ${plainText(e.branch, 120)}`);
    if (st?.kind === 'loaded') {
      const c = st.changes;
      lines.push(`Compared with ${c.remote}/${c.base} at ${c.mergeBase.slice(0, 7)}`);
    } else if (st?.kind === 'failed')
      lines.push(failureText(st.failure, Boolean(this.#deps.list.worktreePath(identifier))));
    if (e?.pr) lines.push(`Pull request: ${plainText(e.pr.url, 200)}`);
    if (comments > 0) lines.push(`${commentsText(comments)} in your draft review`);
    const here = this.#deps.here?.() === identifier;
    const worktree = this.#deps.list.worktreePath(identifier);
    if (here)
      lines.push('This window is its worktree: the right side of each diff is the file itself.');
    else if (worktree) lines.push(`Worktree: ${plainText(worktree, 200)}`);
    item.tooltip = lines.join('\n');
    item.iconPath = new vscode.ThemeIcon(
      here ? 'folder-active' : e?.pr ? 'git-pull-request' : 'git-branch',
    );
    // "reviewHere": no Check out branch or Open worktree in the worktree itself.
    item.contextValue = [
      here ? 'reviewHere' : 'review',
      e?.pr ? 'pr' : '',
      comments > 0 ? 'draft' : '',
      worktree && !here ? 'worktree' : '',
    ]
      .filter(Boolean)
      .join(' ');
    return item;
  }

  #fileItem(identifier: string, path: string): vscode.TreeItem {
    const st = this.#deps.list.loadState(identifier);
    const f = st?.kind === 'loaded' ? st.changes.files.find((x) => x.path === path) : undefined;
    const item = new vscode.TreeItem(path, vscode.TreeItemCollapsibleState.None);
    item.id = `review:${identifier}:${path}`;
    if (!f) return item;
    const comments =
      this.#deps.drafts.get(identifier)?.comments.filter((c) => c.path === path).length ?? 0;
    const look = STATUS[f.status];
    item.description = fileDescription(f, comments);
    item.tooltip = `${look.word}: ${path}${f.oldPath ? ` (from ${f.oldPath})` : ''}`;
    item.iconPath = new vscode.ThemeIcon(look.icon, new vscode.ThemeColor(look.color));
    item.contextValue = 'reviewFile';
    item.command = {
      command: 'itervox.crew.review.openFile',
      title: 'Open the diff',
      arguments: [identifier, path],
    };
    return item;
  }
}

export type WaitingNode = { kind: 'row'; row: NeedsYouRow } | { kind: 'more'; count: number };

const KIND_ICON: Record<NeedsYouKind, string> = {
  question: 'comment-discussion',
  approval: 'shield',
  'pipeline-change': 'git-pull-request',
  other: 'bell',
};

export class WaitingTree implements vscode.TreeDataProvider<WaitingNode>, vscode.Disposable {
  readonly #state: () => WatchState;
  readonly #now: () => number;
  readonly #changed = new vscode.EventEmitter<WaitingNode | undefined>();
  readonly onDidChangeTreeData = this.#changed.event;

  constructor(state: () => WatchState, now: () => number = Date.now) {
    this.#state = state;
    this.#now = now;
  }

  dispose(): void {
    this.#changed.dispose();
  }

  refresh(): void {
    this.#changed.fire(undefined);
  }

  /** What the view says above the list (the welcome text offers a token, the hub or a daemon), or undefined. */
  message(): string | undefined {
    const st = this.#state();
    if (!st.summary) return st.problem && !welcomeFor(st) ? problemMessage(st.problem) : undefined;
    if (st.summary.waiting === 0) return 'Nobody waits on you right now.';
    return undefined;
  }

  getChildren(node?: WaitingNode): WaitingNode[] {
    const sum = this.#state().summary;
    if (node || !sum) return [];
    const rows: WaitingNode[] = sum.needsYou.map((row) => ({ kind: 'row', row }));
    const more = sum.waiting - sum.needsYou.length;
    if (more > 0) rows.push({ kind: 'more', count: more });
    return rows;
  }

  getTreeItem(node: WaitingNode): vscode.TreeItem {
    if (node.kind === 'more') {
      const item = new vscode.TreeItem(
        `${String(node.count)} more on the dashboard`,
        vscode.TreeItemCollapsibleState.None,
      );
      item.iconPath = new vscode.ThemeIcon('link-external');
      item.command = { command: 'itervox.crew.openDashboard', title: 'Open the dashboard' };
      return item;
    }
    const row = node.row;
    const title = row.title ? plainText(row.title, 200) : '';
    const item = new vscode.TreeItem(
      noIcons(title ? `${row.identifier} ${title}` : row.identifier),
      vscode.TreeItemCollapsibleState.None,
    );
    item.id = `waiting:${row.identifier}`;
    item.description = [KIND_LABEL[row.kind], waitedFor(row, this.#now())]
      .filter(Boolean)
      .join(' · ');
    item.tooltip = plainText(row.summary, 300) || KIND_LABEL[row.kind];
    // Read out whole: the tooltip alone would be the row's name for a screen reader.
    item.accessibilityInformation = {
      label: [
        `${row.identifier}${title ? ` ${title}` : ''}`,
        KIND_LABEL[row.kind],
        plainText(row.summary, 200),
      ]
        .filter(Boolean)
        .join(', '),
    };
    item.iconPath = new vscode.ThemeIcon(KIND_ICON[row.kind]);
    item.contextValue = `waiting ${row.kind}`;
    item.command = { command: 'itervox.crew.answer', title: 'Answer', arguments: [row] };
    return item;
  }
}
