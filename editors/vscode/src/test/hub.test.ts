// hub.ts: the hub's project list read as untrusted input, making the
// editor's hub token with a fake program runner (the arguments, no shell,
// what it printed, each way it can fail), which binary runs, and the hub's
// states against a fake hub on a local port (absent, down, available,
// refused, connected) with the route to a member.

import assert from 'node:assert/strict';
import { createServer, type Server } from 'node:http';
import type { AddressInfo } from 'node:net';
import { after, before, describe, it } from 'node:test';
import {
  HubWatch,
  hubRoute,
  itervoxBinary,
  mintArgs,
  mintHubToken,
  parseCreatedToken,
  readHubProjects,
  type Exec,
} from '../hub';
import type { DaemonRecord, HubLock } from '../registry';

const ROW = {
  name: 'web',
  workflow: '/work/web/WORKFLOW.md',
  projectDir: '/work/web',
  pid: 4190,
  url: 'http://127.0.0.1:8091/',
  version: '0.3.0',
  startedAt: '2026-12-18T09:00:00Z',
  health: 'ok',
  proxied: true,
  capabilities: ['run_context'],
  summary: { projectName: 'web', counts: { running: 2, inputRequired: 1 }, needsYou: [] },
  checkedAt: '2026-12-18T10:00:00Z',
};

describe('readHubProjects', () => {
  it('reads the members, each with its summary', () => {
    const rows = readHubProjects({ hub: { version: '0.3.0' }, projects: [ROW] });
    assert.deepEqual(rows, [
      {
        name: 'web',
        workflow: '/work/web/WORKFLOW.md',
        projectDir: '/work/web',
        pid: 4190,
        base: 'http://127.0.0.1:8091',
        version: '0.3.0',
        health: 'ok',
        error: '',
        proxied: true,
        summary: { projectName: 'web', running: 2, waiting: 1, needsYou: [] },
      },
    ]);
  });

  it('drops a malformed row, a repeated name and a name that is a path, and keeps the rest', () => {
    const rows = readHubProjects({
      projects: [
        ROW,
        { ...ROW },
        { ...ROW, name: '../etc' },
        { ...ROW, name: 'a/b' },
        // /hub/p/../api/v1/... would be the hub's own API, /hub/p/./... the proxy's root.
        { ...ROW, name: '..', workflow: '/dotdot/WORKFLOW.md' },
        { ...ROW, name: '.', workflow: '/dot/WORKFLOW.md' },
        { ...ROW, name: 'x', workflow: 'WORKFLOW.md' },
        { ...ROW, name: 'y', url: 'file:///x' },
        { ...ROW, name: 'z', health: 'sideways', error: 'line one\nline two\u0007', summary: 'no' },
        null,
      ],
    });
    assert.deepEqual(
      rows?.map((r) => [r.name, r.health, r.error, r.summary === undefined]),
      [
        ['web', 'ok', '', false],
        ['z', 'error', 'line one line two', true],
      ],
    );
    assert.equal(readHubProjects({ projects: 'none' }), null);
    assert.equal(readHubProjects(null), null);
  });

  it('escapes a member’s name in its route', () => {
    assert.equal(
      hubRoute('http://127.0.0.1:8089', 'my app#2'),
      'http://127.0.0.1:8089/hub/p/my%20app%232',
    );
  });
});

describe('making the hub token', () => {
  const SECRET = 'itv_hub_0123456789abcdef0123456789abcdef';

  it('runs exactly `token create --hub --name itervox-vscode --scope operator`', async () => {
    const calls: { file: string; args: readonly string[]; opts: unknown }[] = [];
    const exec: Exec = async (file, args, opts) => {
      calls.push({ file, args, opts });
      return {
        code: 0,
        stdout: `${SECRET}\n`,
        stderr: 'created operator token t1 (itervox-vscode)\n',
      };
    };
    assert.deepEqual(await mintHubToken(exec, '/usr/local/bin/itervox', { cwd: '/home/me' }), {
      ok: true,
      token: SECRET,
    });
    assert.deepEqual(calls, [
      {
        file: '/usr/local/bin/itervox',
        args: ['token', 'create', '--hub', '--name', 'itervox-vscode', '--scope', 'operator'],
        opts: { timeoutMs: 20_000, cwd: '/home/me' },
      },
    ]);
    assert.deepEqual(mintArgs(), [
      'token',
      'create',
      '--hub',
      '--name',
      'itervox-vscode',
      '--scope',
      'operator',
    ]);
  });

  it('says why when the program is missing, too slow, fails or prints no token', async () => {
    const throwing =
      (e: object): Exec =>
      async () => {
        throw Object.assign(new Error('x'), e);
      };
    assert.deepEqual(await mintHubToken(throwing({ code: 'ENOENT' }), 'itervox'), {
      ok: false,
      why: 'missing',
      detail: 'ENOENT',
    });
    assert.deepEqual(await mintHubToken(throwing({ killed: true, signal: 'SIGTERM' }), 'itervox'), {
      ok: false,
      why: 'timeout',
      detail: '',
    });
    const failing: Exec = async () => ({
      code: 1,
      stdout: '',
      stderr: 'itervox token create: hub: home directory not writable\nmore\n',
    });
    assert.deepEqual(await mintHubToken(failing, 'itervox'), {
      ok: false,
      why: 'failed',
      detail: 'itervox token create: hub: home directory not writable',
    });
    const chatty: Exec = async () => ({
      code: 0,
      stdout: `${SECRET}\nsomething else\n`,
      stderr: '',
    });
    assert.deepEqual(await mintHubToken(chatty, 'itervox'), {
      ok: false,
      why: 'output',
      detail: '',
    });
  });

  it('reads the secret as one line that is a token', () => {
    assert.equal(parseCreatedToken(`\n${SECRET}\r\n\n`), SECRET);
    assert.equal(parseCreatedToken(''), null);
    assert.equal(parseCreatedToken('short'), null);
    assert.equal(parseCreatedToken('has a space in it somewhere ok'), null);
  });

  it('runs the hub daemon’s own binary, else the setting, else itervox on PATH', () => {
    const rec = { executable: '/opt/itervox/bin/itervox' } as DaemonRecord;
    const files = new Set(['/opt/itervox/bin/itervox']);
    const isFile = (p: string) => files.has(p);
    assert.deepEqual(itervoxBinary(rec, '/custom/itervox', isFile), {
      bin: '/opt/itervox/bin/itervox',
      from: 'hub-daemon',
    });
    files.clear(); // the daemon's binary was replaced since it started
    assert.deepEqual(itervoxBinary(rec, ' /custom/itervox ', isFile), {
      bin: '/custom/itervox',
      from: 'setting',
    });
    assert.equal(itervoxBinary(undefined, '', isFile).from, 'path');
    assert.equal(itervoxBinary(undefined, 'bad\u0000path', isFile).from, 'path');
  });
});

describe('HubWatch', () => {
  let server: Server;
  let origin = '';
  const TOKEN = 'hub-token-0123456789abcdef';
  let healthy = true;
  const seen: { path: string; auth?: string }[] = [];

  before(async () => {
    server = createServer((req, res) => {
      seen.push({ path: req.url ?? '', auth: req.headers.authorization });
      res.setHeader('Content-Type', 'application/json');
      if (req.url === '/hub/api/v1/health') {
        res.statusCode = healthy ? 200 : 503;
        res.end(JSON.stringify({ status: 'ok', hub: true }));
        return;
      }
      if (req.headers.authorization !== `Bearer ${TOKEN}`) {
        res.statusCode = 401;
        res.end(JSON.stringify({ error: { code: 'unauthorized', message: 'no' } }));
        return;
      }
      if (req.url === '/hub/api/v1/whoami') {
        res.end(
          JSON.stringify({ principal: { scope: 'operator', name: 'itervox-vscode' }, hub: true }),
        );
        return;
      }
      if (req.url === '/hub/api/v1/projects') {
        res.end(
          JSON.stringify({
            hub: {},
            projects: [ROW, { ...ROW, name: 'quiet', workflow: '/q/WORKFLOW.md', proxied: false }],
          }),
        );
        return;
      }
      res.statusCode = 404;
      res.end('{}');
    });
    await new Promise<void>((r) => server.listen(0, '127.0.0.1', r));
    origin = `http://127.0.0.1:${String((server.address() as AddressInfo).port)}`;
  });
  after(() => new Promise((r) => server.close(r)));

  const watch = (lock: HubLock | null, token?: string) =>
    new HubWatch({ lock: async () => lock, token: async () => token, ttlMs: 0 });

  it('goes from absent to connected, sending the token to the hub only', async () => {
    const lock: HubLock = {
      pid: 1,
      origin,
      version: '0.3.0',
      workflow: '',
      startedAt: '',
      echoes: false,
    };
    assert.deepEqual(await watch(null).state(), { kind: 'absent' });
    healthy = false;
    assert.equal((await watch(lock, TOKEN).state()).kind, 'down');
    healthy = true;
    assert.equal((await watch(lock).state()).kind, 'available');
    assert.equal((await watch(lock, 'revoked-token-0000000000').state()).kind, 'refused');
    const w = watch(lock, TOKEN);
    const st = await w.state();
    assert.equal(st.kind, 'connected');
    assert.equal(st.kind === 'connected' ? st.scope : '', 'operator');
    assert.deepEqual(st.kind === 'connected' ? st.projects.map((p) => p.name) : [], [
      'web',
      'quiet',
    ]);
    const web = { workflow: '/work/web/WORKFLOW.md' } as DaemonRecord;
    const quiet = { workflow: '/q/WORKFLOW.md' } as DaemonRecord;
    assert.deepEqual(await w.route(web), { base: `${origin}/hub/p/web`, token: TOKEN });
    assert.equal(await w.route(quiet), undefined, 'a member the hub does not proxy has no route');
    assert.ok(
      seen.filter((r) => r.path === '/hub/api/v1/health').every((r) => r.auth === undefined),
      'the health check goes without a token',
    );
  });

  it('does not keep a read that failed: the next one reads again', async () => {
    const lock: HubLock = {
      pid: 1,
      origin,
      version: '',
      workflow: '',
      startedAt: '',
      echoes: false,
    };
    let calls = 0;
    const w = new HubWatch({
      lock: async () => lock,
      token: async () => {
        calls++;
        if (calls === 1) throw new Error('secret storage is not available yet');
        return TOKEN;
      },
      ttlMs: 60_000,
    });
    await assert.rejects(w.state(), /secret storage/);
    assert.equal((await w.state()).kind, 'connected');
    assert.deepEqual(await w.route({ workflow: '/work/web/WORKFLOW.md' } as DaemonRecord), {
      base: `${origin}/hub/p/web`,
      token: TOKEN,
    });
  });

  it('reuses a read for its time, and reads again after refresh', async () => {
    const lock: HubLock = {
      pid: 1,
      origin,
      version: '',
      workflow: '',
      startedAt: '',
      echoes: false,
    };
    let reads = 0;
    const w = new HubWatch({
      lock: async () => {
        reads++;
        return lock;
      },
      token: async () => undefined,
      ttlMs: 60_000,
    });
    await Promise.all([w.state(), w.state()]);
    await w.state();
    assert.equal(reads, 1);
    w.refresh();
    await w.state();
    assert.equal(reads, 2);
  });
});
