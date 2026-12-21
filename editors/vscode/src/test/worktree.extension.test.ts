// Review in the issue's worktree, with the extension's wiring (the
// stand-in `vscode`) and real git (worktreeWorld.ts: a project checkout,
// the agent's worktree of it under the daemon's workspace root with a
// commit and a change not committed, a fake daemon whose diff names that
// worktree, and the daemon registry in a temporary home). The project
// window offers Open worktree, checks the folder the daemon names before it
// opens it, warns while an agent still works there, keeps what it knew when
// the daemon does not answer, and opens the worktree in a new window,
// handing over the daemon and the issue (never a token). The second
// window, on the worktree, connects with no prompt, opens the issue's
// review at once with the file itself on the right of each diff, takes
// comments on its changed lines, checks out no branch, and keeps comments
// on lines not committed off the pull request. A third window, whose
// issue the daemon does not say at first, reads nothing from the project
// folder in its place and asks again.

import assert from 'node:assert/strict';
import { symlinkSync, writeFileSync, mkdirSync } from 'node:fs';
import { join } from 'node:path';
import { pathToFileURL } from 'node:url';
import { after, before, describe, it } from 'node:test';
import { CONNECTION_KEY, HANDOFFS_KEY } from '../handoff';
import { UNKNOWN_WORKTREE } from '../reviewList';
import { UNTRACKED_MAX_FILES } from '../worktree';
import {
  FakeDocument,
  FakeUri,
  Range,
  fakeVscode,
  loadExtension,
  type FakeQuickPick,
  type FakeTreeView,
} from './fakeVscode';
import { WORLD_TOKEN, sh, sleep, until, worktreeWorld, type WorktreeWorld } from './worktreeWorld';

type Fake = ReturnType<typeof fakeVscode>;
const OPTS = { watchMs: 50, idleMs: 50, review: { intervalMs: 600_000, pokeMs: 10 } };

describe('review in the issue’s worktree', () => {
  let w: WorktreeWorld;
  const secrets = new Map<string, string>();
  const globalState = new Map<string, unknown>();
  let one: Fake;
  let two: Fake | undefined;
  let three: Fake | undefined;
  const ready = (f: Fake) =>
    f.treeViews.get('itervox.crew.ready') as FakeTreeView<{ kind: string; identifier: string }>;
  const diffs = (f: Fake) =>
    f.executed.filter((c) => c[0] === 'vscode.diff') as [string, FakeUri, FakeUri, string][];
  const opens = (f: Fake) => f.executed.filter((c) => c[0] === 'vscode.openFolder');
  const window = (folder: string, name: string): Fake => {
    const f = fakeVscode({
      folders: [{ uri: pathToFileURL(folder).href, name }],
      files: new Map(),
      secrets,
      globalState,
    });
    loadExtension(f.api).activate(f.context as never, {
      ...OPTS,
      registryDir: w.reg,
      home: w.home,
    });
    return f;
  };
  const issueItem = (f: Fake, identifier: string) =>
    ready(f).provider.getTreeItem({ kind: 'issue', identifier }) as unknown as {
      contextValue?: string;
      tooltip?: string;
    };
  const kids = (f: Fake, identifier: string) =>
    ready(f).provider.getChildren({ kind: 'issue', identifier }) as {
      kind: string;
      text?: string;
      path?: string;
    }[];

  before(async () => {
    delete process.env.ITERVOX_API_TOKEN;
    w = await worktreeWorld('wt');
    one = window(w.project, 'project');
  });

  after(async () => {
    for (const f of [one, two, three]) for (const d of f?.context.subscriptions ?? []) d.dispose();
    await w.close();
  });

  it('offers Open worktree once the daemon names the issue’s worktree', async () => {
    await until(() => (ready(one).provider.getChildren() as unknown[]).length === 1, 'the list');
    ready(one).setVisible(true);
    ready(one).provider.getChildren(); // the view draws: the changes load
    await until(
      () => /\bworktree\b/.test(issueItem(one, 'ENG-42').contextValue ?? ''),
      'the worktree noted',
    );
    assert.equal(issueItem(one, 'ENG-42').contextValue, 'review worktree');
    assert.match(String(issueItem(one, 'ENG-42').tooltip), new RegExp(`Worktree: ${w.tree}`));
  });

  it('keeps the worktree it knew when the daemon does not answer its diff, and says so', async () => {
    w.daemon.diffStatus['ENG-42'] = 504;
    await one.commands.get('itervox.crew.review.refresh')?.();
    kids(one, 'ENG-42'); // loads again: the diff answers 504
    await until(
      () => w.seen.filter((r) => r.path === '/api/v1/issues/ENG-42/diff').length >= 2,
      'the diff asked again',
    );
    await until(() => kids(one, 'ENG-42')[0]?.text !== 'Fetching the branch…', 'the load');
    assert.equal(
      issueItem(one, 'ENG-42').contextValue,
      'review worktree',
      'a diff the daemon did not answer does not forget the worktree',
    );
    one.answers.respond = () => 'Check out branch';
    const before = opens(one).length;
    await one.commands.get('itervox.crew.review.openWorktree')?.({ identifier: 'ENG-42' });
    const said = one.notes.at(-1);
    assert.equal(
      said?.text,
      "Itervox: the daemon answered 504 (diff_timeout) when asked where ENG-42's worktree is, so nothing was opened. Try again in a moment.",
    );
    assert.deepEqual(said?.items, [], 'not "no worktree": no branch to check out instead');
    assert.equal(opens(one).length, before);
    assert.equal(globalState.has(HANDOFFS_KEY), false);
    one.answers.respond = () => undefined;
    delete w.daemon.diffStatus['ENG-42'];
    await one.commands.get('itervox.crew.review.refresh')?.();
  });

  it('warns before opening a worktree an agent still works in', async () => {
    w.daemon.running = true;
    await one.commands.get('itervox.crew.review.refresh')?.();
    await until(() => one.statusItems[0].text === '$(hubot) 1 working', 'the agent at work');
    one.answers.respond = () => undefined;
    await one.commands.get('itervox.crew.review.openWorktree')?.({
      kind: 'issue',
      identifier: 'ENG-42',
    });
    const warn = one.notes.find((n) => n.text === 'An agent is still working on ENG-42.');
    assert.ok(warn);
    assert.equal(warn.options?.modal, true);
    assert.match(
      warn.options?.detail ?? '',
      /may remove the worktree when ENG-42 is done \(workspace\.auto_clear\)/,
    );
    assert.equal(opens(one).length, 0);
    assert.equal(
      globalState.has(HANDOFFS_KEY),
      false,
      'nothing is handed over when it is not opened',
    );
    w.daemon.running = false;
    await one.commands.get('itervox.crew.review.refresh')?.();
    await until(
      () => one.statusItems[0].text === '$(git-pull-request) 1 to review · 0 working',
      'the agent done',
    );
  });

  it('opens only a worktree that checks out: never home, the project, the root or a folder outside git; a link by its real path', async () => {
    const plain = join(w.root, 'plain');
    mkdirSync(plain);
    for (const [raw, why] of [
      [w.home, 'it is your home folder'],
      [w.project, 'it is the project folder itself'],
      ['/', 'it is the root of the disk'],
      [plain, 'it is not a git checkout'],
      ['worktrees/ENG-42', 'it is not an absolute path'],
    ]) {
      w.daemon.worktreePath['ENG-42'] = raw;
      await one.commands.get('itervox.crew.review.openWorktree')?.({ identifier: 'ENG-42' });
      assert.equal(
        one.notes.at(-1)?.text,
        `Itervox: the daemon names ${raw} as ENG-42's worktree, but ${why}, so it was not opened.`,
      );
      assert.equal(opens(one).length, 0, raw);
      assert.equal(globalState.has(HANDOFFS_KEY), false, raw);
    }
    const link = join(w.root, 'link-to-eng-42');
    symlinkSync(w.tree, link);
    w.daemon.worktreePath['ENG-42'] = link;
    await one.commands.get('itervox.crew.review.openWorktree')?.({ identifier: 'ENG-42' });
    assert.equal((opens(one)[0]?.[1] as FakeUri | undefined)?.fsPath, w.tree, 'its real path');
    const left = globalState.get(HANDOFFS_KEY) as { target: string }[];
    assert.deepEqual(
      left.map((h) => h.target),
      [w.tree],
    );
    delete w.daemon.worktreePath['ENG-42'];
    globalState.delete(HANDOFFS_KEY);
    one.executed.length = 0;
  });

  it('opens the worktree in a new window, handing over the daemon and the issue, never the token', async () => {
    await one.commands.get('itervox.crew.review.openWorktree')?.({
      kind: 'issue',
      identifier: 'ENG-42',
    });
    const open = opens(one);
    assert.equal(open.length, 1);
    assert.equal((open[0][1] as FakeUri).fsPath, w.tree);
    assert.deepEqual(open[0][2], { forceNewWindow: true });
    const handoffs = globalState.get(HANDOFFS_KEY) as Record<string, unknown>[];
    assert.equal(handoffs.length, 1);
    const { expires, ...h } = handoffs[0];
    assert.ok(typeof expires === 'number' && expires > Date.now());
    assert.deepEqual(h, {
      target: w.tree,
      base: w.base,
      source: pathToFileURL(w.project).href,
      workflow: join(w.project, 'WORKFLOW.md'),
      identifier: 'ENG-42',
    });
    assert.ok(!JSON.stringify(handoffs).includes(WORLD_TOKEN));
  });

  it('offers the worktree of an issue whose branch was never pushed', async () => {
    w.daemon.unpushed = true;
    await one.commands.get('itervox.crew.review.refresh')?.();
    await until(
      () => (ready(one).provider.getChildren() as { identifier: string }[]).length === 2,
      'ENG-43 listed',
    );
    const node = { kind: 'issue', identifier: 'ENG-43' };
    ready(one).provider.getChildren(node); // the view draws it expanded: it loads
    const notes = () =>
      ready(one).provider.getChildren(node) as { kind: string; text?: string; icon?: string }[];
    await until(() => notes()[0]?.icon === 'folder-opened', 'the note');
    const note = ready(one).provider.getTreeItem(notes()[0] as never) as unknown as {
      label: string;
      command?: { command: string; arguments?: unknown[] };
    };
    assert.equal(
      note.label,
      'its branch is not on origin yet: open its worktree to review it where its agent worked.',
    );
    assert.deepEqual(note.command?.command, 'itervox.crew.review.openWorktree');
    assert.deepEqual(note.command?.arguments, [{ identifier: 'ENG-43' }]);
    one.answers.respond = () => undefined;
    one.uriHandlers[0].handleUri(
      FakeUri.parse('vscode://itervox.itervox-crew/review?issue=ENG-43'),
    );
    await until(() => one.notes.some((n) => n.text.startsWith('Itervox: ENG-43:')), 'the warning');
    assert.deepEqual(one.notes.find((n) => n.text.startsWith('Itervox: ENG-43:'))?.items, [
      'Open worktree',
      'Open on the dashboard',
    ]);
  });

  it('the new window connects with no prompt and opens the issue’s review, the file itself on the right', async () => {
    for (const d of one.context.subscriptions) d.dispose();
    const t = (two = window(w.tree, 'ENG-42'));
    await until(() => diffs(t).length > 0, 'the first diff');
    assert.equal(globalState.has(HANDOFFS_KEY), false, 'the handoff is taken once');
    await until(
      () => t.messages.some((m) => m.startsWith("Itervox: this window is ENG-42's worktree")),
      'the note on the worktree',
    );
    assert.match(
      t.messages.find((m) => m.startsWith("Itervox: this window is ENG-42's worktree")) ?? '',
      /Itervox may remove this worktree when ENG-42 is done \(workspace\.auto_clear\): commit and push what you want to keep\.$/,
    );
    assert.equal(
      t.workspaceState.get(CONNECTION_KEY),
      undefined,
      'the folder finds its daemon on its own (its workspace root): the handover is not kept',
    );
    await t.commands.get('itervox.crew.review.openFile')?.('ENG-42', 'keep.ts');
    const [, left, right, title] = diffs(t).at(-1) ?? [];
    assert.equal(title, 'keep.ts (ENG-42)');
    assert.equal(right?.scheme, 'file');
    assert.equal(right?.fsPath, join(w.tree, 'keep.ts'));
    assert.equal(left?.scheme, 'itervox-review');
    assert.match(left?.query ?? '', /(^|&)wt=1(&|$)/);
    assert.equal(
      (await t.openTextDocument(left as FakeUri)).getText(),
      'one\ntwo\nthree\nfour\nfive\n',
    );
    assert.equal(
      (await t.openTextDocument(right as FakeUri)).getText(),
      'one\nTWO\nthree\nfour\nfive\nsix\n',
      'the right side is the working tree, the uncommitted line included',
    );
    // The new file the agent has not committed is in the review too.
    const files = kids(t, 'ENG-42');
    assert.deepEqual(files.map((f) => f.path).sort(), ['added.ts', 'clean.ts', 'keep.ts']);
    assert.equal(t.inputPrompts.length, 0, 'no token was asked for');
    assert.ok(
      w.seen.every((r) => r.path === '/api/v1/health' || r.auth === `Bearer ${WORLD_TOKEN}`),
    );
    assert.ok(w.seen.some((r) => r.path === '/api/v1/issues/ENG-42/diff?source=worktree'));
    assert.equal(
      issueItem(t, 'ENG-42').contextValue,
      'reviewHere',
      'no Check out branch or Open worktree in the worktree itself',
    );
  });

  it('opens the review handed over when VS Code brings forward a window already on the worktree', async () => {
    const t = two as Fake;
    const before = diffs(t).length;
    t.focus();
    await sleep(100);
    assert.equal(diffs(t).length, before, 'nothing was handed over: nothing opens');
    globalState.set(HANDOFFS_KEY, [
      {
        target: w.tree,
        base: w.base,
        source: pathToFileURL(w.project).href,
        identifier: 'ENG-42',
        expires: Date.now() + 60_000,
      },
    ]);
    t.focus(false);
    t.focus();
    await until(() => diffs(t).length > before, 'the review');
    assert.equal(globalState.has(HANDOFFS_KEY), false, 'taken once');
  });

  it('takes comments on the file’s changed lines, and reads them again after a save', async () => {
    const t = two as Fake;
    const doc = await t.openTextDocument(FakeUri.file(join(w.tree, 'keep.ts')));
    const c = t.controllers[0];
    const ranges = (await c.commentingRangeProvider?.provideCommentingRanges(doc, {})) as Range[];
    assert.deepEqual(
      ranges.map((r) => [r.start.line, r.end.line]),
      [[0, 5]],
    );
    const thread = c.createCommentThread(doc.uri, new Range(5, 0, 5, 0), []);
    await t.commands.get('itervox.crew.review.comment')?.({ thread, text: 'Why six?' });
    const drafts = t.workspaceState.get('itervox.crew.reviewDrafts') as Record<
      string,
      { comments: Record<string, unknown>[] }
    >;
    const { id: _id, head, ...comment } = drafts['ENG-42'].comments[0];
    assert.equal(head, sh(w.tree, 'rev-parse', 'HEAD'));
    assert.deepEqual(comment, {
      path: 'keep.ts',
      side: 'RIGHT',
      line: 6,
      body: 'Why six?',
      quote: '+six',
      worktree: 'changed',
    });
    // An unchanged file in the worktree takes no comment.
    writeFileSync(join(w.tree, 'other.txt'), 'x\n');
    const other = await t.openTextDocument(FakeUri.file(join(w.tree, 'WORKFLOW.md')));
    assert.deepEqual(await c.commentingRangeProvider?.provideCommentingRanges(other, {}), []);
    // Edited and saved: the changed lines are read again.
    writeFileSync(join(w.tree, 'keep.ts'), 'one\nTWO\nthree\nfour\nfive\nsix\n\n\n\n\n\n\nlast\n');
    t.save(doc);
    const again = (await c.commentingRangeProvider?.provideCommentingRanges(
      new FakeDocument(doc.uri, 'x\n'.repeat(13)),
      {},
    )) as Range[];
    assert.deepEqual(
      again.map((r) => [r.start.line, r.end.line]),
      [[0, 12]],
    );
  });

  it('checks out no branch here, nor in the project folder: it says where and offers the worktree or the project', async () => {
    const t = two as Fake;
    const branch = sh(w.project, 'branch', '--show-current');
    await t.commands.get('itervox.crew.review.refresh')?.();
    await until(
      () => (ready(t).provider.getChildren() as unknown[]).length === 2,
      'ENG-43 listed here',
    );
    kids(t, 'ENG-43'); // its load notes its worktree
    await until(() => /\bworktree\b/.test(issueItem(t, 'ENG-43').contextValue ?? ''), 'noted');
    t.answers.respond = (n) => (n.items.includes('Open project') ? 'Open project' : undefined);
    const before = opens(t).length;
    await t.commands.get('itervox.crew.review.checkout')?.({ identifier: 'ENG-43' });
    const said = t.notes.at(-1);
    assert.equal(
      said?.text,
      `Itervox: this window is ENG-42's worktree, so ENG-43's branch is not checked out here, nor in the project folder ${w.project}, which may be open in another window. Open ENG-43's worktree, or the project, and work there.`,
    );
    assert.deepEqual(said?.items, ['Open worktree', 'Open project']);
    assert.equal((opens(t)[before]?.[1] as FakeUri | undefined)?.fsPath, w.project);
    assert.equal(sh(w.project, 'branch', '--show-current'), branch, 'nothing was switched');
    assert.equal(sh(w.tree, 'branch', '--show-current'), 'itervox/eng-42');
    t.answers.respond = () => undefined;
  });

  it('keeps comments on lines not committed off the pull request, and does not check it by default here', async () => {
    const t = two as Fake;
    w.daemon.pr = true;
    w.daemon.unpushed = false;
    await t.commands.get('itervox.crew.review.refresh')?.();
    await until(
      () => issueItem(t, 'ENG-42').contextValue === 'reviewHere pr draft',
      'the PR and the draft',
    );
    kids(t, 'ENG-42');
    await until(() => kids(t, 'ENG-42').some((k) => k.path === 'clean.ts'), 'its files');
    const st = (await t.openTextDocument(FakeUri.file(join(w.tree, 'clean.ts')))) as FakeDocument;
    const c = t.controllers[0];
    // clean.ts: committed, not changed since, at the PR's head: its lines may go on the PR.
    const ranges = (await c.commentingRangeProvider?.provideCommentingRanges(st, {})) as Range[];
    assert.deepEqual(
      ranges.map((r) => [r.start.line, r.end.line]),
      [[0, 0]],
    );
    await t.commands.get('itervox.crew.review.comment')?.({
      thread: c.createCommentThread(st.uri, new Range(0, 0, 0, 0), []),
      text: 'Name it better.',
    });
    // added.ts: a new file git does not track: never on the PR.
    const added = await t.openTextDocument(FakeUri.file(join(w.tree, 'added.ts')));
    await t.commands.get('itervox.crew.review.comment')?.({
      thread: c.createCommentThread(added.uri, new Range(0, 0, 0, 0), []),
      text: 'Is this needed?',
    });
    type Item = { label: string; detail?: string; option?: string; comment?: { path: string } };
    let shown: { items: Item[]; selected: Item[] } | undefined;
    let refused = '';
    t.answers.quickPick = (qp) => {
      const q = qp as unknown as FakeQuickPick<Item>;
      shown = { items: [...q.items], selected: [...q.selectedItems] };
      const pr = q.items.filter((i) => i.option === 'pr');
      q.selectedItems = [...q.items.filter((i) => i.comment), ...pr];
      q.accept(); // every comment, and the PR: refused
      refused = q.placeholder ?? '';
      q.selectedItems = [...q.items.filter((i) => i.comment && !i.detail), ...pr];
      q.accept();
    };
    await t.commands.get('itervox.crew.review.send')?.({ identifier: 'ENG-42' });
    assert.ok(shown);
    const byPath = new Map(shown.items.filter((i) => i.comment).map((i) => [i.comment?.path, i]));
    assert.equal(byPath.get('keep.ts')?.detail, 'agent only, not on the PR: lines not committed');
    assert.equal(
      byPath.get('added.ts')?.detail,
      'agent only, not on the PR: a new file, not committed',
    );
    assert.equal(byPath.get('clean.ts')?.detail, undefined);
    assert.ok(shown.items.some((i) => i.option === 'pr'));
    assert.ok(
      !shown.selected.some((i) => i.option === 'pr'),
      'Also post on the PR is not checked in a worktree window',
    );
    assert.equal(
      refused,
      'Comments marked agent only cannot go on the PR: uncheck them, or uncheck Also post on the PR',
    );
    await until(() => w.sent.length === 1, 'the review sent');
    const body = w.sent[0].body as { alsoPostOnPR: boolean; comments: { path: string }[] };
    assert.equal(body.alsoPostOnPR, true);
    assert.deepEqual(
      body.comments.map((x) => x.path),
      ['clean.ts'],
    );
    // A pull request whose head moved on since: the comment is no longer its lines.
    await t.commands.get('itervox.crew.review.comment')?.({
      thread: c.createCommentThread(st.uri, new Range(0, 0, 0, 0), []),
      text: 'And document it.',
    });
    w.daemon.prHead = 'f'.repeat(40);
    let detail: string | undefined;
    t.answers.quickPick = (qp) => {
      const q = qp as unknown as FakeQuickPick<Item>;
      detail = q.items.find((i) => i.comment?.path === 'clean.ts')?.detail;
      q.hide();
    };
    await t.commands.get('itervox.crew.review.send')?.({ identifier: 'ENG-42' });
    assert.equal(detail, 'agent only, not on the PR: not the pull request’s head');
    assert.equal(w.sent.length, 1, 'nothing more was sent');
    // Edits not saved yet: the lines are the editor's, not the commit's.
    st.isDirty = true;
    await t.commands.get('itervox.crew.review.comment')?.({
      thread: c.createCommentThread(st.uri, new Range(0, 0, 0, 0), []),
      text: 'On an unsaved line.',
    });
    st.isDirty = false;
    const all = (
      t.workspaceState.get('itervox.crew.reviewDrafts') as Record<
        string,
        { comments: { body: string; worktree?: string }[] }
      >
    )['ENG-42'].comments;
    assert.equal(all.find((x) => x.body === 'On an unsaved line.')?.worktree, 'changed');
    assert.equal(all.find((x) => x.body === 'And document it.')?.worktree, 'clean');
    t.answers.quickPick = () => undefined;
    w.daemon.pr = false;
  });

  it('a window whose issue the daemon does not say yet reads nothing from the project folder, and asks again', async () => {
    for (const d of two?.context.subscriptions ?? []) d.dispose();
    w.daemon.diffStatus['ENG-42'] = 504;
    const t = (three = window(w.tree, 'ENG-42'));
    ready(t).setVisible(true);
    await until(() => (ready(t).provider.getChildren() as unknown[]).length >= 1, 'the list');
    kids(t, 'ENG-42');
    await until(() => kids(t, 'ENG-42')[0]?.text === UNKNOWN_WORKTREE, 'the load waiting');
    delete w.daemon.diffStatus['ENG-42'];
    // Asked again at the next look, not a minute later.
    await t.commands.get('itervox.crew.review.openFile')?.('ENG-42', 'keep.ts');
    const right = diffs(t).at(-1)?.[2];
    assert.equal(right?.scheme, 'file', 'read in the worktree once the daemon says');
    assert.equal(right?.fsPath, join(w.tree, 'keep.ts'));
  });

  it('lists the first new files only, and says how many more there are', async () => {
    const t = three as Fake;
    const extra = join(w.tree, 'generated');
    mkdirSync(extra);
    for (let i = 0; i < UNTRACKED_MAX_FILES + 5; i++)
      writeFileSync(join(extra, `f-${String(i).padStart(4, '0')}.txt`), 'x\n');
    await t.commands.get('itervox.crew.review.refresh')?.();
    kids(t, 'ENG-42');
    await until(() => kids(t, 'ENG-42').length > UNTRACKED_MAX_FILES, 'the long list');
    const list = kids(t, 'ENG-42');
    const last = list.at(-1);
    assert.equal(last?.kind, 'note');
    const listed = list.filter((k) => k.kind === 'file').length;
    assert.ok(listed >= UNTRACKED_MAX_FILES, 'the tracked files and the first new ones');
    assert.match(
      last?.text ?? '',
      /^\d+ more new files are not listed: only the first 200 new files are read\.$/,
    );
  });
});
