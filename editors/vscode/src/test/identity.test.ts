// Before a token goes to an address a registry record or hub.lock names,
// the program answering there must be the process the record names: a
// daemon or hub killed before it cleaned up leaves its address behind, and
// another local user can listen there. Against a real registry in a
// temporary home and fake daemons and hubs on local ports: a pid another
// user runs is no daemon here; a health answer naming another pid or start
// time gets no token, ever (not the token file's, not a stored one, not the
// hub's); the one naming the record's connects; an older itervox, which
// names neither, is taken on the pid check.

import assert from 'node:assert/strict';
import { mkdirSync, mkdtempSync, realpathSync, rmSync, writeFileSync } from 'node:fs';
import { createServer, type Server } from 'node:http';
import type { AddressInfo } from 'node:net';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { after, before, describe, it } from 'node:test';
import { daemonClient } from '../client';
import { discover, type DiscoveryIO } from '../discovery';
import { HubWatch } from '../hub';
import { Machine, pidAlive } from '../machine';
import type { HubLock } from '../registry';

const TOKEN = 'generated-token-0123456789abcdef';
const HUB_TOKEN = 'hub-token-0123456789abcdef';
const STARTED = '2026-12-18T09:00:00Z';

describe('pidAlive', () => {
  it('takes a pid another user runs (EPERM) as no daemon of this user’s', () => {
    const throwing = (code: string) => () => {
      throw Object.assign(new Error(code), { code });
    };
    assert.equal(pidAlive(42, throwing('EPERM')), false);
    assert.equal(pidAlive(42, throwing('ESRCH')), false);
    assert.equal(
      pidAlive(42, () => true),
      true,
    );
    assert.equal(pidAlive(process.pid), true);
  });
});

describe('a daemon that answers at a record’s address', () => {
  let root = '';
  let reg = '';
  let project = '';
  let server: Server;
  let base = '';
  /** What GET /api/v1/health answers. */
  let health: Record<string, unknown> = {};
  const seen: { path: string; auth?: string }[] = [];
  let logs = '';
  /** The record; an older daemon's (before the health echo) has no workspace_root key. */
  const writeRecord = (older = false) =>
    writeFileSync(
      join(reg, `${String(process.pid)}.json`),
      JSON.stringify({
        schema_version: 1,
        pid: process.pid,
        workflow: join(project, 'WORKFLOW.md'),
        project_dir: project,
        url: `${base}/`,
        version: '0.3.0',
        started_at: STARTED,
        token_required: true,
        token_source: 'generated',
        token_file: join(logs, 'api-token'),
        logs_dir: logs,
        executable: '',
        hub_member: false,
        ...(older ? {} : { workspace_root: '' }),
      }),
    );

  before(async () => {
    root = realpathSync(mkdtempSync(join(tmpdir(), 'itervox-crew-identity-')));
    reg = join(root, 'home', '.itervox', 'daemons');
    mkdirSync(reg, { recursive: true });
    project = join(root, 'app');
    mkdirSync(join(project, '.itervox'), { recursive: true });
    logs = join(root, 'home', '.itervox', 'logs', 'app');
    mkdirSync(logs, { recursive: true });
    writeFileSync(join(logs, 'api-token'), `${TOKEN}\n`, { mode: 0o600 });
    server = createServer((req, res) => {
      seen.push({ path: req.url ?? '', auth: req.headers.authorization });
      res.setHeader('Content-Type', 'application/json');
      if (req.url === '/api/v1/health') return res.end(JSON.stringify(health));
      res.statusCode = req.headers.authorization === `Bearer ${TOKEN}` ? 200 : 401;
      return res.end('{}');
    });
    await new Promise<void>((r) => server.listen(0, '127.0.0.1', r));
    base = `http://127.0.0.1:${String((server.address() as AddressInfo).port)}`;
    writeRecord();
    writeFileSync(
      join(project, '.itervox', 'daemon.pid'),
      `${String(process.pid)}\t${project}/WORKFLOW.md\tflock\n`,
    );
  });
  after(async () => {
    await new Promise((r) => server.close(r));
    rmSync(root, { recursive: true, force: true });
  });

  const io = (machine: Machine): DiscoveryIO => ({
    folders: [{ id: 'file:///app', name: 'app', path: project }],
    read: async () => null,
    // A token stored for the folder: it must not go to an impostor either.
    stored: async () => 'stored-token-for-the-folder',
    env: 'editor-env-token',
    registry: machine,
  });

  it('sends no token, of any kind, to a program that names another pid or start time', async () => {
    for (const answer of [
      { status: 'ok', pid: process.pid, startedAt: '2026-12-18T09:00:01Z' },
      { status: 'ok', pid: process.pid + 1, startedAt: STARTED },
      { status: 'ok', pid: process.pid },
      { status: 'ok', startedAt: STARTED },
      // The record says its daemon names both: one that names neither is another program.
      { status: 'ok' },
    ]) {
      health = answer;
      seen.length = 0;
      const machine = new Machine({ dir: reg, reuseMs: 0 });
      const f = await discover(io(machine));
      assert.equal(f.kind, 'no-daemon', JSON.stringify(answer));
      assert.ok(seen.length > 0, 'its health was asked');
      assert.ok(
        seen.every((r) => r.auth === undefined),
        `no Authorization header was sent: ${JSON.stringify(answer)}`,
      );
    }
  });

  it('connects to the record’s own process, and to an older itervox that names neither', async () => {
    for (const [answer, older] of [
      [{ status: 'ok', pid: process.pid, startedAt: STARTED }, false],
      [{ status: 'ok' }, true],
    ] as const) {
      health = answer;
      writeRecord(older);
      const machine = new Machine({ dir: reg, reuseMs: 0 });
      const f = await discover({ ...io(machine), stored: async () => undefined });
      assert.equal(f.kind, 'found', JSON.stringify(answer));
      assert.equal(f.kind === 'found' ? f.tokenFrom : '', 'token-file');
      const res = f.kind === 'found' ? await daemonClient(f.base, f.token).get('/api/v1/x') : null;
      assert.equal(res?.status, 200);
    }
    writeRecord();
  });
});

describe('a hub that answers at hub.lock’s address', () => {
  let server: Server;
  let origin = '';
  let health: Record<string, unknown> = {};
  const seen: { path: string; auth?: string }[] = [];

  before(async () => {
    server = createServer((req, res) => {
      seen.push({ path: req.url ?? '', auth: req.headers.authorization });
      res.setHeader('Content-Type', 'application/json');
      if (req.url === '/hub/api/v1/health') return res.end(JSON.stringify(health));
      if (req.headers.authorization !== `Bearer ${HUB_TOKEN}`) {
        res.statusCode = 401;
        return res.end('{}');
      }
      if (req.url === '/hub/api/v1/whoami')
        return res.end(JSON.stringify({ principal: { scope: 'operator' }, hub: true }));
      return res.end(JSON.stringify({ hub: {}, projects: [] }));
    });
    await new Promise<void>((r) => server.listen(0, '127.0.0.1', r));
    origin = `http://127.0.0.1:${String((server.address() as AddressInfo).port)}`;
  });
  after(() => new Promise((r) => server.close(r)));

  it('sends the hub token only to the hub hub.lock names', async () => {
    const lock: HubLock = {
      pid: 4182,
      origin,
      version: '0.3.0',
      workflow: '',
      startedAt: STARTED,
      echoes: false,
    };
    const watch = () =>
      new HubWatch({ lock: async () => lock, token: async () => HUB_TOKEN, ttlMs: 0 });
    for (const answer of [
      { status: 'ok', hub: true, pid: 4183, startedAt: STARTED },
      { status: 'ok', hub: true, pid: 4182, startedAt: '2026-12-18T09:00:01Z' },
      { status: 'ok', hub: true, pid: 4182 },
    ]) {
      health = answer;
      seen.length = 0;
      assert.equal((await watch().state()).kind, 'down', JSON.stringify(answer));
      assert.ok(
        seen.every((r) => r.auth === undefined),
        JSON.stringify(answer),
      );
    }
    health = { status: 'ok', hub: true, pid: 4182, startedAt: STARTED };
    assert.equal((await watch().state()).kind, 'connected');
    health = { status: 'ok', hub: true };
    assert.equal((await watch().state()).kind, 'connected', 'an older hub names neither');
    // A hub whose daemon's record says it names both: a silent answer is another program's.
    const current = () =>
      new HubWatch({
        lock: async () => ({ ...lock, echoes: true }),
        token: async () => HUB_TOKEN,
        ttlMs: 0,
      });
    seen.length = 0;
    assert.equal((await current().state()).kind, 'down');
    assert.ok(
      seen.every((r) => r.auth === undefined),
      'no hub token to a silent answer',
    );
  });
});
