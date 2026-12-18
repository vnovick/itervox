import assert from 'node:assert/strict';
import { describe, it } from 'node:test';
import {
  dashboardBase,
  discover,
  envFileValue,
  pickToken,
  type DiscoveryIO,
  type Folder,
  type Found,
} from '../discovery';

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
