// worktree.ts: the checks before a worktree opens, which issue a worktree
// window is (asked of a fake daemon, never the folder's name alone; not
// known while the daemon does not answer), and the review read in a real
// git worktree: the working tree against its merge base, uncommitted and
// untracked files included, with nothing fetched (the remote is gone
// before it is read). Untracked paths are read as the daemon reads them:
// never through a link, never a FIFO, a big file only sniffed, and at most
// UNTRACKED_MAX_FILES of them.

import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import {
  closeSync,
  constants,
  mkdirSync,
  mkdtempSync,
  openSync,
  rmSync,
  symlinkSync,
  truncateSync,
  writeFileSync,
} from 'node:fs';
import { realpath } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { after, before, describe, it } from 'node:test';
import { gitEnv, gitIn } from '../git';
import {
  UNTRACKED_MAX_BYTES,
  UNTRACKED_MAX_FILES,
  WorktreeUnknown,
  checkWorktree,
  identifyWorktree,
  notListedText,
  openWorktreeCheckout,
  dirName,
  untrackedStats,
  worktreeChanges,
  worktreeFiles,
  worktreeHunks,
  type WorktreeFS,
} from '../worktree';
import { lstat, stat } from 'node:fs/promises';

const sh = (dir: string, ...args: string[]): string =>
  execFileSync('git', args, {
    cwd: dir,
    env: gitEnv(process.env),
    encoding: 'utf8',
    stdio: ['ignore', 'pipe', 'pipe'],
  }).trim();

const fs: WorktreeFS = {
  realpath: async (p) => {
    try {
      return await realpath(p);
    } catch {
      return null;
    }
  },
  isDir: async (p) => {
    try {
      return (await stat(p)).isDirectory();
    } catch {
      return false;
    }
  },
  exists: async (p) => {
    try {
      await lstat(p);
      return true;
    } catch {
      return false;
    }
  },
};

describe('worktrees', () => {
  let root = '';
  let project = '';
  let wsRoot = '';
  let tree = '';
  let home = '';

  before(() => {
    root = mkdtempSync(join(tmpdir(), 'itervox-crew-worktree-'));
    const origin = join(root, 'origin.git');
    project = join(root, 'project');
    wsRoot = join(root, 'workspaces');
    home = join(root, 'home');
    mkdirSync(home);
    tree = join(wsRoot, 'worktrees', 'ENG-42');
    sh(root, 'init', '--quiet', '--bare', '-b', 'main', origin);
    sh(root, 'clone', '--quiet', origin, project);
    sh(project, 'config', 'user.email', 'me@example.com');
    sh(project, 'config', 'user.name', 'Me');
    writeFileSync(join(project, 'keep.ts'), 'one\ntwo\nthree\nfour\nfive\n');
    writeFileSync(join(project, 'gone.ts'), 'bye\n');
    writeFileSync(join(project, 'WORKFLOW.md'), '---\nitervox_schema_version: 2\n---\n');
    sh(project, 'add', '-A');
    sh(project, 'commit', '--quiet', '-m', 'base');
    sh(project, 'push', '--quiet', 'origin', 'main');
    // The agent's worktree: one commit on its branch, then work not committed yet.
    mkdirSync(join(wsRoot, 'worktrees'), { recursive: true });
    sh(project, 'worktree', 'add', '--quiet', '-b', 'itervox/eng-42', tree, 'origin/main');
    writeFileSync(join(tree, 'keep.ts'), 'one\nTWO\nthree\nfour\nfive\nsix\n');
    sh(tree, 'commit', '--quiet', '-am', 'ENG-42: two');
    writeFileSync(join(tree, 'keep.ts'), 'one\nTWO\nthree\nfour\nfive\nsix\nseven\n');
    sh(tree, 'rm', '--quiet', 'gone.ts');
    writeFileSync(join(tree, 'new file.ts'), 'a\nb\n');
    writeFileSync(join(tree, 'blob.bin'), Buffer.from([1, 0, 2]));
    // Nothing may be fetched: the remote is gone.
    rmSync(origin, { recursive: true, force: true });
  });
  after(() => rmSync(root, { recursive: true, force: true }));

  it('opens only an absolute, real folder with a .git entry that is not the project, home or root', async () => {
    const opts = { projectDir: project, home };
    assert.deepEqual(await checkWorktree(fs, tree, opts), { ok: true, path: await realpath(tree) });
    const link = join(root, 'link-to-tree');
    symlinkSync(tree, link);
    assert.deepEqual(await checkWorktree(fs, link, opts), { ok: true, path: await realpath(tree) });
    mkdirSync(join(root, 'plain'));
    const cases: [unknown, string][] = [
      ['worktrees/ENG-42', 'not-absolute'],
      [42, 'not-absolute'],
      [join(root, 'nowhere'), 'missing'],
      [join(tree, 'keep.ts'), 'not-a-folder'],
      [join(root, 'plain'), 'not-git'],
      [project, 'project'],
      [home, 'home'],
      ['/', 'root'],
    ];
    for (const [raw, why] of cases)
      assert.deepEqual(await checkWorktree(fs, raw, opts), { ok: false, why }, String(raw));
  });

  it('knows which issue a worktree window is only once the daemon says so', async () => {
    const real = await realpath(tree);
    const rootReal = await realpath(wsRoot);
    const asked: string[] = [];
    const daemon = (paths: Record<string, string>) => async (id: string) => {
      asked.push(id);
      return paths[id];
    };
    const id = await identifyWorktree({
      folder: join(real, 'src'),
      root: rootReal,
      worktreePath: daemon({ 'ENG-42': tree }),
      identifiers: async () => [],
      realpath: fs.realpath,
    });
    assert.deepEqual(id, { identifier: 'ENG-42', dir: real });
    // The folder's name says ENG-42, the daemon says its worktree is elsewhere: not identified.
    asked.length = 0;
    const no = await identifyWorktree({
      folder: real,
      root: rootReal,
      worktreePath: daemon({ 'ENG-42': project }),
      identifiers: async () => [],
      realpath: fs.realpath,
    });
    assert.equal(no, undefined);
    assert.deepEqual(asked, ['ENG-42']);
  });

  it('knows a worktree whose folder does not name its issue through the issue handed over', async () => {
    const odd = join(wsRoot, 'worktrees', 'renamed-by-hand');
    sh(project, 'worktree', 'add', '--quiet', '--detach', odd, 'HEAD');
    const real = await realpath(odd);
    const rootReal = await realpath(wsRoot);
    const asked: string[] = [];
    const daemon = async (id: string) => {
      asked.push(id);
      return id === 'ENG-77' ? odd : undefined;
    };
    const blind = await identifyWorktree({
      folder: real,
      root: rootReal,
      worktreePath: daemon,
      identifiers: async () => [],
      realpath: fs.realpath,
    });
    assert.equal(blind, undefined, 'its folder alone names no issue the daemon knows');
    asked.length = 0;
    const handed = await identifyWorktree({
      folder: real,
      root: rootReal,
      handedOver: 'ENG-77',
      worktreePath: daemon,
      identifiers: async () => [],
      realpath: fs.realpath,
    });
    assert.deepEqual(handed, { identifier: 'ENG-77', dir: real });
    assert.deepEqual(asked, ['ENG-77'], 'the issue handed over is asked first');
  });

  it('does not know, rather than knows none, while the daemon does not answer', async () => {
    const real = await realpath(tree);
    const rootReal = await realpath(wsRoot);
    await assert.rejects(
      identifyWorktree({
        folder: real,
        root: rootReal,
        worktreePath: async () => {
          throw new Error('the daemon answered 504 (diff_timeout)');
        },
        identifiers: async () => [],
        realpath: fs.realpath,
      }),
      WorktreeUnknown,
    );
  });

  it('finds an issue in the plain layout by its workspace key', async () => {
    const plain = join(root, 'plain-ws');
    const key = '__owner_repo_12.2F23';
    mkdirSync(join(plain, key), { recursive: true });
    const asked: string[] = [];
    const id = await identifyWorktree({
      folder: join(plain, key),
      root: plain,
      worktreePath: async (x) => {
        asked.push(x);
        return x === 'owner/repo#12' ? join(plain, key) : undefined;
      },
      identifiers: async () => ['ENG-1', 'owner/repo#12', 'owner/repo#13'],
      realpath: fs.realpath,
    });
    assert.equal(id?.identifier, 'owner/repo#12');
    assert.deepEqual(asked, ['owner/repo#12']);
  });

  it('finds a GitHub issue by its worktree folder name (#400: _12, not #12)', async () => {
    const wt = join(wsRoot, 'worktrees', '_12');
    sh(project, 'worktree', 'add', '--quiet', '--detach', wt, 'HEAD');
    const real = await realpath(wt);
    const asked: string[] = [];
    const id = await identifyWorktree({
      folder: real,
      root: await realpath(wsRoot),
      worktreePath: async (x) => {
        asked.push(x);
        return x === '#12' ? wt : undefined;
      },
      identifiers: async () => ['_12', '#12', '12'],
      realpath: fs.realpath,
    });
    assert.deepEqual(id, { identifier: '#12', dir: real });
    assert.deepEqual(asked, ['#12'], 'only the issue whose folder this is');
  });

  it('names folders as the daemon does (workspace.DirName)', () => {
    const cases: Array<[string, string]> = [
      ['#12', '_12'],
      ['12', '12'],
      ['_12', '___12.5F'],
      ['#_12', '____12.235F'],
      ['##12', '____12.2323'],
      ['#', '_'],
      ['ENG-12', 'ENG-12'],
      ['MY_PROJ-3', 'MY_PROJ-3'],
      ['owner/repo#12', '__owner_repo_12.2F23'],
      ['fix login', '__fix_login.20'],
      ['50%', '__50_.25'],
      ['é', '___.U0000E9'],
      ['', '__.'],
      ['.', '__..'],
      ['..', '__...'],
    ];
    for (const [id, want] of cases) assert.equal(dirName(id), want, id);
  });

  it('reads the review in the worktree: the working tree against its merge base, nothing fetched', async () => {
    const co = await openWorktreeCheckout((d) => gitIn(d), tree);
    assert.ok(co.ok);
    const res = await worktreeChanges(co.value, 'ENG-42', 'main');
    assert.ok(res.ok, JSON.stringify(res));
    const ch = res.value;
    assert.equal(ch.worktree, await realpath(tree));
    assert.equal(ch.branch, 'itervox/eng-42');
    assert.equal(ch.base, 'main');
    assert.equal(ch.mergeBase, sh(project, 'rev-parse', 'main'));
    assert.equal(ch.head, sh(tree, 'rev-parse', 'HEAD'));
    assert.deepEqual(
      ch.files
        .map((f) => [f.path, f.status, f.additions, f.deletions, f.binary, Boolean(f.untracked)])
        .sort((a, b) => String(a[0]).localeCompare(String(b[0]))),
      [
        ['blob.bin', 'A', 0, 0, true, true],
        ['gone.ts', 'D', 0, 1, false, false],
        ['keep.ts', 'M', 3, 1, false, false],
        ['new file.ts', 'A', 2, 0, false, true],
      ],
    );
  });

  it('reads the hunks of a changed file and of an untracked one', async () => {
    const co = await openWorktreeCheckout((d) => gitIn(d), tree);
    assert.ok(co.ok);
    const mb = sh(project, 'rev-parse', 'main');
    const keep = await worktreeHunks(co.value.git, co.value.root, mb, { path: 'keep.ts' });
    assert.deepEqual([...keep.added].sort(), [2, 6, 7]);
    assert.deepEqual([...keep.deleted], [2]);
    const fresh = await worktreeHunks(co.value.git, co.value.root, mb, {
      path: 'new file.ts',
      untracked: true,
    });
    assert.deepEqual(fresh.head, [[1, 2]]);
    assert.deepEqual([...fresh.added], [1, 2]);
    assert.deepEqual(await untrackedStats(co.value.root, 'blob.bin'), { lines: 0, binary: true });
  });

  it('never reads an untracked path that is not a regular file, nor more than the cap of one', async () => {
    const dir = join(root, 'special');
    mkdirSync(dir);
    // A big file, sparse (nothing is written to the disk), and a link to it.
    truncateSync(
      (writeFileSync(join(dir, 'big.bin'), ''), join(dir, 'big.bin')),
      300 * 1024 * 1024,
    );
    symlinkSync(join(dir, 'big.bin'), join(dir, 'to-big'));
    assert.deepEqual(await untrackedStats(dir, 'to-big'), {
      lines: 0,
      binary: false,
      special: true,
    });
    // Over the cap: sniffed only (here, NULs in its head), never counted.
    assert.deepEqual(await untrackedStats(dir, 'big.bin'), { lines: 0, binary: true });
    writeFileSync(join(dir, 'long.txt'), 'line\n'.repeat(UNTRACKED_MAX_BYTES / 5 + 10));
    assert.deepEqual(await untrackedStats(dir, 'long.txt'), { lines: 0, binary: false });
    writeFileSync(join(dir, 'short.txt'), 'a\nb\nc');
    assert.deepEqual(await untrackedStats(dir, 'short.txt'), { lines: 3, binary: false });
    // A FIFO, and a link to one: a read would wait for a writer forever.
    execFileSync('mkfifo', [join(dir, 'pipe')]);
    symlinkSync(join(dir, 'pipe'), join(dir, 'to-pipe'));
    try {
      for (const p of ['pipe', 'to-pipe'])
        assert.deepEqual(
          await untrackedStats(dir, p),
          { lines: 0, binary: false, special: true },
          p,
        );
    } finally {
      // Lets a reader left waiting go (there is none unless the check above failed).
      try {
        closeSync(openSync(join(dir, 'pipe'), constants.O_WRONLY | constants.O_NONBLOCK));
      } catch {
        // No reader: as it should be.
      }
    }
  });

  it('lists the first UNTRACKED_MAX_FILES untracked files, and says how many more there are', async () => {
    const many = join(root, 'many');
    sh(root, 'init', '--quiet', '-b', 'main', many);
    sh(many, 'config', 'user.email', 'me@example.com');
    sh(many, 'config', 'user.name', 'Me');
    writeFileSync(join(many, 'a.txt'), 'a\n');
    sh(many, 'add', '-A');
    sh(many, 'commit', '--quiet', '-m', 'base');
    const base = sh(many, 'rev-parse', 'HEAD');
    for (let i = 0; i < UNTRACKED_MAX_FILES + 8; i++)
      writeFileSync(join(many, `new-${String(i).padStart(4, '0')}.txt`), 'x\n');
    const out = await worktreeFiles(gitIn(many), many, base);
    assert.equal(out.files.length, UNTRACKED_MAX_FILES);
    assert.equal(out.notListed, 8);
    assert.equal(
      notListedText(out.notListed),
      `8 more new files are not listed: only the first ${String(UNTRACKED_MAX_FILES)} new files are read.`,
    );
  });

  it('lists a link as a special file, read never', async () => {
    const co = await openWorktreeCheckout((d) => gitIn(d), tree);
    assert.ok(co.ok);
    const target = join(root, 'sparse.bin');
    writeFileSync(target, '');
    truncateSync(target, 300 * 1024 * 1024);
    symlinkSync(target, join(tree, 'big-link'));
    try {
      const res = await worktreeChanges(co.value, 'ENG-42', 'main');
      assert.ok(res.ok);
      const link = res.value.files.find((f) => f.path === 'big-link');
      assert.deepEqual(link && [link.status, link.untracked, link.special, link.additions], [
        'A',
        true,
        true,
        0,
      ]);
      const h = await worktreeHunks(co.value.git, co.value.root, res.value.mergeBase, {
        path: 'big-link',
        untracked: true,
      });
      assert.deepEqual(h.head, []);
    } finally {
      rmSync(join(tree, 'big-link'));
    }
  });
});
