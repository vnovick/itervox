import assert from 'node:assert/strict';
import { describe, it } from 'node:test';
import {
  candidates,
  dashboardBase,
  discover,
  envFileValue,
  pickToken,
  type DiscoveryIO,
  type Folder,
  type Found,
  type RegistrySource,
} from '../discovery';
import type { DaemonRecord } from '../registry';

describe('dashboardBase', () => {
  it('drops the query, the fragment and trailing slashes, like the CLI', () => {
    assert.equal(dashboardBase('http://127.0.0.1:8090/\n'), 'http://127.0.0.1:8090');
    assert.equal(dashboardBase('  http://127.0.0.1:8090/?token=abc  \n'), 'http://127.0.0.1:8090');
    assert.equal(dashboardBase('http://127.0.0.1:8090/#x'), 'http://127.0.0.1:8090');
    assert.equal(dashboardBase('https://itervox.example.com/'), 'https://itervox.example.com');
    assert.equal(dashboardBase('http://localhost:8090/base//'), 'http://localhost:8090/base');
  });

  it('reads the first line that holds something', () => {
    assert.equal(
      dashboardBase('\n\nhttp://127.0.0.1:9000/\nhttp://127.0.0.1:1/\n'),
      'http://127.0.0.1:9000',
    );
  });

  it('reaches a daemon on every interface through loopback', () => {
    assert.equal(dashboardBase('http://0.0.0.0:8090/'), 'http://127.0.0.1:8090');
    assert.equal(dashboardBase('http://[::]:8090/'), 'http://[::1]:8090');
    assert.equal(dashboardBase('http://192.168.1.20:8090/'), 'http://192.168.1.20:8090');
  });

  it('refuses anything but an http(s) address', () => {
    for (const raw of [
      '',
      '\n',
      'not a url',
      'file:///etc/passwd',
      'javascript:alert(1)',
      'ftp://a/',
    ])
      assert.equal(dashboardBase(raw), null, raw);
  });
});

describe('envFileValue', () => {
  it('reads a key like itervox does: last one wins, comments skipped, quotes removed', () => {
    const env = [
      '# ITERVOX_API_TOKEN=commented',
      '; ITERVOX_API_TOKEN=also-commented',
      'LINEAR_API_KEY=lin',
      'ITERVOX_API_TOKEN=first',
      '  ITERVOX_API_TOKEN = "second"  ',
      'OTHER=x',
    ].join('\n');
    assert.equal(envFileValue(env, 'ITERVOX_API_TOKEN'), 'second');
    assert.equal(envFileValue("ITERVOX_API_TOKEN='single'", 'ITERVOX_API_TOKEN'), 'single');
    assert.equal(envFileValue('ITERVOX_API_TOKEN="unbalanced', 'ITERVOX_API_TOKEN'), '"unbalanced');
    assert.equal(envFileValue('ITERVOX_API_TOKEN=a=b\r\n', 'ITERVOX_API_TOKEN'), 'a=b');
  });

  it('accepts an export prefix, and nothing that only looks like the key', () => {
    assert.equal(envFileValue('export ITERVOX_API_TOKEN=tok', 'ITERVOX_API_TOKEN'), 'tok');
    assert.equal(
      envFileValue('MY_ITERVOX_API_TOKEN=no\nITERVOX_API_TOKEN_2=no', 'ITERVOX_API_TOKEN'),
      undefined,
    );
    assert.equal(envFileValue('', 'ITERVOX_API_TOKEN'), undefined);
  });
});

describe('pickToken', () => {
  it('prefers the stored token, then the environment, then .itervox/.env', () => {
    assert.deepEqual(pickToken('s', 'e', 'f'), { token: 's', tokenFrom: 'stored' });
    assert.deepEqual(pickToken(undefined, 'e', 'f'), { token: 'e', tokenFrom: 'env' });
    assert.deepEqual(pickToken('  ', '', ' f '), { token: 'f', tokenFrom: 'env-file' });
    assert.deepEqual(pickToken(undefined, undefined, undefined), { token: '', tokenFrom: 'none' });
  });
});

describe('discover', () => {
  const token = (f: Found) => (f.kind === 'found' ? [f.token, f.tokenFrom] : f.kind);
  const a: Folder = { id: 'file:///work/a', name: 'a' };
  const b: Folder = { id: 'file:///work/b', name: 'b' };

  /** Files by "<folder id>/<path>", stored tokens by folder id. */
  const io = (
    folders: Folder[],
    files: Record<string, string>,
    stored: Record<string, string> = {},
    env?: string,
  ): DiscoveryIO & { reads: string[] } => {
    const reads: string[] = [];
    return {
      folders,
      reads,
      async read(folder, path) {
        const key = `${folder.id}/${path.join('/')}`;
        reads.push(key);
        return files[key] ?? null;
      },
      stored: async (folder) => stored[folder.id],
      env,
    };
  };

  it('says when no folder is open, and when no folder has a daemon', async () => {
    assert.deepEqual(await discover(io([], {})), { kind: 'no-folder' });
    assert.deepEqual(await discover(io([a, b], {})), { kind: 'no-daemon', folders: ['a', 'b'] });
  });

  it('takes the first folder with a dashboard_url, and the token from its .env', async () => {
    const found = await discover(
      io([a, b], {
        'file:///work/b/.itervox/dashboard_url': 'http://127.0.0.1:8091/\n',
        'file:///work/b/.itervox/.env': 'ITERVOX_API_TOKEN=from-env-file\n',
      }),
    );
    assert.deepEqual(found, {
      kind: 'found',
      folder: b,
      base: 'http://127.0.0.1:8091',
      token: 'from-env-file',
      tokenFrom: 'env-file',
      via: 'dashboard-url',
    });
  });

  it('does not read .env when a stored or environment token wins', async () => {
    const files = {
      'file:///work/a/.itervox/dashboard_url': 'http://127.0.0.1:8090/',
      'file:///work/a/.itervox/.env': 'ITERVOX_API_TOKEN=from-env-file',
    };
    const stored = io([a], files, { 'file:///work/a': 'stored-token' }, 'env-token');
    assert.deepEqual(token(await discover(stored)), ['stored-token', 'stored']);
    assert.ok(!stored.reads.some((r) => r.endsWith('.env')));
    const env = io([a], files, {}, 'env-token');
    assert.deepEqual(token(await discover(env)), ['env-token', 'env']);
    assert.ok(!env.reads.some((r) => r.endsWith('.env')));
  });

  it('works without a token, and says when dashboard_url holds no address', async () => {
    const none = await discover(
      io([a], { 'file:///work/a/.itervox/dashboard_url': 'http://127.0.0.1:8090/' }),
    );
    assert.deepEqual(token(none), ['', 'none']);
    const bad = await discover(io([a], { 'file:///work/a/.itervox/dashboard_url': 'garbage' }));
    assert.deepEqual(bad, { kind: 'bad-url', folder: a });
  });
});

describe('discover, from the daemon registry', () => {
  const rec = (over: Partial<DaemonRecord>): DaemonRecord => ({
    pid: 100,
    workflow: '/work/app/WORKFLOW.md',
    projectDir: '/work/app',
    base: 'http://127.0.0.1:8090',
    version: '0.3.0',
    tokenRequired: true,
    tokenSource: 'generated',
    tokenFile: '/logs/app/api-token',
    logsDir: '/logs/app',
    executable: '/usr/local/bin/itervox',
    hubMember: true,
    workspaceRoot: '/home/me/.itervox/workspaces/app-1234',
    startedAt: '2026-12-18T09:00:00Z',
    echoes: false,
    ...over,
  });
  const app = rec({});
  const web = rec({
    pid: 200,
    workflow: '/work/web/WORKFLOW.md',
    projectDir: '/work/web',
    base: 'http://127.0.0.1:8091',
    tokenSource: 'supervisor',
    tokenFile: '',
    workspaceRoot: '/home/me/.itervox/workspaces/web-5678',
  });
  const folder = (path: string): Folder => ({
    id: `file://${path}`,
    name: path.split('/').pop() ?? '',
    path,
  });

  /** A registry of `daemons`; `down` do not answer their health check; links resolve through `links`. */
  const registry = (
    daemons: DaemonRecord[],
    o: {
      down?: string[];
      tokenFiles?: Record<string, string>;
      files?: Record<string, string>;
      hub?: Record<string, { base: string; token: string }>;
      links?: Record<string, string>;
    } = {},
  ): RegistrySource & { probed: string[]; tokenFileReads: string[] } => {
    const probed: string[] = [];
    const tokenFileReads: string[] = [];
    return {
      probed,
      tokenFileReads,
      daemons: async () => daemons,
      realpath: async (p) => o.links?.[p] ?? p,
      healthy: async (r) => {
        probed.push(r.base);
        return !(o.down ?? []).includes(r.base);
      },
      tokenFile: async (r) => {
        tokenFileReads.push(r.workflow);
        return o.tokenFiles?.[r.workflow];
      },
      readFile: async (p) => o.files?.[p] ?? null,
      viaHub: async (r) => o.hub?.[r.workflow],
    };
  };
  const io = (
    folders: Folder[],
    reg: RegistrySource,
    o: {
      stored?: Record<string, string>;
      env?: string;
      connection?: DiscoveryIO['connection'];
    } = {},
  ): DiscoveryIO => ({
    folders,
    read: async () => null,
    stored: async (f) => o.stored?.[f.id],
    env: o.env,
    registry: reg,
    ...(o.connection ? { connection: o.connection } : {}),
  });
  interface Short {
    kind?: string;
    base?: string;
    token?: string;
    tokenFrom?: string;
    via?: string;
    project?: string;
    worktree?: unknown;
    unreadable?: string;
  }
  const short = (f: Found): Short =>
    f.kind === 'found'
      ? {
          base: f.base,
          token: f.token,
          tokenFrom: f.tokenFrom,
          via: f.via,
          project: f.project?.name,
          worktree: f.worktree,
          unreadable: f.unreadable,
        }
      : { kind: f.kind };

  it('finds the daemon whose project folder is the folder, with the token it wrote', async () => {
    const reg = registry([app, web], { tokenFiles: { [app.workflow]: 'generated-token-1234' } });
    const f = await discover(io([folder('/work/app')], reg, { env: 'editor-env-token' }));
    assert.deepEqual(short(f), {
      base: 'http://127.0.0.1:8090',
      token: 'generated-token-1234',
      tokenFrom: 'token-file',
      via: 'registry',
      project: 'app',
      worktree: undefined,
      unreadable: undefined,
    });
    assert.equal(f.kind === 'found' ? f.project?.base : '', 'http://127.0.0.1:8090');
    assert.deepEqual(
      reg.probed,
      ['http://127.0.0.1:8090'],
      'its health is asked before it is trusted',
    );
  });

  it('finds it from a folder inside the project, the deepest project first', async () => {
    const inner = rec({
      pid: 300,
      workflow: '/work/app/services/api/WORKFLOW.md',
      projectDir: '/work/app/services/api',
      base: 'http://127.0.0.1:8095',
    });
    const reg = registry([app, inner], {
      tokenFiles: { [inner.workflow]: 'inner-token-12345678' },
    });
    const deep = await discover(io([folder('/work/app/services/api/src')], reg));
    assert.equal(short(deep).base, 'http://127.0.0.1:8095');
    const shallow = await discover(io([folder('/work/app/docs')], reg));
    assert.equal(short(shallow).base, 'http://127.0.0.1:8090');
  });

  it('knows a worktree folder by the daemon’s workspace root, through links too', async () => {
    const reg = registry([app, web], {
      tokenFiles: { [app.workflow]: 'generated-token-1234' },
      links: { '/tmp/eng-42': '/home/me/.itervox/workspaces/app-1234/worktrees/ENG-42' },
    });
    const f = await discover(io([folder('/tmp/eng-42')], reg));
    assert.deepEqual(short(f), {
      base: 'http://127.0.0.1:8090',
      token: 'generated-token-1234',
      tokenFrom: 'token-file',
      via: 'registry',
      project: 'app',
      worktree: {
        root: '/home/me/.itervox/workspaces/app-1234',
        folder: '/home/me/.itervox/workspaces/app-1234/worktrees/ENG-42',
      },
      unreadable: undefined,
    });
    // The workspace root itself is not a worktree.
    const root = await discover(io([folder('/home/me/.itervox/workspaces/app-1234')], reg));
    assert.equal(root.kind, 'no-daemon');
  });

  it('skips a daemon that does not answer, and falls back to dashboard_url', async () => {
    const reg = registry([app], { down: [app.base] });
    const f = await discover({
      ...io([folder('/work/app')], reg),
      read: async (_f, path) =>
        path.join('/') === '.itervox/dashboard_url' ? 'http://127.0.0.1:9999/\n' : null,
    });
    assert.deepEqual(short(f), {
      base: 'http://127.0.0.1:9999',
      token: '',
      tokenFrom: 'none',
      via: 'dashboard-url',
      project: undefined,
      worktree: undefined,
      unreadable: undefined,
    });
  });

  it('prefers the token stored for the folder, and never sends the environment’s to a daemon that generated its own', async () => {
    const reg = registry([app], { tokenFiles: { [app.workflow]: 'generated-token-1234' } });
    const stored = await discover(
      io([folder('/work/app')], reg, {
        stored: { 'file:///work/app': 'stored-token' },
        env: 'env',
      }),
    );
    assert.deepEqual([short(stored).token, short(stored).tokenFrom], ['stored-token', 'stored']);
    const none = registry([app]);
    const f = await discover(io([folder('/work/app')], none, { env: 'editor-env-token' }));
    assert.deepEqual([short(f).token, short(f).tokenFrom], ['', 'none']);
  });

  it('takes a daemon’s own environment token from the editor, else from the project’s .env', async () => {
    const envDaemon = rec({ tokenSource: 'env', tokenFile: '' });
    const reg = registry([envDaemon], {
      files: { '/work/app/.itervox/.env': 'ITERVOX_API_TOKEN=from-dot-env\n' },
    });
    const fromEnv = await discover(io([folder('/work/app')], reg, { env: ' editor-env ' }));
    assert.deepEqual([short(fromEnv).token, short(fromEnv).tokenFrom], ['editor-env', 'env']);
    const fromFile = await discover(io([folder('/work/app')], reg));
    assert.deepEqual(
      [short(fromFile).token, short(fromFile).tokenFrom],
      ['from-dot-env', 'env-file'],
    );
    assert.equal(reg.tokenFileReads.length, 0, 'an env token is not looked for in a token file');
  });

  it('says a supervisor token cannot be read, and goes through the hub once connected', async () => {
    const f = await discover(io([folder('/work/web')], registry([web])));
    assert.deepEqual([short(f).tokenFrom, short(f).unreadable], ['none', 'supervisor']);
    const hub = { [web.workflow]: { base: 'http://127.0.0.1:8089/hub/p/web', token: 'hub-token' } };
    const viaHub = await discover(io([folder('/work/web')], registry([web], { hub })));
    assert.deepEqual(short(viaHub), {
      base: 'http://127.0.0.1:8089/hub/p/web',
      token: 'hub-token',
      tokenFrom: 'hub',
      via: 'registry',
      project: 'web',
      worktree: undefined,
      unreadable: undefined,
    });
    // Not a hub member: the hub is not asked.
    const lone = { ...web, hubMember: false };
    const alone = await discover(io([folder('/work/web')], registry([lone], { hub })));
    assert.equal(short(alone).tokenFrom, 'none');
  });

  it('sends no token to a daemon that needs none', async () => {
    const open = rec({ tokenRequired: false, tokenSource: 'none', tokenFile: '' });
    const f = await discover(
      io([folder('/work/app')], registry([open]), { stored: { 'file:///work/app': 'stored' } }),
    );
    assert.deepEqual([short(f).token, short(f).tokenFrom], ['', 'none']);
  });

  it('uses the handed-over daemon and its source folder’s token, with that project’s daemon only', async () => {
    const supervised = { ...app, tokenSource: 'supervisor' as const, tokenFile: '' };
    const conn = { base: app.base, workflow: app.workflow, source: 'file:///work/app' };
    // The window's folder is outside every project and workspace root (an older daemon's worktree).
    const f = await discover(
      io([folder('/elsewhere/eng-42')], registry([supervised]), {
        stored: { 'file:///work/app': 'project-token' },
        connection: conn,
      }),
    );
    assert.deepEqual(
      [short(f).base, short(f).token, short(f).tokenFrom],
      [app.base, 'project-token', 'stored'],
    );
    assert.equal(f.kind === 'found' ? f.storedFor : '', 'file:///work/app');
    assert.equal(f.kind === 'found' ? f.handedOver : false, true);
    // A handover naming another project: its source token does not go to this one.
    const other = await discover(
      io([folder('/work/app')], registry([supervised]), {
        stored: { 'file:///work/web': 'web-token' },
        connection: { base: app.base, workflow: web.workflow, source: 'file:///work/web' },
      }),
    );
    assert.deepEqual([short(other).token, short(other).tokenFrom], ['', 'none']);
  });

  it('never takes another project’s daemon at the handed-over address for the handed-over one', async () => {
    // The project's daemon stopped; another project's now listens at its address.
    const squatter = rec({
      pid: 300,
      workflow: '/work/other/WORKFLOW.md',
      projectDir: '/work/other',
      base: app.base,
      tokenSource: 'supervisor',
      tokenFile: '',
      workspaceRoot: '',
    });
    const asked: string[] = [];
    const conn = { base: app.base, workflow: app.workflow, source: 'file:///work/app' };
    const f = await discover({
      ...io([folder('/elsewhere/eng-42')], registry([squatter]), { connection: conn }),
      stored: async (x) => {
        asked.push(x.id);
        return x.id === 'file:///work/app' ? 'project-token' : undefined;
      },
    });
    assert.equal(f.kind, 'no-daemon');
    assert.deepEqual(asked, [], 'no stored token is read for it, let alone sent');
    // A handover that names no project (found by dashboard_url) matches no registry daemon by address.
    const bare = await discover(
      io([folder('/elsewhere/eng-42')], registry([squatter]), {
        stored: { 'file:///work/app': 'project-token' },
        connection: { base: app.base, source: 'file:///work/app' },
      }),
    );
    assert.equal(bare.kind, 'no-daemon');
  });

  it('follows the handed-over project to the address its daemon has now', async () => {
    // Restarted on another port (server.port: 0).
    const moved = { ...app, base: 'http://127.0.0.1:41999', tokenSource: 'supervisor' as const };
    const f = await discover(
      io([folder('/elsewhere/eng-42')], registry([moved]), {
        stored: { 'file:///work/app': 'project-token' },
        connection: { base: app.base, workflow: app.workflow, source: 'file:///work/app' },
      }),
    );
    assert.deepEqual(
      [short(f).base, short(f).token, short(f).tokenFrom],
      ['http://127.0.0.1:41999', 'project-token', 'stored'],
    );
  });

  it('orders the candidates: project folder, then workspace root, then the handover', async () => {
    // A folder inside app's project and inside another daemon's workspace root there.
    const nested = rec({
      pid: 300,
      workflow: '/work/nested/WORKFLOW.md',
      projectDir: '/work/nested',
      base: 'http://127.0.0.1:8093',
      workspaceRoot: '/work/app/.workspaces',
    });
    const reg = registry([web, nested, app]);
    const c = await candidates(reg, [web, nested, app], '/work/app/.workspaces/ENG-1', {
      base: 'http://127.0.0.1:1',
      workflow: web.workflow,
      source: 'x',
    });
    assert.deepEqual(
      c.map((x) => x.rec.pid),
      [100, 300, 200],
    );
  });
});
