// Review in the editor (src/reviews.ts and its parts) against the stand-in
// `vscode` module, a fake daemon on a local port and a real git checkout:
// a bare "origin" with a base branch and an agent's branch (an added, a
// modified, a deleted, a renamed and a binary file, a path with a space).
// The Ready for review view, the diffs and their contents, line comments
// kept as a draft, sending the review (the request, the toast, a viewer
// token, a refusal), check out, discard, the review link, a newly ready
// issue's notification, the status bar, the Floor's help desk and its
// menu, the Crew view in the bottom panel, and the Waiting on you view.

import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import { mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs';
import { createServer, type Server } from 'node:http';
import type { AddressInfo } from 'node:net';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { pathToFileURL } from 'node:url';
import { after, before, describe, it } from 'node:test';
import { gitEnv } from '../git';
import {
  FakeQuickPick,
  FakeUri,
  FakeWebviewView,
  Range,
  fakeVscode,
  type FakeDocument,
  type FakeTreeView,
  type Note,
} from './fakeVscode';
import { ago } from './sample';

const TOKEN = 'stored-operator-token';
const PR = 'https://github.example.com/acme/app/pull/42';
const sleep = (ms: number) => new Promise((r) => setTimeout(r, ms));

async function until(cond: () => boolean, what: string, ms = 8000): Promise<void> {
  for (const end = Date.now() + ms; !cond(); await sleep(10))
    if (Date.now() > end) assert.fail(`timed out waiting for ${what}`);
}

/** git for setting the repositories up (the extension runs its own). */
const sh = (dir: string, ...args: string[]): string =>
  execFileSync('git', args, {
    cwd: dir,
    env: gitEnv(process.env),
    encoding: 'utf8',
    stdio: ['ignore', 'pipe', 'pipe'],
  }).trim();

const lines = (n: number, upper?: number) =>
  Array.from({ length: n }, (_, i) =>
    i + 1 === upper ? `LINE ${String(i + 1)}` : `line ${String(i + 1)}`,
  )
    .join('\n')
    .concat('\n');

type Node = { kind: string; identifier: string; path?: string; text?: string };
type Item = {
  label: string;
  description?: string;
  contextValue?: string;
  command?: { command: string; arguments?: unknown[] };
};

describe('review in the editor', () => {
  let root = '';
  let agent = '';
  let mine = '';
  let server: Server;
  let base = '';
  const requests: { method: string; path: string }[] = [];
  const reviews: { path: string; body: unknown }[] = [];
  let reviewReply = { status: 202, body: '{}' };
  let scope = 'operator';
  let version = 0;
  const lane: Record<string, unknown>[] = [];
  const issues: Record<string, unknown>[] = [
    {
      identifier: 'ENG-42',
      title: 'Add CSV export',
      state: 'In Review',
      orchestratorState: 'idle',
    },
    { identifier: 'ENG-9', title: 'Not pushed', state: 'In Review', orchestratorState: 'idle' },
    {
      identifier: 'ENG-50',
      title: 'Later',
      state: 'In Progress',
      orchestratorState: 'running',
      branchName: 'feature/eng-50',
    },
  ];
  const state = {
    running: [
      { identifier: 'ENG-50', kind: 'worker', backend: 'claude', title: 'Later' },
    ] as unknown[],
    retrying: [],
    paused: [],
    inputRequired: [],
    completionState: 'In Review',
    activeStates: ['Todo', 'In Progress'],
    terminalStates: ['Done', 'Cancelled'],
    history: [
      {
        identifier: 'ENG-42',
        finishedAt: ago(60_000, Date.now()),
        status: 'succeeded',
        kind: 'worker',
        title: 'Add CSV export',
        prUrl: PR,
        prOutcome: 'open',
      },
    ] as unknown[],
    capabilities: ['review_continue'],
    maxConcurrentAgents: 3,
    feedSeq: 5,
  };
  const files = new Map<string, string>();
  let FOLDER = '';
  let fake: ReturnType<typeof fakeVscode>;
  const count = (path: string) => requests.filter((r) => r.path === path).length;
  const readyView = () => fake.treeViews.get('itervox.crew.ready') as FakeTreeView<Node>;
  const item = (node: Node) => readyView().provider.getTreeItem(node) as unknown as Item;
  const roots = async () => (await readyView().provider.getChildren()) as Node[];
  const issueNode = async (id: string) => {
    const n = (await roots()).find((x) => x.identifier === id);
    assert.ok(n, `${id} is listed`);
    return n;
  };
  const kids = async (id: string) =>
    (await readyView().provider.getChildren(await issueNode(id))) as Node[];
  const notesLike = (re: RegExp): Note[] => fake.notes.filter((n) => re.test(n.text));
  const drafts = () =>
    (fake.workspaceState.get('itervox.crew.reviewDrafts') ?? {}) as Record<
      string,
      { comments: Record<string, unknown>[] }
    >;
  const diffs = () => fake.executed.filter((c) => c[0] === 'vscode.diff');
  const controller = () => fake.controllers[0];

  before(async () => {
    delete process.env.ITERVOX_API_TOKEN;
    root = mkdtempSync(join(tmpdir(), 'itervox-crew-review-'));
    const origin = join(root, 'origin.git');
    agent = join(root, 'agent');
    mine = join(root, 'mine');
    sh(root, 'init', '--quiet', '--bare', '-b', 'main', origin);
    sh(root, 'clone', '--quiet', origin, agent);
    sh(agent, 'config', 'user.email', 'agent@example.com');
    sh(agent, 'config', 'user.name', 'Agent');
    writeFileSync(join(agent, 'keep.ts'), lines(20));
    writeFileSync(join(agent, 'gone.ts'), 'bye\n');
    writeFileSync(join(agent, 'old name.ts'), 'one\ntwo\nthree\nfour\nfive\nsix\n');
    writeFileSync(join(agent, 'logo.bin'), Buffer.from([0, 1, 2, 3]));
    sh(agent, 'add', '-A');
    sh(agent, 'commit', '--quiet', '-m', 'base');
    sh(agent, 'push', '--quiet', 'origin', 'main');
    sh(agent, 'switch', '--quiet', '-c', 'itervox/eng-42');
    writeFileSync(join(agent, 'keep.ts'), `${lines(20, 3)}line 21\n`);
    sh(agent, 'rm', '--quiet', 'gone.ts');
    mkdirSync(join(agent, 'src'));
    sh(agent, 'mv', 'old name.ts', 'src/new name.ts');
    writeFileSync(join(agent, 'src/new name.ts'), 'one\ntwo\nthree\nfour\nfive\nsix\nseven\n');
    mkdirSync(join(agent, 'docs'));
    writeFileSync(join(agent, 'docs/read me.md'), '# Read me\n\nhello\n');
    writeFileSync(join(agent, 'logo.bin'), Buffer.from([0, 9, 9, 3]));
    sh(agent, 'add', '-A');
    sh(agent, 'commit', '--quiet', '-m', 'CSV export');
    sh(agent, 'push', '--quiet', 'origin', 'itervox/eng-42');
    sh(agent, 'switch', '--quiet', '-c', 'feature/eng-50', 'main');
    writeFileSync(join(agent, 'later.ts'), 'later\n');
    sh(agent, 'add', '-A');
    sh(agent, 'commit', '--quiet', '-m', 'later');
    sh(agent, 'push', '--quiet', 'origin', 'feature/eng-50');
    sh(root, 'clone', '--quiet', origin, mine);
    FOLDER = pathToFileURL(mine).href;

    server = createServer((req, res) => {
      const url = new URL(req.url ?? '/', 'http://daemon.test');
      requests.push({ method: req.method ?? '', path: url.pathname });
      res.setHeader('Content-Type', 'application/json');
      if (req.headers.authorization !== `Bearer ${TOKEN}`) {
        res.statusCode = 401;
        res.end(JSON.stringify({ error: { code: 'unauthorized', message: 'no token' } }));
        return;
      }
      const review = /^\/api\/v1\/issues\/([^/]+)\/review-continue$/.exec(url.pathname);
      if (req.method === 'POST' && review) {
        let body = '';
        req.on('data', (c: Buffer) => (body += c.toString()));
        req.on('end', () => {
          reviews.push({ path: url.pathname, body: JSON.parse(body) as unknown });
          res.statusCode = reviewReply.status;
          res.end(reviewReply.body);
        });
        return;
      }
      const one = /^\/api\/v1\/issues\/([^/]+)(\/diff)?$/.exec(url.pathname);
      if (one) {
        const id = decodeURIComponent(one[1]);
        if (one[2]) {
          res.end(JSON.stringify({ identifier: id, base: 'origin/main', files: [] }));
          return;
        }
        const row = issues.find((i) => i.identifier === id);
        res.statusCode = row ? 200 : 404;
        res.end(JSON.stringify(row ?? { error: { code: 'not_found', message: 'no issue' } }));
        return;
      }
      switch (url.pathname) {
        case '/api/v1/state':
          res.end(JSON.stringify({ ...state, needsYou: lane }));
          return;
        case '/api/v1/issues':
          res.end(JSON.stringify(issues));
          return;
        case '/api/v1/summary': {
          const etag = `"v${String(version)}"`;
          res.setHeader('ETag', etag);
          if (req.headers['if-none-match'] === etag) {
            res.statusCode = 304;
            res.end();
            return;
          }
          res.end(
            JSON.stringify({
              projectName: 'demo',
              counts: { running: state.running.length, inputRequired: lane.length },
              needsYou: lane,
            }),
          );
          return;
        }
        case '/api/v1/whoami':
          res.end(JSON.stringify({ scope, source: 'token', name: 'vscode' }));
          return;
        default:
          res.statusCode = 404;
          res.end(JSON.stringify({ error: { code: 'not_found', message: 'no route' } }));
      }
    });
    await new Promise<void>((r) => server.listen(0, '127.0.0.1', r));
    base = `http://127.0.0.1:${String((server.address() as AddressInfo).port)}`;
    files.set(`${FOLDER}/.itervox/dashboard_url`, `${base}/\n`);
    fake = fakeVscode({ folders: [{ uri: FOLDER, name: 'mine' }], files });
    fake.secrets.set(`itervox.crew.token:${FOLDER}`, TOKEN);
    const Module = require('node:module') as {
      _load: (request: string, parent: unknown, isMain: boolean) => unknown;
    };
    const load = Module._load;
    Module._load = (request, parent, isMain) =>
      request === 'vscode' ? fake.api : load(request, parent, isMain);
    let ext: typeof import('../extension');
    try {
      ext = require('../extension') as typeof import('../extension');
    } finally {
      Module._load = load;
    }
    ext.activate(fake.context as never, {
      watchMs: 50,
      idleMs: 50,
      review: { intervalMs: 600_000, pokeMs: 10 },
      // No daemon registry here: the daemon is found by its dashboard_url.
      registryDir: join(root, 'no-registry'),
      home: root,
    });
  });

  after(async () => {
    for (const d of fake.context.subscriptions) d.dispose();
    await new Promise((r) => server.close(r));
    rmSync(root, { recursive: true, force: true });
  });

  it('lists the issues ready for review, newest first, and not the one still running', async () => {
    await until(() => (readyView().provider.getChildren() as Node[]).length === 2, 'the list');
    assert.deepEqual(
      (await roots()).map((n) => n.identifier),
      ['ENG-42', 'ENG-9'],
    );
    const it42 = item(await issueNode('ENG-42'));
    assert.equal(it42.label, 'ENG-42 Add CSV export');
    assert.equal(it42.description, 'In Review');
    assert.equal(it42.contextValue, 'review pr');
    assert.equal(readyView().message, undefined);
    assert.equal(count('/api/v1/issues'), 1, 'the tracker list is read once, not per summary tick');
  });

  it('fetches the branch while the view is visible and lists its changed files', async () => {
    readyView().setVisible(true);
    await roots(); // the view draws: the changes load
    await until(
      () => (item({ kind: 'issue', identifier: 'ENG-42' }).description ?? '').startsWith('+'),
      'the changes',
    );
    const it42 = item(await issueNode('ENG-42'));
    assert.equal(it42.description, '+6 \u22122');
    const fileNodes = await kids('ENG-42');
    const rows = fileNodes
      .map((n) => [n.path ?? '', item(n).description ?? ''])
      .sort((a, b) => (a[0] < b[0] ? -1 : 1));
    assert.deepEqual(rows, [
      ['docs/read me.md', 'A +3 \u22120'],
      ['gone.ts', 'D +0 \u22121'],
      ['keep.ts', 'M +2 \u22121'],
      ['logo.bin', 'M binary'],
      ['src/new name.ts', 'R +1 \u22120 · from old name.ts'],
    ]);
    const keep = item(fileNodes.find((n) => n.path === 'keep.ts') as Node);
    assert.deepEqual(keep.command?.command, 'itervox.crew.review.openFile');
    assert.deepEqual(keep.command?.arguments, ['ENG-42', 'keep.ts']);
    // ENG-9's branch is not on the remote.
    await until(
      () => item({ kind: 'issue', identifier: 'ENG-9' }).description === 'not pushed',
      'ENG-9',
    );
    assert.match(
      (await kids('ENG-9'))[0].text ?? '',
      /^its branch itervox\/eng-9 is not on origin yet\. Review it in the app's or the dashboard's review window\.$/,
    );
  });

  let keepBase: FakeUri;
  let keepHead: FakeUri;
  let keepHeadDoc: FakeDocument;

  it('opens a file side by side, both sides from git', async () => {
    await fake.commands.get('itervox.crew.review.openFile')?.('ENG-42', 'keep.ts');
    const call = diffs().at(-1);
    assert.ok(call);
    const [, left, right, title, options] = call as [string, FakeUri, FakeUri, string, unknown];
    assert.equal(title, 'keep.ts (ENG-42)');
    assert.deepEqual(options, { preview: true });
    assert.equal(left.scheme, 'itervox-review');
    assert.equal(right.path, '/keep.ts');
    keepBase = left;
    keepHead = right;
    assert.equal((await fake.openTextDocument(left)).getText(), lines(20));
    keepHeadDoc = await fake.openTextDocument(right);
    assert.equal(keepHeadDoc.getText(), `${lines(20, 3)}line 21\n`);
    // A rename: the old path on the left; a deletion: nothing on the right.
    await fake.commands.get('itervox.crew.review.openFile')?.('ENG-42', 'src/new name.ts');
    const [, rl, rr] = diffs().at(-1) as [string, FakeUri, FakeUri];
    assert.equal(rl.path, '/old name.ts');
    assert.equal((await fake.openTextDocument(rl)).getText(), 'one\ntwo\nthree\nfour\nfive\nsix\n');
    assert.equal(
      (await fake.openTextDocument(rr)).getText(),
      'one\ntwo\nthree\nfour\nfive\nsix\nseven\n',
    );
    await fake.commands.get('itervox.crew.review.openFile')?.('ENG-42', 'gone.ts');
    const [, dl, dr] = diffs().at(-1) as [string, FakeUri, FakeUri];
    assert.equal((await fake.openTextDocument(dl)).getText(), 'bye\n');
    assert.equal((await fake.openTextDocument(dr)).getText(), '');
    // A binary file is not opened as text.
    const before = diffs().length;
    await fake.commands.get('itervox.crew.review.openFile')?.('ENG-42', 'logo.bin');
    assert.equal(diffs().length, before);
    assert.match(fake.messages.at(-1) ?? '', /logo\.bin is a binary file/);
  });

  it('takes comments on the diff’s lines, on both sides, and keeps them as a draft', async () => {
    const c = controller();
    assert.equal(c.id, 'itervox.review');
    assert.equal(c.label, 'Itervox review');
    const ranges = (await c.commentingRangeProvider?.provideCommentingRanges(
      keepHeadDoc,
      {},
    )) as Range[];
    assert.deepEqual(
      ranges.map((r) => [r.start.line, r.end.line]),
      [
        [0, 5],
        [17, 20],
      ],
    );
    const add = async (uri: FakeUri, from: number, to: number, text: string) => {
      const thread = c.createCommentThread(uri, new Range(from - 1, 0, to - 1, 0), []);
      await fake.commands.get('itervox.crew.review.comment')?.({ thread, text });
      return thread;
    };
    const t1 = await add(keepHead, 3, 3, '  Why upper case?  ');
    await add(keepHead, 18, 21, 'Test the last line.');
    const goneBase = (diffs().at(-1) as [string, FakeUri])[1];
    await add(goneBase, 1, 1, 'Keep this file.');
    assert.equal(t1.comments.length, 1);
    assert.equal(t1.comments[0].body, 'Why upper case?');
    assert.equal(t1.comments[0].label, 'Draft');
    assert.equal(t1.label, 'Review of ENG-42');
    const kept = drafts()['ENG-42'].comments.map(({ id: _id, head, ...c2 }) => {
      assert.match(String(head), /^[0-9a-f]{40}$/);
      return c2;
    });
    assert.deepEqual(kept, [
      { path: 'keep.ts', side: 'RIGHT', line: 3, body: 'Why upper case?', quote: '+LINE 3' },
      {
        path: 'keep.ts',
        side: 'RIGHT',
        line: 21,
        startLine: 18,
        body: 'Test the last line.',
        quote: ' line 18\n line 19\n line 20\n+line 21',
      },
      { path: 'gone.ts', side: 'LEFT', line: 1, body: 'Keep this file.', quote: '-bye' },
    ]);
    const it42 = item(await issueNode('ENG-42'));
    assert.equal(it42.description, '+6 \u22122 · 3 comments');
    assert.equal(it42.contextValue, 'review pr draft');
    const keep = (await kids('ENG-42')).find((n) => n.path === 'keep.ts') as Node;
    assert.equal(item(keep).description, 'M +2 \u22121 · 2 comments');
    // An empty comment is refused, and nothing is kept (the editor then
    // closes the empty thread it opened).
    const empty = await add(keepBase, 3, 3, '   ');
    assert.equal(drafts()['ENG-42'].comments.length, 3);
    assert.equal(fake.messages.at(-1), 'Itervox: Type a comment first.');
    assert.equal(empty.comments.length, 0);
    empty.dispose();
  });

  it('shows a kept draft again when its diff opens', async () => {
    const stored = drafts();
    stored['ENG-42'].comments.push({
      id: 'earlier',
      path: 'src/new name.ts',
      side: 'RIGHT',
      line: 7,
      body: 'Seven is enough.',
      quote: '+seven',
      head: '1234567'.padEnd(40, '0'),
    });
    await fake.context.workspaceState.update('itervox.crew.reviewDrafts', stored);
    const threads = controller().threads.length;
    // The renamed file's head side was opened before: open the diff of a
    // fresh document for it (another push of the branch would make one).
    const [, , rr] = diffs().find((d) => (d[2] as FakeUri).path === '/src/new name.ts') as [
      string,
      FakeUri,
      FakeUri,
    ];
    const again = FakeUri.from({
      scheme: 'itervox-review',
      path: rr.path,
      query: rr.query.replace('side=head', 'side=head&x=1'),
    });
    await fake.openTextDocument(again);
    assert.equal(controller().threads.length, threads + 1);
    const t = controller().threads.at(-1);
    assert.equal(t?.comments[0].body, 'Seven is enough.');
    assert.equal(t?.comments[0].label, 'Draft · written on 1234567');
    assert.deepEqual([t?.range.start.line, t?.range.end.line], [6, 6]);
    // Delete it again from its comment.
    await fake.commands.get('itervox.crew.review.deleteComment')?.(t?.comments[0]);
    assert.equal(t?.disposed, true);
    assert.equal(drafts()['ENG-42'].comments.length, 3);
  });

  it('sends the checked comments with a note, as the dashboard does, and keeps the rest', async () => {
    let shown: FakeQuickPick | undefined;
    reviewReply = {
      status: 202,
      body: JSON.stringify({
        agent: { delivery: 'queued', movedTo: 'Todo', queuedAt: new Date().toISOString() },
        pr: { posted: true, prUrl: PR, url: `${PR}#review-1`, comments: 2 },
      }),
    };
    fake.answers.quickPick = (qp) => {
      if (qp.title !== 'Send review to agent: ENG-42') return;
      shown = qp;
      qp.value = '  Looks good otherwise.  ';
      qp.selectedItems = qp.selectedItems.filter((i) => !i.label.startsWith('gone.ts'));
      qp.accept();
    };
    await fake.commands.get('itervox.crew.review.send')?.({ kind: 'issue', identifier: 'ENG-42' });
    assert.ok(shown);
    assert.equal(shown.canSelectMany, true);
    assert.equal(shown.placeholder, 'Overall note (optional)');
    assert.deepEqual(
      shown.items.map((i) => [i.label, i.kind ?? 0]),
      [
        ['gone.ts:1 (base)', 0],
        ['keep.ts:3', 0],
        ['keep.ts:18\u201321', 0],
        ['when it is sent', -1],
        ['Move to Todo', 0],
        ['Also post on the PR', 0],
      ],
    );
    assert.deepEqual(reviews, [
      {
        path: '/api/v1/issues/ENG-42/review-continue',
        body: {
          comments: [
            { path: 'keep.ts', line: 3, side: 'RIGHT', body: 'Why upper case?', quote: '+LINE 3' },
            {
              path: 'keep.ts',
              line: 21,
              side: 'RIGHT',
              startLine: 18,
              startSide: 'RIGHT',
              body: 'Test the last line.',
              quote: ' line 18\n line 19\n line 20\n+line 21',
            },
          ],
          note: 'Looks good otherwise.',
          moveToActive: true,
          alsoPostOnPR: true,
        },
      },
    ]);
    const toast = fake.notes.at(-1);
    assert.deepEqual(toast, {
      level: 'info',
      text: 'Sent to ENG-42: it moves to Todo, and a new run continues with your review.',
      items: ['Open pull request', 'Show the crew'],
      options: undefined,
    });
    assert.deepEqual(
      drafts()['ENG-42'].comments.map((c) => c.path),
      ['gone.ts'],
      'the comment left unchecked stays in the draft',
    );
    assert.ok(
      controller()
        .threads.filter((t) => t.uri.toString() === keepHead.toString())
        .every((t) => t.disposed),
      'the sent comments leave the diff',
    );
  });

  it('explains, and sends nothing, without an operator token', async () => {
    scope = 'viewer';
    fake.inputs.push(TOKEN);
    const whoami = count('/api/v1/whoami');
    await fake.commands.get('itervox.crew.setToken')?.();
    await until(() => count('/api/v1/whoami') > whoami, 'the scope read again');
    await sleep(50);
    const sent = reviews.length;
    await fake.commands.get('itervox.crew.review.send')?.({ kind: 'issue', identifier: 'ENG-42' });
    assert.equal(reviews.length, sent);
    assert.deepEqual(fake.notes.at(-1), {
      level: 'warning',
      text: 'Itervox: sending a review to the agent needs an operator token, so nothing was sent; your draft is kept. Create one with itervox token create --name vscode --scope operator, then set it here.',
      items: ['Set access token'],
      options: undefined,
    });
    // A token the daemon refuses as it sends: the same, and the draft stays.
    scope = 'operator';
    fake.inputs.push(TOKEN);
    await fake.commands.get('itervox.crew.setToken')?.();
    await until(() => count('/api/v1/whoami') > whoami + 1, 'the scope read again');
    reviewReply = {
      status: 403,
      body: JSON.stringify({ error: { code: 'insufficient_scope', message: 'needs operator' } }),
    };
    fake.answers.quickPick = (qp) => {
      if (qp.title === 'Send review to agent: ENG-42') qp.accept();
    };
    await fake.commands.get('itervox.crew.review.send')?.({ kind: 'issue', identifier: 'ENG-42' });
    assert.equal(reviews.length, sent + 1);
    assert.match(fake.notes.at(-1)?.text ?? '', /needs an operator token, so nothing was sent/);
    assert.equal(drafts()['ENG-42'].comments.length, 1);
    fake.answers.quickPick = () => undefined;
  });

  it('opens a review from a link, and says when the branch is not pushed', async () => {
    const handle = (u: string) => fake.uriHandlers[0].handleUri(FakeUri.parse(u));
    const before = diffs().length;
    handle('vscode://itervox.itervox-crew/review?issue=ENG-42');
    await until(() => diffs().length > before, 'the first diff');
    assert.match(String(diffs().at(-1)?.[3]), /\(ENG-42\)$/);
    assert.equal((readyView().reveals.at(-1)?.node as Node | undefined)?.identifier, 'ENG-42');
    assert.deepEqual(readyView().reveals.at(-1)?.options, {
      select: true,
      focus: false,
      expand: true,
    });
    fake.answers.respond = (n) =>
      n.text.startsWith('Itervox: ENG-9:') ? 'Open on the dashboard' : undefined;
    handle('vscode://itervox.itervox-crew/review?issue=ENG-9');
    await until(() => fake.opened.length > 0, 'the dashboard');
    assert.equal(
      notesLike(/^Itervox: ENG-9:/)[0].text,
      "Itervox: ENG-9: its branch itervox/eng-9 is not on origin yet. Review it in the app's or the dashboard's review window.",
    );
    assert.equal(String(fake.opened.at(-1)), `${base}/?issue=ENG-9`);
    fake.answers.respond = () => undefined;
    for (const bad of [
      'vscode://itervox.itervox-crew/review?issue=not%20an%20id',
      'vscode://itervox.itervox-crew/elsewhere?issue=ENG-42',
    ]) {
      handle(bad);
      assert.equal(fake.messages.at(-1), 'Itervox: that link does not name an issue to review.');
    }
  });

  it('counts the reviews in the status bar, and stands them at the Floor’s help desk', async () => {
    const bar = fake.statusItems[0];
    await until(() => bar.text.includes('to review'), 'the status bar');
    assert.equal(bar.text, '$(git-pull-request) 2 to review · 1 working');
    assert.equal(bar.backgroundColor, undefined);
    assert.equal(bar.command, 'itervox.crew.review');
    await fake.commands.get('itervox.crew.show')?.();
    const panel = fake.panels[0];
    type Floor = {
      type: string;
      input?: { help: { identifier: string; state: string; carry?: string }[] };
    };
    await until(() => panel.posted.some((m) => (m as Floor).type === 'floor'), 'the Floor');
    const floor = [...panel.posted].reverse().find((m) => (m as Floor).type === 'floor') as Floor;
    assert.deepEqual(
      floor.input?.help.map((a) => [a.identifier, a.state, a.carry]),
      [
        ['ENG-42', 'done', 'page'],
        ['ENG-9', 'done', 'page'],
      ],
    );
  });

  it('offers what to do with work held at the help desk, the review’s size as its placeholder', async () => {
    let shown: FakeQuickPick | undefined;
    fake.answers.quickPick = (qp) => {
      if (qp.title?.startsWith('ENG-42')) shown = qp;
    };
    fake.panels[0].receive({ type: 'select', identifier: 'ENG-42' });
    await until(() => shown?.placeholder === 'Ready for review: 5 files, +6 \u22122', 'the size');
    assert.ok(shown);
    assert.equal(shown.title, 'ENG-42 · Add CSV export');
    assert.deepEqual(
      shown.items.map((i) => i.label),
      [
        '$(diff) Review changes',
        '$(git-pull-request) Open pull request',
        '$(git-branch) Check out branch',
        '$(link-external) Open on the dashboard',
      ],
    );
    // Check out, with an uncommitted change in the checkout: refused, nothing touched.
    writeFileSync(join(mine, 'keep.ts'), 'mine\n');
    shown.selectedItems = [shown.items[2]];
    shown.accept();
    await until(() => notesLike(/uncommitted changes/).length === 1, 'the refusal');
    assert.equal(
      notesLike(/uncommitted changes/)[0].text,
      'Itervox: your checkout has uncommitted changes, so itervox/eng-42 was not checked out. Commit them or set them aside first; nothing was stashed, reset or discarded.',
    );
    assert.equal(readFileSync(join(mine, 'keep.ts'), 'utf8'), 'mine\n');
    assert.equal(sh(mine, 'rev-parse', '--abbrev-ref', 'HEAD'), 'main');
    sh(mine, 'checkout', '--quiet', '--', 'keep.ts');
    await fake.commands.get('itervox.crew.review.checkout')?.({
      kind: 'issue',
      identifier: 'ENG-42',
    });
    assert.equal(
      fake.messages.at(-1),
      'Checked out itervox/eng-42, tracking origin/itervox/eng-42.',
    );
    assert.equal(sh(mine, 'rev-parse', '--abbrev-ref', 'HEAD'), 'itervox/eng-42');
    assert.equal(sh(mine, 'rev-parse', 'HEAD'), sh(agent, 'rev-parse', 'itervox/eng-42'));
    fake.answers.quickPick = () => undefined;
  });

  it('announces an issue once it becomes ready, with its size', async () => {
    state.running = [];
    state.history.push({
      identifier: 'ENG-50',
      finishedAt: new Date().toISOString(),
      status: 'succeeded',
      kind: 'worker',
      prUrl: 'https://github.example.com/acme/app/pull/50',
      prOutcome: 'open',
    });
    Object.assign(issues[2], { state: 'In Review', orchestratorState: 'idle' });
    version++;
    await until(() => notesLike(/^ENG-50 is ready/).length === 1, 'the notification');
    assert.deepEqual(notesLike(/^ENG-50 is ready/)[0], {
      level: 'info',
      text: 'ENG-50 is ready for your review: Later · 1 file, +1 \u22120',
      items: ['Review', 'Open pull request'],
      options: undefined,
    });
    assert.equal(
      notesLike(/is ready for your review/).length,
      1,
      'what was ready before is not announced',
    );
    assert.equal(fake.statusItems[0].text, '$(git-pull-request) 3 to review · 0 working');
    await sleep(100);
    assert.equal(notesLike(/^ENG-50 is ready/).length, 1, 'once per change');
  });

  it('lists who waits on you, and answers from the list', async () => {
    lane.push({
      kind: 'question',
      identifier: 'DEMO-4',
      sessionId: 'session-4',
      title: 'Pick a format',
      summary: 'JSON or YAML?',
      waitingSince: ago(90_000, Date.now()),
    });
    version++;
    const view = fake.treeViews.get('itervox.crew.waiting') as FakeTreeView<{ kind: string }>;
    await until(() => view.badge?.value === 1, 'the badge');
    const rows = (await view.provider.getChildren()) as { kind: string }[];
    const row = view.provider.getTreeItem(rows[0]) as unknown as Item & {
      tooltip?: string;
      accessibilityInformation?: { label: string };
    };
    assert.equal(row.label, 'DEMO-4 Pick a format');
    assert.equal(row.description, 'Question · 1m');
    assert.equal(row.tooltip, 'JSON or YAML?');
    assert.equal(
      row.accessibilityInformation?.label,
      'DEMO-4 Pick a format, Question, JSON or YAML?',
      'a screen reader hears who, what kind and the question, not the tooltip alone',
    );
    assert.equal(row.command?.command, 'itervox.crew.answer');
    await until(() => fake.statusItems[0].text.startsWith('$(bell-dot)'), 'the status bar');
    assert.equal(fake.statusItems[0].text, '$(bell-dot) 1 needs you · 3 to review · 0 working');
    assert.equal(fake.statusItems[0].backgroundColor?.id, 'statusBarItem.warningBackground');
    await fake.commands.get(row.command.command)?.(...(row.command.arguments ?? []));
    assert.equal(fake.picks.at(-1)?.options.title, 'DEMO-4: Question');
  });

  it('discards a draft, and nothing is sent', async () => {
    const sent = reviews.length;
    fake.answers.respond = (n) =>
      n.text === 'Discard your review of ENG-42?' ? 'Discard' : undefined;
    await fake.commands.get('itervox.crew.review.discard')?.({
      kind: 'issue',
      identifier: 'ENG-42',
    });
    const dialog = fake.notes.find((n) => n.text === 'Discard your review of ENG-42?');
    assert.deepEqual(dialog?.options, {
      modal: true,
      detail: 'Its comment is removed. Nothing is sent.',
    });
    assert.equal(drafts()['ENG-42'], undefined);
    assert.ok(controller().threads.every((t) => t.disposed));
    assert.equal(reviews.length, sent);
    fake.answers.respond = () => undefined;
  });

  it('shows the Floor in the bottom panel, read only while it can be seen', async () => {
    fake.panels[0].dispose();
    const provider = fake.viewProviders.get('itervox.crew.floor');
    assert.ok(provider);
    const view = new FakeWebviewView(true);
    provider.resolveWebviewView(view, {}, {});
    assert.equal(view.webview.options.enableScripts, true);
    assert.deepEqual(
      view.webview.options.localResourceRoots?.map((u) => u.value),
      ['file:///ext/itervox-crew/media'],
    );
    assert.match(view.webview.html, /script-src 'nonce-[A-Za-z0-9+/]{24}'/);
    await until(
      () => view.posted.some((m) => (m as { type: string }).type === 'floor'),
      'the Floor',
    );
    view.setVisible(false);
    await sleep(200);
    const reads = count('/api/v1/state');
    await sleep(2300);
    assert.equal(count('/api/v1/state'), reads, 'nothing is read while the view is hidden');
    view.setVisible(true);
    await until(() => count('/api/v1/state') > reads, 'a read once shown', 1000);
    view.dispose();
  });
});
