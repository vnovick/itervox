// The extension's wiring (src/extension.ts) against a stand-in for the
// `vscode` module (fakeVscode.ts) and a fake daemon on a local port: the
// commands, the panel and its page, the stored token, opening issues, and
// polling only while the panel is visible.

import assert from 'node:assert/strict';
import { createServer, type Server } from 'node:http';
import type { AddressInfo } from 'node:net';
import { after, before, describe, it } from 'node:test';
import { FakeUri, fakeVscode } from './fakeVscode';
import { sampleState } from './sample';

const FOLDER = 'file:///work/demo';
const TOKEN = 'stored-viewer-token';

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

describe('extension', () => {
  let server: Server;
  let base = '';
  const auths: (string | undefined)[] = [];
  const files = new Map<string, string>();
  const fake = fakeVscode({ folders: [{ uri: FOLDER, name: 'demo' }], files });
  const envToken = process.env.ITERVOX_API_TOKEN;
  let ext: typeof import('../extension');

  before(async () => {
    delete process.env.ITERVOX_API_TOKEN;
    server = createServer((req, res) => {
      auths.push(req.headers.authorization);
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
      res.end(JSON.stringify(sampleState(Date.now())));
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
    ext.activate(fake.context as never);
  });

  after(async () => {
    for (const d of fake.context.subscriptions) d.dispose();
    await new Promise((r) => server.close(r));
    if (envToken !== undefined) process.env.ITERVOX_API_TOKEN = envToken;
  });

  it('registers its two commands', () => {
    assert.deepEqual([...fake.commands.keys()].sort(), [
      'itervox.crew.setToken',
      'itervox.crew.show',
    ]);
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
    assert.equal(fake.messages.at(-1), 'Itervox: token stored for demo.');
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
    assert.equal(auths[0], `Bearer ${TOKEN}`);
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

  it('polls only while the panel is visible', async () => {
    const panel = fake.panels[0];
    panel.setVisible(false);
    const hidden = auths.length;
    await sleep(2300);
    assert.equal(auths.length, hidden, 'no request while hidden');
    panel.setVisible(true);
    await until(() => auths.length > hidden, 'a request once shown', 500);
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
    assert.equal(auths.at(-1), undefined, 'no Authorization header without a token');
  });

  it('stops polling when the panel is closed', async () => {
    const panel = fake.panels[0];
    panel.dispose();
    const closed = auths.length;
    await sleep(2300);
    assert.equal(auths.length, closed);
    await fake.commands.get('itervox.crew.show')?.();
    assert.equal(fake.panels.length, 2, 'show opens a new panel after close');
    fake.panels[1].dispose();
  });
});
