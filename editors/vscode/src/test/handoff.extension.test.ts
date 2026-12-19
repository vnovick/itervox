// Handing a window over to the one it opens on an issue's worktree, with
// the extension's wiring (the stand-in `vscode`), real git and a fake
// daemon (worktreeWorld.ts). The editor's global storage reaches another
// window a moment after a write (VS Code relays it through its main
// process): a window that starts, or gets the focus, before its handoff
// arrives still takes it and opens the review. And a token stored for the
// project folder (a daemon whose own token the editor cannot read) goes on
// from the project's window to a worktree's, and from that one to the next
// worktree's, never to another project's daemon.

import assert from 'node:assert/strict';
import { pathToFileURL } from 'node:url';
import { after, before, describe, it } from 'node:test';
import { CONNECTION_KEY, CONNECTION_MS, HANDOFFS_KEY } from '../handoff';
import {
  GlobalBus,
  fakeVscode,
  loadExtension,
  type FakeUri,
  type FakeTreeView,
} from './fakeVscode';
import { WORLD_TOKEN, sleep, until, worktreeWorld, type WorktreeWorld } from './worktreeWorld';

type Fake = ReturnType<typeof fakeVscode>;
const OPTS = { watchMs: 50, idleMs: 50, review: { intervalMs: 600_000, pokeMs: 10 } };
const diffs = (f: Fake) =>
  f.executed.filter((c) => c[0] === 'vscode.diff') as [string, FakeUri, FakeUri, string][];
const ready = (f: Fake) =>
  f.treeViews.get('itervox.crew.ready') as FakeTreeView<{ kind: string; identifier: string }>;
const dispose = (f: Fake | undefined) => {
  for (const d of f?.context.subscriptions ?? []) d.dispose();
};

describe('a handoff that reaches the new window a moment late', () => {
  let w: WorktreeWorld;
  const bus = new GlobalBus(400);
  let one: Fake;
  let two: Fake | undefined;
  const window = (folder: string, name: string): Fake => {
    const f = fakeVscode({
      folders: [{ uri: pathToFileURL(folder).href, name }],
      files: new Map(),
      globalBus: bus,
    });
    loadExtension(f.api).activate(f.context as never, {
      ...OPTS,
      registryDir: w.reg,
      home: w.home,
    });
    return f;
  };

  before(async () => {
    delete process.env.ITERVOX_API_TOKEN;
    w = await worktreeWorld('late');
    one = window(w.project, 'project');
    await until(() => (ready(one).provider.getChildren() as unknown[]).length === 1, 'the list');
  });

  after(async () => {
    dispose(one);
    dispose(two);
    bus.close();
    await w.close();
  });

  it('is taken by a window that started before it arrived', async () => {
    await one.commands.get('itervox.crew.review.openWorktree')?.({ identifier: 'ENG-42' });
    assert.equal(one.executed.filter((c) => c[0] === 'vscode.openFolder').length, 1);
    const t = (two = window(w.tree, 'ENG-42'));
    assert.equal(t.globalState.get(HANDOFFS_KEY), undefined, 'not here yet when it starts');
    await until(() => diffs(t).length > 0, 'the review opened once the handoff arrived', 5000);
    await until(() => !bus.delivered.has(HANDOFFS_KEY), 'taken once, everywhere');
    assert.ok(t.messages.some((m) => m.startsWith("Itervox: this window is ENG-42's worktree")));
  });

  it('is taken by a window VS Code brought forward before it arrived', async () => {
    const t = two as Fake;
    const before = diffs(t).length;
    await one.commands.get('itervox.crew.review.openWorktree')?.({ identifier: 'ENG-42' });
    t.focus(); // VS Code brings the window on the worktree forward at once
    await sleep(100);
    assert.equal(diffs(t).length, before, 'not here yet');
    await until(() => diffs(t).length > before, 'the review opened once it arrived', 5000);
    await until(() => !bus.delivered.has(HANDOFFS_KEY), 'taken once');
  });
});

describe('a token stored for the project goes on from window to window', () => {
  let w: WorktreeWorld;
  const secrets = new Map<string, string>();
  const globalState = new Map<string, unknown>();
  const opened: Fake[] = [];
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
    opened.push(f);
    return f;
  };
  const tooltip = (f: Fake) => String(f.statusItems[0]?.tooltip ?? '');

  before(async () => {
    delete process.env.ITERVOX_API_TOKEN;
    w = await worktreeWorld('chain');
    // The Itervox app started the daemon: its token is in no file the editor reads.
    w.writeRecord({ token_source: 'supervisor', token_file: '' });
    secrets.set(`itervox.crew.token:${pathToFileURL(w.project).href}`, WORLD_TOKEN);
    w.daemon.unpushed = true;
  });

  after(async () => {
    for (const f of opened) dispose(f);
    await w.close();
  });

  it('from the project’s window to a worktree’s, and from there to the next worktree’s', async () => {
    const one = window(w.project, 'project');
    await until(() => tooltip(one).includes('Token: the token stored'), 'the project connected');
    await one.commands.get('itervox.crew.review.openWorktree')?.({ identifier: 'ENG-42' });
    const left = globalState.get(HANDOFFS_KEY) as { source: string }[];
    assert.equal(left[0].source, pathToFileURL(w.project).href);
    dispose(one);

    const two = window(w.tree, 'ENG-42');
    await until(() => diffs(two).length > 0, 'the review in the first worktree');
    assert.match(
      tooltip(two),
      /Token: the token stored with Itervox: Set access token for the folder this window was opened from\./,
    );
    const kept = two.workspaceState.get(CONNECTION_KEY) as { source: string; until: number };
    assert.equal(kept.source, pathToFileURL(w.project).href, 'kept: its token is the project’s');
    assert.ok(kept.until > Date.now() && kept.until <= Date.now() + CONNECTION_MS);
    await two.commands.get('itervox.crew.review.openWorktree')?.({ identifier: 'ENG-43' });
    const next = globalState.get(HANDOFFS_KEY) as { target: string; source: string }[];
    assert.deepEqual(
      next.map((h) => [h.target, h.source]),
      [[w.tree43, pathToFileURL(w.project).href]],
      'the folder whose token is in use, not this one',
    );
    dispose(two);

    const three = window(w.tree43, 'ENG-43');
    await until(
      () => tooltip(three).includes('for the folder this window was opened from'),
      'the second worktree connected with the project’s token',
    );
    assert.equal(three.inputPrompts.length, 0, 'no token was asked for');
    assert.ok(!JSON.stringify([...globalState]).includes(WORLD_TOKEN));
  });
});
