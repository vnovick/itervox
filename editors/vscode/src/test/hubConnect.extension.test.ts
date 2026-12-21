// "Connect to the hub" and "Disconnect from the hub" with the extension's
// wiring (the stand-in `vscode`), a fake hub on a local port and a fake
// program runner for the itervox CLI: no hub, a hub that does not answer,
// another program answering at the hub's address (nothing runs, no token
// is sent), a hub that stops answering as itself while the token is made
// (the new token is never sent or kept), a CLI that cannot be run (Open
// settings), the itervoxPath setting, a token the hub does not take (not
// stored), connected, already connected, forgotten. The window is on a
// folder that is no itervox project: the status bar says nothing there.

import assert from 'node:assert/strict';
import { mkdirSync, mkdtempSync, realpathSync, rmSync, unlinkSync, writeFileSync } from 'node:fs';
import { createServer, type Server } from 'node:http';
import type { AddressInfo } from 'node:net';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { pathToFileURL } from 'node:url';
import { after, before, describe, it } from 'node:test';
import type { Exec } from '../hub';
import { fakeVscode, loadExtension } from './fakeVscode';

const sleep = (ms: number) => new Promise((r) => setTimeout(r, ms));
const GOOD = 'hub-token-the-hub-takes-0123456789';
const BAD = 'hub-token-of-another-home-0123456789';
const KEY = 'itervox.crew.hubToken:test-machine';
const STARTED = '2026-12-18T09:00:00Z';

describe('connecting to the hub', () => {
  let root = '';
  let reg = '';
  let server: Server;
  let origin = '';
  let healthy = true;
  /** What the health check says of who answers (an older hub: nothing). */
  let identity: Record<string, unknown> = {};
  /** Every request, with its Authorization header. */
  const seen: { path: string; auth?: string }[] = [];
  /** Like the hub's token index, which sees another process's write within 200 ms: refusals first. */
  let staleReads = 0;
  let next: () => ReturnType<Exec> = async () => ({ code: 0, stdout: `${GOOD}\n`, stderr: '' });
  const runs: { file: string; args: readonly string[] }[] = [];
  const exec: Exec = async (file, args) => {
    runs.push({ file, args });
    return next();
  };
  const secrets = new Map<string, string>();
  let fake: ReturnType<typeof fakeVscode>;
  const connect = async () => {
    await fake.commands.get('itervox.crew.projects.refresh')?.(); // forget what was read
    await fake.commands.get('itervox.crew.hub.connect')?.();
  };
  const lock = () =>
    writeFileSync(
      join(reg, 'hub.lock'),
      JSON.stringify({
        schema_version: 1,
        pid: process.pid,
        url: `${origin}/hub/`,
        started_at: STARTED,
      }),
    );

  before(async () => {
    delete process.env.ITERVOX_API_TOKEN;
    root = realpathSync(mkdtempSync(join(tmpdir(), 'itervox-crew-hubconnect-')));
    reg = join(root, 'home', '.itervox', 'daemons');
    mkdirSync(reg, { recursive: true });
    mkdirSync(join(root, 'notes'));
    server = createServer((req, res) => {
      seen.push({ path: req.url ?? '', auth: req.headers.authorization });
      res.setHeader('Content-Type', 'application/json');
      if (req.url === '/hub/api/v1/health') {
        res.statusCode = healthy ? 200 : 503;
        return res.end(JSON.stringify({ status: 'ok', hub: true, ...identity }));
      }
      if (req.headers.authorization === `Bearer ${GOOD}` && staleReads > 0) {
        staleReads--;
        res.statusCode = 401;
        return res.end(JSON.stringify({ error: { code: 'unauthorized', message: 'not yet' } }));
      }
      if (req.headers.authorization !== `Bearer ${GOOD}`) {
        res.statusCode = 401;
        return res.end(JSON.stringify({ error: { code: 'unauthorized', message: 'no' } }));
      }
      if (req.url === '/hub/api/v1/whoami')
        return res.end(JSON.stringify({ principal: { scope: 'operator' }, hub: true }));
      if (req.url === '/hub/api/v1/projects')
        return res.end(JSON.stringify({ hub: {}, projects: [] }));
      res.statusCode = 404;
      return res.end('{}');
    });
    await new Promise<void>((r) => server.listen(0, '127.0.0.1', r));
    origin = `http://127.0.0.1:${String((server.address() as AddressInfo).port)}`;
    fake = fakeVscode({
      folders: [{ uri: pathToFileURL(join(root, 'notes')).href, name: 'notes' }],
      files: new Map(),
      secrets,
    });
    loadExtension(fake.api).activate(fake.context as never, {
      watchMs: 50,
      idleMs: 50,
      review: { intervalMs: 600_000, pokeMs: 10 },
      registryDir: reg,
      home: join(root, 'home'),
      exec,
      hubTokenKey: KEY,
    });
  });

  after(async () => {
    for (const d of fake.context.subscriptions) d.dispose();
    await new Promise((r) => server.close(r));
    rmSync(root, { recursive: true, force: true });
  });

  it('says nothing in the status bar of a window that is no itervox project', async () => {
    await sleep(300);
    assert.equal(fake.statusItems[0].visible, false);
  });

  it('says when no hub serves, and when it does not answer', async () => {
    await connect();
    assert.match(fake.messages.at(-1) ?? '', /^Itervox: no hub serves on this machine\./);
    lock();
    healthy = false;
    await connect();
    assert.equal(
      fake.messages.at(-1),
      `Itervox: the hub at ${origin} is not answering. Is its daemon still running? itervox status lists the daemons on this machine.`,
    );
    healthy = true;
    assert.equal(runs.length, 0);
  });

  it('runs nothing and sends no token when another program answers at the hub’s address', async () => {
    fake.answers.respond = (n) =>
      n.text === 'Connect Itervox Crew to the hub?' ? 'Create hub token' : undefined;
    await fake.context.secrets.store(KEY, GOOD); // a token held from before: not sent there either
    seen.length = 0;
    for (const who of [
      { pid: process.pid, startedAt: '2026-12-18T09:00:01Z' },
      { pid: process.pid + 1, startedAt: STARTED },
    ]) {
      identity = who;
      await connect();
      assert.match(fake.messages.at(-1) ?? '', /^Itervox: the hub at .* is not answering\./);
    }
    assert.equal(runs.length, 0, 'nothing ran');
    assert.ok(seen.length > 0 && seen.every((r) => r.auth === undefined), 'no token was sent');
    await fake.context.secrets.delete(KEY);
    identity = { pid: process.pid, startedAt: STARTED };
  });

  it('neither sends nor keeps the new token when the hub stops answering as itself while it is made', async () => {
    next = async () => {
      identity = { pid: process.pid, startedAt: '2026-12-18T09:30:00Z' }; // another hub now
      return { code: 0, stdout: `${GOOD}\n`, stderr: '' };
    };
    seen.length = 0;
    await connect();
    assert.equal(runs.length, 1, 'the token was made');
    assert.match(
      fake.messages.at(-1) ?? '',
      /^Itervox: the hub at .* stopped answering while the token was made, so the token was not sent there or stored\./,
    );
    assert.ok(
      seen.every((r) => r.auth === undefined),
      'the new token went nowhere',
    );
    assert.equal(secrets.size, 0);
    identity = { pid: process.pid, startedAt: STARTED };
    runs.length = 0;
  });

  it('offers the setting when the CLI cannot be run, and runs the one the setting names', async () => {
    fake.answers.respond = (n) =>
      n.text === 'Connect Itervox Crew to the hub?'
        ? 'Create hub token'
        : n.items.includes('Open settings')
          ? 'Open settings'
          : undefined;
    next = async () => {
      throw Object.assign(new Error('spawn itervox ENOENT'), { code: 'ENOENT' });
    };
    await connect();
    assert.match(
      fake.messages.at(-1) ?? '',
      /could not be run, so no hub token was made\. Set itervox\.crew\.itervoxPath/,
    );
    assert.deepEqual(fake.executed.at(-1), [
      'workbench.action.openSettings',
      'itervox.crew.itervoxPath',
    ]);
    assert.equal(runs.at(-1)?.file, 'itervox', 'no hub daemon record: itervox on PATH');
    fake.setSetting('itervox.crew.itervoxPath', '/opt/custom/itervox');
    next = async () => ({ code: 0, stdout: `${BAD}\n`, stderr: '' });
    await connect();
    assert.equal(runs.at(-1)?.file, '/opt/custom/itervox');
    assert.match(fake.messages.at(-1) ?? '', /did not take the new token .*so it was not stored/);
    assert.equal(secrets.size, 0, 'a token the hub does not take is not kept');
  });

  it('keeps the token the hub takes (asking again while the hub reads its store), and makes no other once connected', async () => {
    next = async () => {
      staleReads = 2; // the CLI just wrote the store: the hub sees it a moment later
      return { code: 0, stdout: `${GOOD}\n`, stderr: '' };
    };
    await connect();
    assert.deepEqual([...secrets], [[KEY, GOOD]]);
    const n = runs.length;
    await connect();
    assert.equal(runs.length, n, 'already connected: nothing runs');
    assert.equal(
      fake.messages.at(-1),
      `Itervox: connected to the hub at ${origin} already (operator scope).`,
    );
  });

  it('forgets the token when asked, and says how to revoke it', async () => {
    fake.answers.respond = (n) => (n.text === 'Forget the hub token?' ? 'Forget' : undefined);
    await fake.commands.get('itervox.crew.hub.disconnect')?.();
    const dialog = fake.notes.find((x) => x.text === 'Forget the hub token?');
    assert.match(dialog?.options?.detail ?? '', /itervox token revoke --hub <id>/);
    assert.equal(secrets.size, 0);
    assert.equal(fake.messages.at(-1), 'Itervox: the hub token is forgotten.');
    unlinkSync(join(reg, 'hub.lock'));
    const shown = JSON.stringify([fake.notes, fake.logged, fake.executed]);
    assert.ok(!shown.includes(GOOD) && !shown.includes(BAD), 'no token is ever shown or logged');
  });
});
