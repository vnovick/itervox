// registry.ts: reading the daemon registry's records and hub.lock as
// untrusted input, which records count (the pid runs and the project's
// daemon.pid names it), the generated token file's checks against real
// files (a link, another folder, too big, two lines), and the path helpers.

import assert from 'node:assert/strict';
import { chmodSync, mkdirSync, mkdtempSync, rmSync, symlinkSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { after, before, describe, it } from 'node:test';
import { nodeTokenFileIO } from '../machine';
import {
  httpBase,
  inside,
  pidFilePid,
  readHub,
  readHubLock,
  readRecord,
  readRegistry,
  readTokenFile,
  sameProcess,
  samePath,
  segmentsBelow,
  within,
  type DaemonRecord,
  type RegistryIO,
} from '../registry';

const RECORD = {
  schema_version: 1,
  pid: 4190,
  workflow: '/work/app/WORKFLOW.md',
  project_dir: '/work/app',
  url: 'http://127.0.0.1:8091/',
  host: '127.0.0.1',
  port: 8091,
  version: '0.3.0',
  commit: 'abc',
  started_at: '2026-12-18T09:00:00Z',
  token_required: true,
  token_source: 'generated',
  token_file: '/home/me/.itervox/logs/app/api-token',
  logs_dir: '/home/me/.itervox/logs/app',
  heartbeat: '/work/app/.itervox/HEARTBEAT.md',
  executable: '/usr/local/bin/itervox',
  path_source: 'login_shell',
  hub_member: true,
  workspace_root: '/home/me/.itervox/workspaces/app-1234',
};

describe('readRecord', () => {
  it('reads a record as the daemon writes it', () => {
    assert.deepEqual(readRecord(RECORD), {
      pid: 4190,
      workflow: '/work/app/WORKFLOW.md',
      projectDir: '/work/app',
      base: 'http://127.0.0.1:8091',
      version: '0.3.0',
      tokenRequired: true,
      tokenSource: 'generated',
      tokenFile: '/home/me/.itervox/logs/app/api-token',
      logsDir: '/home/me/.itervox/logs/app',
      executable: '/usr/local/bin/itervox',
      hubMember: true,
      workspaceRoot: '/home/me/.itervox/workspaces/app-1234',
      startedAt: '2026-12-18T09:00:00Z',
      echoes: true,
    });
  });

  it('reaches a daemon on every interface through loopback, and takes an older daemon’s record', () => {
    const r = readRecord({
      ...RECORD,
      url: 'http://0.0.0.0:8091/',
      workspace_root: undefined,
      hub_member: undefined,
      token_source: 'something-new',
    });
    assert.equal(r?.base, 'http://127.0.0.1:8091');
    assert.equal(r?.workspaceRoot, '');
    assert.equal(r?.echoes, false, 'an older daemon does not name its pid and start time');
    assert.equal(r?.hubMember, false);
    assert.equal(r?.tokenSource, 'unknown');
  });

  it('refuses what is not a record of this version, with relative paths or a bad address', () => {
    for (const bad of [
      null,
      [],
      'x',
      { ...RECORD, schema_version: 2 },
      { ...RECORD, pid: 0 },
      { ...RECORD, pid: 1.5 },
      { ...RECORD, pid: '4190' },
      { ...RECORD, workflow: 'WORKFLOW.md' },
      { ...RECORD, project_dir: '../app' },
      { ...RECORD, project_dir: '/work/app\u0000x' },
      { ...RECORD, url: 'file:///etc/passwd' },
      { ...RECORD, url: 'http://user:secret@127.0.0.1:8091/' },
      { ...RECORD, url: 42 },
      { ...RECORD, token_file: 'api-token' },
      { ...RECORD, logs_dir: 'logs' },
      { ...RECORD, executable: 'itervox' },
      { ...RECORD, workspace_root: 'ws' },
    ])
      assert.equal(readRecord(bad), null, JSON.stringify(bad));
  });

  it('takes a record that does not say whether a token is needed as needing one', () => {
    assert.equal(readRecord({ ...RECORD, token_required: undefined })?.tokenRequired, true);
    assert.equal(readRecord({ ...RECORD, token_required: false })?.tokenRequired, false);
  });
});

describe('readHubLock', () => {
  it('reads the hub’s origin from its lock', () => {
    const lock = {
      schema_version: 1,
      pid: 4182,
      url: 'http://127.0.0.1:8089/hub/',
      host: '127.0.0.1',
      port: 8089,
      version: '0.3.0',
      workflow: '/work/app/WORKFLOW.md',
      started_at: '2026-12-18T09:00:00Z',
    };
    assert.deepEqual(readHubLock(lock), {
      pid: 4182,
      origin: 'http://127.0.0.1:8089',
      version: '0.3.0',
      workflow: '/work/app/WORKFLOW.md',
      startedAt: '2026-12-18T09:00:00Z',
      echoes: false,
    });
    assert.equal(
      readHubLock({ ...lock, url: 'http://0.0.0.0:8089/hub/' })?.origin,
      'http://127.0.0.1:8089',
    );
    for (const bad of [
      null,
      {},
      { ...lock, pid: -1 },
      { ...lock, url: 'ftp://x/' },
      { ...lock, schema_version: 9 },
    ])
      assert.equal(readHubLock(bad), null);
  });

  it('turns an address into a base URL like dashboard_url', () => {
    assert.equal(httpBase('http://127.0.0.1:8090/?token=x#y'), 'http://127.0.0.1:8090');
    assert.equal(httpBase('http://[::]:8090/'), 'http://[::1]:8090');
    assert.equal(httpBase('javascript:alert(1)'), null);
  });
});

describe('readRegistry', () => {
  const files = new Map<string, string>();
  const alive = new Set<number>();
  const io: RegistryIO = {
    dir: '/home/me/.itervox/daemons',
    list: async (d) =>
      d === '/home/me/.itervox/daemons'
        ? [...files.keys()].filter((k) => k.startsWith(`${d}/`)).map((k) => k.slice(d.length + 1))
        : null,
    readSmall: async (p, max) => {
      const t = files.get(p);
      return t === undefined || t.length > max ? null : t;
    },
    alive: (pid) => alive.has(pid),
  };
  const put = (name: string, rec: unknown) =>
    files.set(`/home/me/.itervox/daemons/${name}`, JSON.stringify(rec));

  it('lists the records whose pid runs and whose project’s daemon.pid names it, sorted', async () => {
    put('4190.json', RECORD);
    put('5000.json', {
      ...RECORD,
      pid: 5000,
      workflow: '/work/b/WORKFLOW.md',
      project_dir: '/work/b',
    });
    // A SIGKILLed daemon's record: its pid now belongs to something else.
    put('6000.json', {
      ...RECORD,
      pid: 6000,
      workflow: '/work/c/WORKFLOW.md',
      project_dir: '/work/c',
    });
    // A daemon killed with SIGKILL: its record and its daemon.pid stay, its pid does not run.
    put('7000.json', {
      ...RECORD,
      pid: 7000,
      workflow: '/work/d/WORKFLOW.md',
      project_dir: '/work/d',
    });
    // A record whose file name does not name its pid (its project's daemon.pid names
    // that pid, which runs), a broken one, the hub's lock.
    put('8000.json', {
      ...RECORD,
      pid: 8001,
      workflow: '/work/e/WORKFLOW.md',
      project_dir: '/work/e',
    });
    files.set('/home/me/.itervox/daemons/9000.json', '{not json');
    put('hub.lock', { schema_version: 1, pid: 4190, url: 'http://127.0.0.1:8089/hub/' });
    for (const pid of [4190, 5000, 6000, 8000, 8001, 9000]) alive.add(pid);
    files.set('/work/app/.itervox/daemon.pid', '4190\t/work/app/WORKFLOW.md\tflock\n');
    files.set('/work/b/.itervox/daemon.pid', '5000\t/work/b/WORKFLOW.md\n');
    files.set('/work/c/.itervox/daemon.pid', '6123\t/work/c/WORKFLOW.md\tflock\n');
    files.set('/work/d/.itervox/daemon.pid', '7000\t/work/d/WORKFLOW.md\tflock\n');
    files.set('/work/e/.itervox/daemon.pid', '8001\t/work/e/WORKFLOW.md\tflock\n');
    const recs = await readRegistry(io);
    assert.deepEqual(
      recs.map((r: DaemonRecord) => [r.pid, r.projectDir]),
      [
        [4190, '/work/app'],
        [5000, '/work/b'],
      ],
    );
    assert.equal(await readRegistry({ ...io, dir: '/nowhere' }).then((r) => r.length), 0);
  });

  it('reads the hub while its pid runs', async () => {
    assert.equal((await readHub(io))?.origin, 'http://127.0.0.1:8089');
    assert.equal((await readHub(io))?.echoes, true, 'its daemon’s record has workspace_root');
    const { workspace_root: _root, ...older } = RECORD;
    put('4190.json', older);
    assert.equal((await readHub(io))?.echoes, false, 'an older daemon’s record has none');
    put('4190.json', RECORD);
    alive.delete(4190);
    assert.equal(await readHub(io), null);
  });

  it('takes a health answer as the record’s process only when it names its pid and start time', () => {
    const want = { pid: 4190, startedAt: '2026-12-18T09:00:00Z' };
    assert.equal(sameProcess({ status: 'ok', ...want }, want), true);
    assert.equal(sameProcess({ status: 'ok' }, want), true, 'an older itervox names neither');
    assert.equal(
      sameProcess({ status: 'ok' }, { ...want, echoes: true }),
      false,
      'a daemon whose record says it names both, answering neither, is another program',
    );
    assert.equal(sameProcess({ status: 'ok', pid: 4191, startedAt: want.startedAt }, want), false);
    assert.equal(
      sameProcess({ status: 'ok', pid: 4190, startedAt: '2026-12-18T09:00:01Z' }, want),
      false,
    );
    assert.equal(sameProcess({ status: 'ok', pid: 4190 }, want), false, 'one without the other');
    assert.equal(sameProcess({ status: 'ok', startedAt: want.startedAt }, want), false);
    assert.equal(
      sameProcess({ status: 'ok', pid: '4190', startedAt: want.startedAt }, want),
      false,
    );
    assert.equal(sameProcess({ status: 'ok', ...want }, { pid: 4190, startedAt: '' }), false);
    assert.equal(sameProcess(null, want), false);
  });

  it('reads the pid a daemon.pid names', () => {
    assert.equal(pidFilePid('4190\t/x/WORKFLOW.md\tflock\n'), 4190);
    assert.equal(pidFilePid('4190'), 4190);
    assert.equal(pidFilePid('abc\t/x'), undefined);
    assert.equal(pidFilePid(''), undefined);
  });
});

describe('readTokenFile', () => {
  let root = '';
  let logs = '';
  const rec = (over: Partial<DaemonRecord> = {}): DaemonRecord => ({
    pid: 1,
    workflow: '/w/WORKFLOW.md',
    projectDir: '/w',
    base: 'http://127.0.0.1:8090',
    version: '',
    tokenRequired: true,
    tokenSource: 'generated',
    tokenFile: join(logs, 'api-token'),
    logsDir: logs,
    executable: '',
    hubMember: false,
    workspaceRoot: '',
    startedAt: '',
    echoes: false,
    ...over,
  });
  const TOKEN = 'a'.repeat(48);

  before(() => {
    root = mkdtempSync(join(tmpdir(), 'itervox-crew-tokenfile-'));
    logs = join(root, 'logs');
    mkdirSync(logs);
    writeFileSync(join(logs, 'api-token'), `${TOKEN}\n`, { mode: 0o600 });
  });
  after(() => rmSync(root, { recursive: true, force: true }));

  it('reads the one line of a generated token file in the logs folder', async () => {
    assert.equal(await readTokenFile(nodeTokenFileIO, rec()), TOKEN);
  });

  it('reads nothing for another token source, another file name or folder', async () => {
    assert.equal(await readTokenFile(nodeTokenFileIO, rec({ tokenSource: 'env' })), undefined);
    assert.equal(
      await readTokenFile(nodeTokenFileIO, rec({ tokenSource: 'supervisor' })),
      undefined,
    );
    writeFileSync(join(logs, 'other'), `${TOKEN}\n`);
    assert.equal(
      await readTokenFile(nodeTokenFileIO, rec({ tokenFile: join(logs, 'other') })),
      undefined,
    );
    mkdirSync(join(root, 'elsewhere'));
    writeFileSync(join(root, 'elsewhere', 'api-token'), `${TOKEN}\n`);
    assert.equal(
      await readTokenFile(
        nodeTokenFileIO,
        rec({ tokenFile: join(root, 'elsewhere', 'api-token') }),
      ),
      undefined,
      'a token file outside the record’s logs folder is not read',
    );
  });

  it('refuses a link, a folder, a big file, two lines and something that is not a token', async () => {
    const other = join(root, 'l2');
    mkdirSync(other);
    symlinkSync(join(root, 'elsewhere', 'api-token'), join(other, 'api-token'));
    assert.equal(
      await readTokenFile(
        nodeTokenFileIO,
        rec({ logsDir: other, tokenFile: join(other, 'api-token') }),
      ),
      undefined,
    );
    const cases: [string, string | null][] = [
      ['big', 'x'.repeat(2000)],
      ['two', `${TOKEN}\n${TOKEN}\n`],
      ['short', 'abc\n'],
      ['spaces', 'a token with spaces in it\n'],
      ['empty', ''],
      ['dir', null],
    ];
    for (const [name, text] of cases) {
      const dir = join(root, `c-${name}`);
      mkdirSync(dir);
      if (text === null) mkdirSync(join(dir, 'api-token'));
      else writeFileSync(join(dir, 'api-token'), text);
      chmodSync(dir, 0o700);
      assert.equal(
        await readTokenFile(
          nodeTokenFileIO,
          rec({ logsDir: dir, tokenFile: join(dir, 'api-token') }),
        ),
        undefined,
        name,
      );
    }
  });

  it('refuses a file another user owns', async () => {
    const io = { ...nodeTokenFileIO, uid: 4242 };
    if (typeof process.getuid === 'function' && process.getuid() !== 4242)
      assert.equal(await readTokenFile(io, rec()), undefined);
  });
});

describe('paths', () => {
  it('tells a folder inside another apart from one that only starts like it', () => {
    assert.ok(within('/work/app', '/work/app'));
    assert.ok(within('/work/app', '/work/app/src/x'));
    assert.ok(within('/work/app/', '/work/app/src'));
    assert.ok(!within('/work/app', '/work/application'));
    assert.ok(!within('/work/app', '/work'));
    assert.ok(within('/', '/anything'));
    assert.ok(inside('/work/app', '/work/app/src'));
    assert.ok(!inside('/work/app', '/work/app/'));
    assert.ok(samePath('/work/app/', '/work/app'));
  });

  it('lists the folders below a parent', () => {
    assert.deepEqual(segmentsBelow('/ws', '/ws/worktrees/ENG-42/src'), [
      'worktrees',
      'ENG-42',
      'src',
    ]);
    assert.deepEqual(segmentsBelow('/ws/', '/ws/ENG-42'), ['ENG-42']);
    assert.deepEqual(segmentsBelow('/ws', '/ws'), []);
    assert.deepEqual(segmentsBelow('/ws', '/other/x'), []);
  });
});
