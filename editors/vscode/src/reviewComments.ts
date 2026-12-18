// Line comments on a review's diff: a comment controller ("Itervox review")
// that offers the lines the diff shows (its hunks on either side: the
// changed lines and three around them, as GitHub does) and keeps each
// comment as a draft comment of the issue (review.ts), with the commented
// lines quoted as diff lines. A diff that opens shows the issue's draft
// comments on it again; a comment written on an earlier push says which.
// In a window on an issue's worktree, the head side is the file itself,
// and its changed lines take comments in any editor; such a comment
// records whether the file then had lines not committed (review.ts
// agentOnlyReason: only the commit's lines may go on the pull request).

import * as vscode from 'vscode';
import type { Hunks } from './git';
import {
  commentProblem,
  commentableLines,
  quoteLines,
  sideOf,
  type DraftComment,
  type Drafts,
  type ReviewDoc,
  type WorktreeFileState,
} from './review';

/** The comment controller's id (the `commentController` in menus' when clauses). */
export const COMMENT_CONTROLLER = 'itervox.review';

/** A draft comment as the editor shows it. */
export class DraftNote implements vscode.Comment {
  mode = vscode.CommentMode.Preview;
  author: vscode.CommentAuthorInformation = { name: 'You' };
  contextValue = 'draft';
  body: string;
  label: string;

  constructor(
    readonly draftId: string,
    readonly identifier: string,
    body: string,
    label: string,
  ) {
    this.body = body;
    this.label = label;
  }
}

export interface ReviewCommentsDeps {
  drafts: Drafts;
  /**
   * The review document a URI is: a diff side (scheme itervox-review), or,
   * in a window on an issue's worktree, one of its changed files on disk;
   * null for anything else.
   */
  doc(uri: vscode.Uri): ReviewDoc | null;
  /** The hunks of a document's file, or null when git cannot say. */
  hunks(doc: ReviewDoc): Promise<Hunks | null>;
  /** How a worktree file stands against the document's head commit (undefined: git cannot say). */
  worktreeState?(doc: ReviewDoc): Promise<WorktreeFileState | undefined>;
  /** The issue's title and branch, kept with its draft. */
  meta(identifier: string): { title?: string; branch?: string };
  /** The issue's draft changed. */
  onChange(identifier: string): void;
}

interface Tracked {
  identifier: string;
  uri: string;
  start: number;
  end: number;
}

export class ReviewComments implements vscode.Disposable {
  readonly #deps: ReviewCommentsDeps;
  readonly #controller: vscode.CommentController;
  readonly #threads = new Map<vscode.CommentThread, Tracked>();

  constructor(deps: ReviewCommentsDeps) {
    this.#deps = deps;
    this.#controller = vscode.comments.createCommentController(
      COMMENT_CONTROLLER,
      'Itervox review',
    );
    this.#controller.options = {
      prompt: 'Comment for the agent',
      placeHolder: 'What should the agent change here? It gets these lines with your comment.',
    };
    this.#controller.commentingRangeProvider = {
      provideCommentingRanges: (document) => this.#ranges(document),
    };
  }

  dispose(): void {
    this.#threads.clear();
    this.#controller.dispose();
  }

  async #ranges(document: vscode.TextDocument): Promise<vscode.Range[]> {
    const doc = this.#deps.doc(document.uri);
    const hunks = doc ? await this.#deps.hunks(doc) : null;
    if (!doc || !hunks) return [];
    const last = Math.max(0, document.lineCount - 1);
    return commentableLines(doc, hunks).map(
      ([a, b]) => new vscode.Range(Math.min(a - 1, last), 0, Math.min(b - 1, last), 0),
    );
  }

  #note(c: DraftComment, doc: ReviewDoc): DraftNote {
    const label =
      c.head !== '' && c.head !== doc.head ? `Draft · written on ${c.head.slice(0, 7)}` : 'Draft';
    return new DraftNote(c.id, doc.identifier, c.body, label);
  }

  #track(thread: vscode.CommentThread, t: Tracked): void {
    this.#threads.set(thread, t);
    thread.label = `Review of ${t.identifier}`;
    thread.contextValue = 'draft';
    thread.canReply = true;
  }

  /** Shows the issue's draft comments that belong on `document` (once per document). */
  showDrafts(document: vscode.TextDocument): void {
    const doc = this.#deps.doc(document.uri);
    const draft = doc ? this.#deps.drafts.get(doc.identifier) : undefined;
    if (!doc || !draft) return;
    const uri = document.uri.toString();
    const side = sideOf(doc);
    const groups = new Map<string, DraftComment[]>();
    for (const c of draft.comments) {
      if (c.path !== doc.path || c.side !== side) continue;
      const key = `${String(c.startLine ?? c.line)}:${String(c.line)}`;
      groups.set(key, [...(groups.get(key) ?? []), c]);
    }
    const lines = Math.max(1, document.lineCount);
    for (const [key, comments] of groups) {
      const [start, end] = key.split(':').map(Number);
      const shown = [...this.#threads.values()].some(
        (t) => t.uri === uri && t.start === start && t.end === end,
      );
      if (shown) continue;
      const thread = this.#controller.createCommentThread(
        document.uri,
        new vscode.Range(Math.min(start, lines) - 1, 0, Math.min(end, lines) - 1, 0),
        comments.map((c) => this.#note(c, doc)),
      );
      thread.collapsibleState = vscode.CommentThreadCollapsibleState.Expanded;
      this.#track(thread, { identifier: doc.identifier, uri, start, end });
    }
  }

  /** A comment written on the diff ("Add to review"): kept in the issue's draft. */
  async add(reply: vscode.CommentReply): Promise<void> {
    // A command anything can run: only a comment widget's reply is taken.
    const thread = (reply as Partial<vscode.CommentReply> | undefined)?.thread;
    if (!thread?.uri || !thread.range || typeof reply.text !== 'string') return;
    const doc = this.#deps.doc(thread.uri);
    if (!doc) {
      void vscode.window.showWarningMessage('Itervox: comments go on a review’s diff only.');
      return;
    }
    const problem = commentProblem(reply.text, this.#deps.drafts.count(doc.identifier));
    if (problem) {
      void vscode.window.showWarningMessage(`Itervox: ${problem}`);
      return;
    }
    const start = thread.range.start.line + 1;
    const end = Math.max(start, thread.range.end.line + 1);
    const side = sideOf(doc);
    // The file itself, in a worktree: are these the commit's lines? Not with
    // edits not saved yet (the lines are the editor's), and unknown counts as no.
    const onDisk = doc.worktree === true && side === 'RIGHT';
    const unsaved = vscode.workspace.textDocuments.some(
      (d) => d.uri.toString() === thread.uri.toString() && d.isDirty,
    );
    const [text, hunks, state] = await Promise.all([
      this.#text(thread.uri),
      this.#deps.hunks(doc),
      onDisk && !unsaved ? this.#deps.worktreeState?.(doc).catch(() => undefined) : undefined,
    ]);
    const quote = text !== null && hunks ? quoteLines(text, start, end, side, hunks) : '';
    const c = await this.#deps.drafts.add(doc.identifier, this.#deps.meta(doc.identifier), {
      path: doc.path,
      side,
      line: end,
      ...(start < end ? { startLine: start } : {}),
      body: reply.text.trim(),
      quote,
      head: doc.head,
      ...(onDisk ? { worktree: state ?? 'changed' } : {}),
    });
    this.#track(thread, { identifier: doc.identifier, uri: thread.uri.toString(), start, end });
    thread.comments = [...thread.comments, this.#note(c, doc)];
    this.#deps.onChange(doc.identifier);
  }

  async #text(uri: vscode.Uri): Promise<string | null> {
    try {
      return (await vscode.workspace.openTextDocument(uri)).getText();
    } catch {
      return null;
    }
  }

  /** Deletes one draft comment. */
  async remove(note: DraftNote): Promise<void> {
    await this.#deps.drafts.remove(note.identifier, [note.draftId]);
    this.forget(note.identifier, [note.draftId]);
    this.#deps.onChange(note.identifier);
  }

  /** Takes the comments `ids` (all of the issue's without) off the diffs; a thread left empty goes. */
  forget(identifier: string, ids?: readonly string[]): void {
    for (const [thread, t] of [...this.#threads]) {
      if (t.identifier !== identifier) continue;
      const left = ids
        ? thread.comments.filter((c) => !(c instanceof DraftNote) || !ids.includes(c.draftId))
        : [];
      if (left.length === 0) {
        this.#threads.delete(thread);
        thread.dispose();
      } else if (left.length !== thread.comments.length) thread.comments = left;
    }
  }
}
