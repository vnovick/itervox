// The extension's wiring (src/extension.ts) against a stand-in for the
// `vscode` module (fakeVscode.ts) and a fake daemon on a local port: the
// commands, the panel and its page, the stored token, opening issues,
// polling only while the panel is visible, and the Needs you alerts (the
// status bar, notifications, answering from them, the settings).

import assert from 'node:assert/strict';
import { createServer, type Server } from 'node:http';
import type { AddressInfo } from 'node:net';
import { after, before, describe, it } from 'node:test';
import { FakeUri, fakeVscode, type Note } from './fakeVscode';
import { ago, sampleState } from './sample';

const FOLDER = 'file:///work/demo';
const TOKEN = 'stored-operator-token';

const sleep = (ms: number) => new Promise((r) => setTimeout(r, ms));

interface PostedStatus {
  type: 'status';
  status: { level: string; text: string; action?: string };
}
/** The last status the host posted to the page. */
const lastStatus = (posted: readonly unknown[]): PostedStatus | undefined =>
  [...posted].reverse().find((m): m is PostedStatus => (m as { type: string }).type === 'status');
async function until(cond: () => boolean, what: string, ms = 3000): Promise<void> {
  for (const end = Date.now() + ms; !cond(); await sleep(10))
    if (Date.now() > end) assert.fail(`timed out waiting for ${what}`);
}

interface Row {
  kind: string;
  identifier: string;
  sessionId?: string;
  summary: string;
  waitingSince?: string;
}

describe('extension', () => {
  let server: Server;
  let base = '';
  const requests: { method: string; path: string; auth?: string }[] = [];
  const posts: { path: string; body: unknown }[] = [];
  /** The daemon's Needs you lane; answering a row takes it off. */
  const lane: Row[] = [
    {
      kind: 'question',
      identifier: 'DEMO-4',
      sessionId: 'session-4',
      summary: 'Which of the two formats should stay?',
      waitingSince: ago(90_000, Date.now()),
    },
  ];
  let laneVersion = 0;
  let scope = 'operator';
  /** false: the summary counts the waiting requests but does not list them (an older daemon). */
  let listed = true;
  const ask = (row: Row) => {
    lane.push(row);
    laneVersion++;
  };
  const files = new Map<string, string>();
  const fake = fakeVscode({ folders: [{ uri: FOLDER, name: 'demo' }], files });
  const envToken = process.env.ITERVOX_API_TOKEN;
  let ext: typeof import('../extension');
  /** Requests to `path` so far. */
  const count = (path: string) => requests.filter((r) => r.path === path).length;
  const notesAbout = (id: string): Note[] => fake.notes.filter((n) => n.text.startsWith(id));

  before(async () => {
    delete process.env.ITERVOX_API_TOKEN;
    server = createServer((req, res) => {
      const url = new URL(req.url ?? '/', 'http://daemon.test');
      requests.push({
        method: req.method ?? '',
        path: url.pathname,
        auth: req.headers.authorization,
      });
      res.setHeader('Content-Type', 'application/json');
      if (req.headers.authorization !== `Bearer ${TOKEN}`) {
        res.statusCode = 401;
        res.end(
          JSON.stringify({
            error: { code: 'unauthorized', message: 'missing or invalid bearer token' },
          }),
        );
        return;
      }
      const answered = /^\/api\/v1\/issues\/([^/]+)\/provide-input$/.exec(url.pathname);
      if (req.method === 'POST' && answered) {
        let body = '';
        req.on('data', (c: Buffer) => (body += c.toString()));
        req.on('end', () => {
          posts.push({ path: url.pathname, body: JSON.parse(body) as unknown });
          const id = decodeURIComponent(answered[1]);
          const i = lane.findIndex((r) => r.identifier === id);
          if (i >= 0) {
            lane.splice(i, 1);
            laneVersion++;
          }
          res.statusCode = 202;
          res.end(JSON.stringify({ ok: true, identifier: id }));
        });
        return;
      }
      switch (url.pathname) {
        case '/api/v1/state':
          res.end(JSON.stringify({ ...sampleState(Date.now()), needsYou: lane }));
          return;
        case '/api/v1/summary': {
          const etag = `"lane-${String(laneVersion)}-${String(listed)}"`;
          res.setHeader('ETag', etag);
          if (req.headers['if-none-match'] === etag) {
            res.statusCode = 304;
            res.end();
            return;
          }
          res.end(
            JSON.stringify({
              etag: etag.slice(1, -1),
              projectName: 'demo',
              counts: { running: 3, inputRequired: lane.length },
              ...(listed ? { needsYou: lane } : {}),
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
    // The extension, with `vscode` answered by the stand-in.
    const Module = require('node:module') as {
      _load: (request: string, parent: unknown, isMain: boolean) => unknown;
    };
    const load = Module._load;
    Module._load = (request, parent, isMain) =>
      request === 'vscode' ? fake.api : load(request, parent, isMain);
    try {
      ext = require('../extension') as typeof import('../extension');
    } finally {
      Module._load = load;
    }
    // The review list reads the state when the summary changes (pokeMs after
    // it), and otherwise not within these tests.
    ext.activate(fake.context as never, {
      watchMs: 50,
      idleMs: 50,
      review: { intervalMs: 600_000, pokeMs: 10 },
      // No daemon registry here: the daemon is found by its dashboard_url.
      registryDir: '/nonexistent/itervox-crew-test/daemons',
      home: '/nonexistent/itervox-crew-test',
    });
  });

  let deactivated = false;
  after(async () => {
    if (!deactivated) for (const d of fake.context.subscriptions) d.dispose();
    await new Promise((r) => server.close(r));
    if (envToken !== undefined) process.env.ITERVOX_API_TOKEN = envToken;
  });

  it('registers its commands', () => {
    assert.deepEqual([...fake.commands.keys()].sort(), [
      'itervox.crew.answer',
      'itervox.crew.hub.connect',
      'itervox.crew.hub.disconnect',
      'itervox.crew.needsYou',
      'itervox.crew.openDashboard',
      'itervox.crew.projects.open',
      'itervox.crew.projects.openDashboard',
      'itervox.crew.projects.refresh',
      'itervox.crew.review',
      'itervox.crew.review.checkout',
      'itervox.crew.review.comment',
      'itervox.crew.review.deleteComment',
      'itervox.crew.review.discard',
      'itervox.crew.review.openFile',
      'itervox.crew.review.openPR',
      'itervox.crew.review.openWorktree',
      'itervox.crew.review.refresh',
      'itervox.crew.review.send',
      'itervox.crew.setToken',
      'itervox.crew.show',
    ]);
  });

  it('contributes every command it registers, and the views it fills', () => {
    const pkg = require('../../package.json') as {
      contributes: { commands: { command: string }[]; views: Record<string, { id: string }[]> };
    };
    assert.deepEqual(
      pkg.contributes.commands.map((c) => c.command).sort(),
      [...fake.commands.keys()].sort(),
    );
    const views = Object.values(pkg.contributes.views).flatMap((v) => v.map((x) => x.id));
    assert.deepEqual(views.sort(), [
      'itervox.crew.floor',
      'itervox.crew.projects',
      'itervox.crew.ready',
      'itervox.crew.waiting',
    ]);
    assert.deepEqual([...fake.treeViews.keys()].sort(), [
      'itervox.crew.projects',
      'itervox.crew.ready',
      'itervox.crew.waiting',
    ]);
    assert.deepEqual([...fake.viewProviders.keys()], ['itervox.crew.floor']);
  });

  it('says in the status bar that the daemon needs a token', async () => {
    const item = fake.statusItems[0];
    assert.equal(item.id, 'itervox.crew.status');
    await until(() => item.visible && item.text === '$(warning) Itervox', 'the warning item');
    assert.equal(item.command, 'itervox.crew.setToken');
    assert.match(item.tooltip ?? '', /^The daemon needs an access token\. Create a viewer token/);
    assert.equal(fake.notes.length, 0, 'no notification before the daemon can be read');
    // The empty views say it with a Set access token button (their welcome), not a bare message.
    await until(
      () =>
        fake.executed.some(
          (c) => c[0] === 'setContext' && c[1] === 'itervox.fix' && c[2] === 'setToken',
        ),
      'the welcome',
    );
    assert.equal(fake.treeViews.get('itervox.crew.waiting')?.message, undefined);
    assert.equal(fake.treeViews.get('itervox.crew.ready')?.message, undefined);
    const pkg = require('../../package.json') as {
      contributes: { viewsWelcome: { view: string; contents: string; when: string }[] };
    };
    for (const view of ['itervox.crew.ready', 'itervox.crew.waiting']) {
      const w = (fix: string) =>
        pkg.contributes.viewsWelcome.find(
          (x) => x.view === view && x.when === `itervox.fix == ${fix}`,
        );
      assert.match(
        w('setToken')?.contents ?? '',
        /\[Set access token\]\(command:itervox\.crew\.setToken\)/,
      );
      assert.match(
        w('connectHub')?.contents ?? '',
        /\[Connect to the hub\]\(command:itervox\.crew\.hub\.connect\)/,
      );
      assert.match(
        w('noDaemon')?.contents ?? '',
        /\[Show the projects\]\(command:itervox\.crew\.projects\.focus\)/,
      );
    }
  });

  it('stores the token for the folder that has the daemon', async () => {
    fake.inputs.push(`  ${TOKEN}  `);
    await fake.commands.get('itervox.crew.setToken')?.();
    assert.deepEqual([...fake.secrets], [[`itervox.crew.token:${FOLDER}`, TOKEN]]);
    assert.match(JSON.stringify(fake.inputPrompts[0]), /"password":true/);
    assert.match(
      JSON.stringify(fake.inputPrompts[0]),
      /itervox token create --name vscode --scope viewer/,
    );
    assert.match(
      JSON.stringify(fake.inputPrompts[0]),
      /itervox token create --name vscode --scope operator/,
    );
    assert.equal(fake.messages.at(-1), 'Itervox: token stored for demo.');
  });

  it('shows who waits on you in the status bar, and says so once in a notification', async () => {
    const item = fake.statusItems[0];
    await until(() => item.text === '$(bell-dot) 1 needs you · 3 working', 'the status bar');
    assert.equal(item.visible, true);
    assert.equal(item.command, 'itervox.crew.needsYou');
    assert.equal(item.backgroundColor?.id, 'statusBarItem.warningBackground');
    assert.match(
      item.tooltip ?? '',
      /DEMO-4 · Question · 1m · Which of the two formats should stay\?/,
    );
    await until(() => notesAbout('DEMO-4').length === 1, 'the notification');
    assert.deepEqual(notesAbout('DEMO-4')[0], {
      level: 'info',
      text: 'DEMO-4 asks: Which of the two formats should stay?',
      items: ['Reply…', 'Open'],
      options: undefined,
    });
    await sleep(100);
    const states = count('/api/v1/state');
    const summaries = count('/api/v1/summary');
    await sleep(300);
    assert.equal(notesAbout('DEMO-4').length, 1, 'one notification per request');
    assert.ok(count('/api/v1/summary') >= summaries + 3, 'the summary is read in the background');
    assert.equal(count('/api/v1/whoami'), 1, 'the scope is read once per token');
    assert.equal(
      count('/api/v1/state'),
      states,
      'while the summary does not change, the background does not read the whole state',
    );
  });

  it('opens the panel beside the editor, and the page gets the Floor', async () => {
    await fake.commands.get('itervox.crew.show')?.();
    assert.equal(fake.panels.length, 1);
    const panel = fake.panels[0];
    assert.equal(panel.viewType, 'itervox.crew');
    assert.deepEqual(panel.showOptions, { viewColumn: -2, preserveFocus: true });
    assert.equal(panel.options.enableScripts, true);
    assert.deepEqual(
      panel.options.localResourceRoots?.map((u) => u.value),
      ['file:///ext/itervox-crew/media'],
    );
    assert.match(panel.webview.html, /script-src 'nonce-[A-Za-z0-9+/]{24}'/);
    assert.match(
      panel.webview.html,
      /src="https:\/\/webview\.test\/ext\/itervox-crew\/media\/itervox-floor\.js"/,
    );

    await until(
      () => panel.posted.some((m) => (m as { type: string }).type === 'floor'),
      'the Floor',
    );
    const status = lastStatus(panel.posted);
    assert.ok(status);
    assert.equal(status.status.level, 'ok');
    assert.equal(status.status.text, `${base} · 3 working · 1 waiting on you · 2 in the lobby`);
    assert.ok(!JSON.stringify(panel.posted).includes(TOKEN), 'the page never gets the token');

    // A page that loads again (hidden, then shown) gets what to show at once.
    const before = panel.posted.length;
    panel.receive({ type: 'ready' });
    assert.deepEqual(
      panel.posted.slice(before).map((m) => (m as { type: string }).type),
      ['status', 'floor'],
    );
    await fake.commands.get('itervox.crew.show')?.();
    assert.equal(fake.panels.length, 1, 'a second show reveals the same panel');
    assert.equal(panel.revealed, 1);
  });

  it('opens a clicked person’s issue on the dashboard', async () => {
    const panel = fake.panels[0];
    panel.receive({ type: 'select', identifier: 'DEMO-1' });
    panel.receive({ type: 'select', identifier: '#12' });
    panel.receive({ type: 'openDashboard' });
    panel.receive({ type: 'select', identifier: 'not an id' });
    panel.receive({ type: 'run', command: 'rm' });
    await until(() => fake.opened.length === 4, 'four links');
    assert.deepEqual(
      fake.opened.map((o) => (o instanceof FakeUri ? `uri ${o.value}` : `string ${o}`)),
      [
        `uri ${base}/?issue=DEMO-1`,
        // As a Uri, the editor would send %2523: the link goes as it is.
        `string ${base}/?issue=%2312`,
        `uri ${base}/`,
        `uri ${base}/`,
      ],
    );
  });

  it('offers the answers when someone at the help desk is clicked', async () => {
    const panel = fake.panels[0];
    const opened = fake.opened.length;
    panel.receive({ type: 'select', identifier: 'DEMO-4' });
    await until(() => fake.picks.length === 1, 'the answers');
    assert.equal(fake.picks[0].options.title, 'DEMO-4: Question');
    assert.equal(fake.picks[0].options.placeHolder, 'Which of the two formats should stay?');
    assert.deepEqual(
      fake.picks[0].items.map((i) => i.label),
      ['$(reply) Reply…', '$(link-external) Open on the dashboard'],
    );
    await sleep(50);
    assert.equal(fake.opened.length, opened, 'dismissed: nothing opens, nothing is sent');
    assert.equal(posts.length, 0);
  });

  it('sends a reply typed from the notification', async () => {
    fake.answers.respond = (n) => (n.text.startsWith('DEMO-8 asks') ? 'Reply…' : undefined);
    fake.inputs.push('  Keep the JSON one.  ');
    const asked = requests.length;
    ask({
      kind: 'question',
      identifier: 'DEMO-8',
      sessionId: 'session-8',
      summary: 'JSON or [YAML](command:workbench.action.terminal.new)?',
      waitingSince: ago(5_000, Date.now()),
    });
    await until(() => posts.length === 1, 'the reply');
    assert.deepEqual(posts[0], {
      path: '/api/v1/issues/DEMO-8/provide-input',
      body: { message: 'Keep the JSON one.' },
    });
    const note = notesAbout('DEMO-8 asks')[0];
    assert.equal(note.text, 'DEMO-8 asks: JSON or [YAML] (command:workbench.action.terminal.new)?');
    const prompt = fake.inputPrompts.at(-1) as { title: string; ignoreFocusOut: boolean };
    assert.equal(prompt.title, 'Reply to DEMO-8');
    assert.equal(prompt.ignoreFocusOut, true);
    // The lane was read again before the answer went (answer.test.ts pins the order).
    const sent = requests.findIndex((r) => r.method === 'POST');
    assert.ok(requests.slice(asked, sent).some((r) => r.path === '/api/v1/state'));
    await until(
      () => fake.messages.includes('Sent to DEMO-8: its agent resumes with your answer.'),
      'the confirmation',
    );
  });

  it('asks again before an approval, and sends only "approve"', async () => {
    let confirm: string | undefined;
    fake.answers.respond = (n) => {
      if (n.text.startsWith('DEMO-7 waits')) return 'Approve…';
      if (n.text === 'Approve DEMO-7?') return confirm;
      return undefined;
    };
    ask({
      kind: 'approval',
      identifier: 'DEMO-7',
      sessionId: 'session-7',
      summary: 'Run `terraform apply`?',
      waitingSince: ago(65_000, Date.now()),
    });
    await until(() => fake.notes.some((n) => n.text === 'Approve DEMO-7?'), 'the dialog');
    const waits = notesAbout('DEMO-7 waits')[0];
    assert.equal(waits.level, 'warning');
    assert.deepEqual(waits.items, ['Approve…', 'Reject', 'Open']);
    const dialog = fake.notes.find((n) => n.text === 'Approve DEMO-7?');
    assert.deepEqual(dialog?.options, {
      modal: true,
      detail: 'Run `terraform apply`?\n\nThe held command runs once.',
    });
    assert.deepEqual(dialog?.items, ['Approve']);
    await sleep(100);
    assert.equal(posts.length, 1, 'cancelled: nothing sent');

    // From the Needs you list, this time confirmed.
    confirm = 'Approve';
    fake.answers.pick = (p) =>
      p.options.title === 'Waiting on you'
        ? p.items.find((i) => i.label.endsWith('DEMO-7'))
        : p.items.find((i) => i.label === '$(check) Approve…');
    await fake.commands.get('itervox.crew.needsYou')?.();
    await until(() => posts.length === 2, 'the approval');
    assert.deepEqual(posts[1], {
      path: '/api/v1/issues/DEMO-7/provide-input',
      body: { message: 'approve' },
    });
    const list = fake.picks.find((p) => p.options.title === 'Waiting on you');
    assert.deepEqual(
      list?.items.map((i) => [i.label, i.description, i.detail]),
      [
        ['$(comment-discussion) DEMO-4', 'Question · 1m', 'Which of the two formats should stay?'],
        ['$(shield) DEMO-7', 'Approval · 1m', 'Run `terraform apply`?'],
      ],
    );
    await until(
      () => fake.messages.includes('Approved DEMO-7: the held command runs once.'),
      'the confirmation',
    );
    fake.answers.pick = () => undefined;
  });

  it('gives a viewer token alerts without answer buttons', async () => {
    fake.answers.respond = () => undefined;
    scope = 'viewer';
    fake.inputs.push(TOKEN); // the same token, stored again: the scope is read again
    await fake.commands.get('itervox.crew.setToken')?.();
    await until(() => count('/api/v1/whoami') === 2, 'the scope read again');
    ask({
      kind: 'question',
      identifier: 'DEMO-9',
      summary: 'Ship on Friday?',
      waitingSince: ago(1_000, Date.now()),
    });
    await until(() => notesAbout('DEMO-9').length === 1, 'the notification');
    assert.deepEqual(notesAbout('DEMO-9')[0].items, ['Open']);
    scope = 'operator';
  });

  it('says so when the daemon counts who waits but does not list them', async () => {
    listed = false; // and so for the rest of the file: no more rows, no more notifications
    const item = fake.statusItems[0];
    await until(
      () => (item.tooltip ?? '').includes('2 waiting; this daemon does not list them'),
      'the count alone',
    );
    assert.equal(item.text, '$(bell-dot) 2 need you · 3 working');
    await fake.commands.get('itervox.crew.needsYou')?.();
    assert.deepEqual(fake.notes.at(-1), {
      level: 'info',
      text: 'Itervox: 2 waiting on you; this daemon does not list them here.',
      items: ['Open dashboard'],
      options: undefined,
    });
  });

  it('polls the state only while the panel is visible', async () => {
    const panel = fake.panels[0];
    panel.setVisible(false);
    await sleep(200); // a read the review list started on the last summary change ends
    const hidden = count('/api/v1/state');
    await sleep(2300);
    assert.equal(count('/api/v1/state'), hidden, 'no state read while hidden');
    panel.setVisible(true);
    await until(() => count('/api/v1/state') > hidden, 'a state read once shown', 500);
  });

  it('asks for a token from the panel, and says when the daemon refuses', async () => {
    const panel = fake.panels[0];
    fake.inputs.push(''); // empty: forget the stored token
    panel.receive({ type: 'setToken' });
    await until(() => fake.secrets.size === 0, 'the token removed');
    assert.equal(fake.messages.at(-1), 'Itervox: removed the token stored for demo.');
    await until(
      () =>
        panel.posted.some(
          (m) => (m as { status?: { action?: string } }).status?.action === 'setToken',
        ),
      'the 401 status',
    );
    assert.equal(lastStatus(panel.posted)?.status.text, 'The daemon needs an access token.');
    assert.equal(requests.at(-1)?.auth, undefined, 'no Authorization header without a token');
    await until(() => fake.statusItems[0].text === '$(warning) Itervox', 'the status bar');
  });

  it('stops polling when the panel is closed', async () => {
    const panel = fake.panels[0];
    panel.dispose();
    await sleep(200); // a read the review list started on the last summary change ends
    const closed = count('/api/v1/state');
    await sleep(2300);
    assert.equal(count('/api/v1/state'), closed);
    await fake.commands.get('itervox.crew.show')?.();
    assert.equal(fake.panels.length, 2, 'show opens a new panel after close');
    fake.panels[1].dispose();
  });

  it('says the daemon is not running, rather than vanishing, when it stops', async () => {
    const item = fake.statusItems[0];
    const url = `${FOLDER}/.itervox/dashboard_url`;
    const saved = files.get(url);
    files.delete(url); // the daemon removes it when it stops
    await until(() => item.text === '$(circle-slash) Itervox', 'the not-running item');
    assert.equal(item.visible, true);
    await until(
      () =>
        fake.executed.some(
          (c) => c[0] === 'setContext' && c[1] === 'itervox.fix' && c[2] === 'noDaemon',
        ),
      'the welcome on how to start one',
    );
    assert.match(String(item.tooltip), /No running Itervox daemon found for .*Start itervox/);
    assert.equal(item.command, 'itervox.crew.show');
    if (saved !== undefined) files.set(url, saved);
    await until(() => item.text !== '$(circle-slash) Itervox', 'back once the daemon runs');
  });

  it('turns the status bar and the notifications off with their settings', async () => {
    const item = fake.statusItems[0];
    fake.setSetting('itervox.crew.statusBar', false);
    assert.equal(item.visible, false);
    fake.setSetting('itervox.crew.notifications', false);
    const reads = count('/api/v1/summary');
    await sleep(300);
    assert.equal(count('/api/v1/summary'), reads, 'nothing is read with both off');
    fake.setSetting('itervox.crew.statusBar', true);
    await until(() => count('/api/v1/summary') > reads, 'reading again');
    await until(() => item.visible, 'the item back');
  });

  it('reads nothing once deactivated, though its panel closes after its reads were stopped', async () => {
    await fake.commands.get('itervox.crew.show')?.();
    const panel = fake.panels.at(-1);
    assert.ok(panel?.visible);
    const before = count('/api/v1/state');
    await until(() => count('/api/v1/state') > before, 'the panel reading');
    // VS Code disposes the subscriptions in order: the reads stop, then the panel closes.
    for (const d of fake.context.subscriptions) d.dispose();
    deactivated = true;
    await sleep(150); // what was already on its way arrives
    const reads = requests.length;
    await sleep(500);
    assert.equal(requests.length, reads, 'nothing is read after deactivation');
  });
});
