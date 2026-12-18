// git.ts: the -z parsers (renames, spaces in paths, binary files), the hunk
// reader, the checks on names from the daemon, and the commands against
// real repositories in a temporary folder (a bare "origin", a clone of it).

import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import { mkdirSync, mkdtempSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { after, before, describe, it } from 'node:test';
import {
  changedFiles,
  checkBranchName,
  checkoutTracking,
  commitOf,
  currentBranch,
  fetchBranch,
  fileAt,
  fileHunks,
  gitEnv,
  gitIn,
  gitSaid,
  isClean,
  joinChanges,
  mergeBase,
  parseHunks,
  parseNameStatusZ,
  parseNumstatZ,
  pickRemote,
  plausibleRefName,
  plausibleRemoteName,
  remoteDefaultBranch,
  remotes,
  repoRoot,
  workingFileState,
} from '../git';

describe('git output', () => {
  it('reads --name-status -z, renames and spaces included', () => {
    const out =
      'A\0added file.txt\0M\0b.bin\0D\0del.txt\0M\0src/keep.ts\0R082\0old name.txt\0new dir/name.txt\0';
    assert.deepEqual(parseNameStatusZ(out), [
      { status: 'A', path: 'added file.txt' },
      { status: 'M', path: 'b.bin' },
      { status: 'D', path: 'del.txt' },
      { status: 'M', path: 'src/keep.ts' },
      { status: 'R', path: 'new dir/name.txt', oldPath: 'old name.txt' },
    ]);
    // A copy is an added file, a type change a modified one; a cut record ends the list.
    assert.deepEqual(parseNameStatusZ('C075\0a\0b\0T\0link\0M\0'), [
      { status: 'A', path: 'b' },
      { status: 'M', path: 'link' },
    ]);
    assert.deepEqual(parseNameStatusZ(''), []);
  });

  it('reads --numstat -z, renames, spaces, tabs and binary files included', () => {
    const out =
      '1\t0\tadded file.txt\0-\t-\tb.bin\0' +
      '0\t1\tdel.txt\0' +
      '3\t2\tsrc/keep.ts\0' +
      '1\t0\t\0old name.txt\0new dir/name.txt\0' +
      '2\t2\ttab\there.txt\0';
    assert.deepEqual(parseNumstatZ(out), [
      { path: 'added file.txt', additions: 1, deletions: 0, binary: false },
      { path: 'b.bin', additions: 0, deletions: 0, binary: true },
      { path: 'del.txt', additions: 0, deletions: 1, binary: false },
      { path: 'src/keep.ts', additions: 3, deletions: 2, binary: false },
      {
        path: 'new dir/name.txt',
        oldPath: 'old name.txt',
        additions: 1,
        deletions: 0,
        binary: false,
      },
      { path: 'tab\there.txt', additions: 2, deletions: 2, binary: false },
    ]);
  });

  it('joins the two lists by the head path', () => {
    const files = joinChanges(
      parseNameStatusZ('R090\0a.ts\0b.ts\0M\0c.ts\0'),
      parseNumstatZ('4\t1\t\0a.ts\0b.ts\0'),
    );
    assert.deepEqual(files, [
      { status: 'R', path: 'b.ts', oldPath: 'a.ts', additions: 4, deletions: 1, binary: false },
      { status: 'M', path: 'c.ts', additions: 0, deletions: 0, binary: false },
    ]);
  });

  it('reads a one-file diff’s hunks, on both sides', () => {
    const patch = [
      'diff --git a/x.ts b/x.ts',
      '--- a/x.ts',
      '+++ b/x.ts',
      '@@ -2,4 +2,5 @@ head',
      ' two',
      '-three',
      '+THREE',
      '+three and a half',
      ' four',
      ' five',
      '@@ -20 +21,0 @@',
      '-twenty',
      '\\ No newline at end of file',
      '@@ -30,2 +30,2 @@',
      ' --- a line that looks like a header',
      '-+++ and another',
      '+fixed',
    ].join('\n');
    const h = parseHunks(patch);
    assert.deepEqual(h.base, [
      [2, 5],
      [20, 20],
      [30, 31],
    ]);
    assert.deepEqual(h.head, [
      [2, 6],
      [30, 31],
    ]);
    assert.deepEqual(
      [...h.added].sort((a, b) => a - b),
      [3, 4, 31],
    );
    assert.deepEqual(
      [...h.deleted].sort((a, b) => a - b),
      [3, 20, 31],
    );
    const added = parseHunks('@@ -0,0 +1,2 @@\n+a\n+b\n');
    assert.deepEqual([added.base, added.head, [...added.added]], [[], [[1, 2]], [1, 2]]);
  });

  it('takes from the daemon only names that cannot be an option or odd bytes', () => {
    for (const ok of ['itervox/eng-42', 'feature/ünï', 'a.b_c'])
      assert.equal(plausibleRefName(ok), true, ok);
    for (const bad of ['', '-x', '--upload-pack=evil', 'a\nb', 'tab\there', 'x'.repeat(256)])
      assert.equal(plausibleRefName(bad), false, JSON.stringify(bad));
    assert.equal(plausibleRemoteName('origin'), true);
    assert.equal(plausibleRemoteName('my-fork'), true);
    for (const bad of ['-o', '', 'a..b', '.x', 'a b'])
      assert.equal(plausibleRemoteName(bad), false, bad);
    assert.equal(pickRemote(['fork', 'origin']), 'origin');
    assert.equal(pickRemote(['fork']), 'fork');
    assert.equal(pickRemote([]), undefined);
  });

  it('says what git said, without credentials in a URL', () => {
    const r = {
      code: 128,
      stdout: Buffer.from(''),
      stderr:
        "\nfatal: unable to access 'https://bot:s3cret@git.example.com/x.git/': Could not resolve host\n",
    };
    assert.equal(
      gitSaid(r),
      "unable to access 'https://git.example.com/x.git/': Could not resolve host",
    );
  });

  it('runs git without the variables that pick another repository, and never prompts', () => {
    const env = gitEnv({
      PATH: '/bin',
      GIT_DIR: '/elsewhere/.git',
      git_work_tree: '/elsewhere',
      GIT_CONFIG_KEY_0: 'core.hooksPath',
      GIT_CONFIG_VALUE_0: '/x',
      GIT_SSH_COMMAND: 'ssh -i key',
    });
    assert.deepEqual(env, {
      PATH: '/bin',
      GIT_SSH_COMMAND: 'ssh -i key',
      GIT_TERMINAL_PROMPT: '0',
      GIT_OPTIONAL_LOCKS: '0',
    });
  });
});

/** git in `dir`, for setting repositories up (the code under test runs its own). */
const sh = (dir: string, ...args: string[]): string =>
  execFileSync('git', args, {
    cwd: dir,
    env: { ...gitEnv(process.env), GIT_AUTHOR_DATE: '2026-12-01T10:00:00Z' },
    encoding: 'utf8',
    stdio: ['ignore', 'pipe', 'pipe'],
  }).trim();

describe('git commands', () => {
  let root = '';
  let origin = '';
  let agent = '';
  let mine = '';

  before(() => {
    root = mkdtempSync(join(tmpdir(), 'itervox-crew-git-'));
    origin = join(root, 'origin.git');
    agent = join(root, 'agent');
    mine = join(root, 'mine');
    sh(root, 'init', '--quiet', '--bare', '-b', 'main', origin);
    sh(root, 'clone', '--quiet', origin, agent);
    for (const d of [agent]) {
      sh(d, 'config', 'user.email', 'agent@example.com');
      sh(d, 'config', 'user.name', 'Agent');
    }
    writeFileSync(join(agent, 'keep.txt'), 'a\nb\nc\nd\ne\nf\n');
    writeFileSync(join(agent, 'old name.txt'), 'one\ntwo\nthree\nfour\nfive\n');
    sh(agent, 'add', '-A');
    sh(agent, 'commit', '--quiet', '-m', 'base');
    sh(agent, 'push', '--quiet', 'origin', 'main');
    sh(agent, 'switch', '--quiet', '-c', 'itervox/demo-1');
    writeFileSync(join(agent, 'keep.txt'), 'a\nB\nc\nd\ne\nf\n');
    mkdirSync(join(agent, 'new dir'));
    sh(agent, 'mv', 'old name.txt', 'new dir/new name.txt');
    writeFileSync(join(agent, 'added [1].txt'), 'hello\n');
    writeFileSync(join(agent, '-dash.txt'), 'dash\n');
    sh(agent, 'add', '-A');
    sh(agent, 'commit', '--quiet', '-m', 'work');
    sh(agent, 'push', '--quiet', 'origin', 'itervox/demo-1');
    sh(root, 'clone', '--quiet', origin, mine);
    sh(mine, 'config', 'user.email', 'me@example.com');
    sh(mine, 'config', 'user.name', 'Me');
  });

  after(() => rmSync(root, { recursive: true, force: true }));

  it('tells a working file that is the commit’s from one edited since, and from a new one', async () => {
    const git = gitIn(agent);
    const head = sh(agent, 'rev-parse', 'HEAD');
    assert.equal(await workingFileState(git, head, 'keep.txt'), 'clean');
    assert.equal(await workingFileState(git, head, '-dash.txt'), 'clean');
    writeFileSync(join(agent, 'keep.txt'), 'a\nB\nc\nd\ne\nf\ng\n');
    assert.equal(await workingFileState(git, head, 'keep.txt'), 'changed');
    writeFileSync(join(agent, 'fresh.txt'), 'new\n');
    assert.equal(await workingFileState(git, head, 'fresh.txt'), 'untracked');
    sh(agent, 'add', 'fresh.txt');
    assert.equal(
      await workingFileState(git, head, 'fresh.txt'),
      'changed',
      'staged, not committed',
    );
    const base = sh(agent, 'rev-parse', 'origin/main');
    assert.equal(
      await workingFileState(git, base, 'added [1].txt'),
      'changed',
      'not in that commit',
    );
    sh(agent, 'rm', '--quiet', '--cached', 'fresh.txt');
    sh(agent, 'checkout', '--quiet', '--', 'keep.txt');
    rmSync(join(agent, 'fresh.txt'));
    await assert.rejects(workingFileState(git, 'HEAD', 'keep.txt'), /not a commit id/);
  });

  it('checks a branch name with check-ref-format, and wants it back unchanged', async () => {
    const git = gitIn(mine);
    assert.equal(await checkBranchName(git, 'itervox/demo-1'), true);
    assert.equal(await checkBranchName(git, 'feature/ünï'), true);
    // @{-1} passes check-ref-format --branch, as another branch's name: refused.
    sh(mine, 'switch', '--quiet', '-c', 'scratch');
    sh(mine, 'switch', '--quiet', 'main');
    assert.equal(sh(mine, 'check-ref-format', '--branch', '@{-1}'), 'scratch');
    for (const bad of ['@{-1}', '-x', 'a..b', 'a b', 'HEAD', 'x.lock', 'a:b', 'x/', ''])
      assert.equal(await checkBranchName(git, bad), false, bad);
  });

  it('finds the checkout, its remote and the remote’s default branch', async () => {
    const git = gitIn(join(mine));
    assert.equal(await repoRoot(git), mine);
    assert.deepEqual(await remotes(git), ['origin']);
    assert.equal(await remoteDefaultBranch(git, 'origin'), 'main');
    assert.equal(await repoRoot(gitIn(root)), null);
  });

  it('fetches a branch, and tells a branch the remote does not have', async () => {
    const git = gitIn(mine);
    assert.deepEqual(await fetchBranch(git, 'origin', 'itervox/demo-1'), { ok: true });
    const head = await commitOf(git, 'refs/remotes/origin/itervox/demo-1');
    assert.equal(head, sh(agent, 'rev-parse', 'HEAD'));
    const missing = await fetchBranch(git, 'origin', 'itervox/nope');
    assert.equal(missing.ok, false);
    assert.equal(!missing.ok && missing.missing, true);
    const gone = await fetchBranch(git, 'nowhere', 'itervox/demo-1');
    assert.equal(!gone.ok && gone.missing, false);
  });

  it('lists the changes against the merge base, and shows both sides', async () => {
    const git = gitIn(mine);
    await fetchBranch(git, 'origin', 'itervox/demo-1');
    const head = await commitOf(git, 'refs/remotes/origin/itervox/demo-1');
    const main = await commitOf(git, 'refs/remotes/origin/main');
    assert.ok(head && main);
    const mb = await mergeBase(git, main, head);
    assert.equal(mb, main);
    const files = await changedFiles(git, mb, head);
    assert.deepEqual(files, [
      { status: 'A', path: '-dash.txt', additions: 1, deletions: 0, binary: false },
      { status: 'A', path: 'added [1].txt', additions: 1, deletions: 0, binary: false },
      { status: 'M', path: 'keep.txt', additions: 1, deletions: 1, binary: false },
      {
        status: 'R',
        path: 'new dir/new name.txt',
        oldPath: 'old name.txt',
        additions: 0,
        deletions: 0,
        binary: false,
      },
    ]);
    assert.equal((await fileAt(git, mb, 'keep.txt')).toString(), 'a\nb\nc\nd\ne\nf\n');
    assert.equal((await fileAt(git, head, 'keep.txt')).toString(), 'a\nB\nc\nd\ne\nf\n');
    assert.equal(
      (await fileAt(git, head, 'new dir/new name.txt')).toString(),
      'one\ntwo\nthree\nfour\nfive\n',
    );
    // A path not in the commit is an error, even one git could take for a
    // pathspec ("[" is a glob character).
    await assert.rejects(fileAt(git, mb, 'added [1].txt'), /does not exist|bad revision/);
    assert.equal((await fileAt(git, head, 'added [1].txt')).toString(), 'hello\n');
    // A path that starts with "-" is never an option.
    assert.equal((await fileAt(git, head, '-dash.txt')).toString(), 'dash\n');
    assert.deepEqual((await fileHunks(git, mb, head, '-dash.txt')).head, [[1, 1]]);
    // A path with glob characters is a literal pathspec.
    const h = await fileHunks(git, mb, head, 'added [1].txt');
    assert.deepEqual(h.head, [[1, 1]]);
    const k = await fileHunks(git, mb, head, 'keep.txt');
    assert.deepEqual(
      [k.base, k.head, [...k.added], [...k.deleted]],
      [[[1, 5]], [[1, 5]], [2], [2]],
    );
    await assert.rejects(changedFiles(git, '--output=x', head), /not a commit id/);
  });

  it('checks a branch out: refused with uncommitted changes, else created, fast-forwarded or left', async () => {
    const git = gitIn(mine);
    await fetchBranch(git, 'origin', 'itervox/demo-1');
    writeFileSync(join(mine, 'keep.txt'), 'mine\n');
    assert.equal(await isClean(git), false);
    assert.deepEqual(await checkoutTracking(git, 'origin', 'itervox/demo-1'), {
      ok: false,
      why: 'dirty',
    });
    assert.equal(sh(mine, 'status', '--porcelain'), 'M keep.txt', 'nothing was stashed or reset');
    sh(mine, 'checkout', '--quiet', '--', 'keep.txt');
    // An untracked file does not stop it.
    writeFileSync(join(mine, 'notes.md'), 'mine\n');
    assert.deepEqual(await checkoutTracking(git, 'origin', 'itervox/demo-1'), {
      ok: true,
      how: 'created',
    });
    assert.equal(await currentBranch(git), 'itervox/demo-1');
    assert.equal(sh(mine, 'rev-parse', '--abbrev-ref', '@{upstream}'), 'origin/itervox/demo-1');
    assert.deepEqual(await checkoutTracking(git, 'origin', 'itervox/demo-1'), {
      ok: true,
      how: 'switched',
    });
    // The agent pushes again: switching back brings the local branch up to it.
    sh(mine, 'switch', '--quiet', 'main');
    writeFileSync(join(agent, 'keep.txt'), 'a\nB\nC\nd\ne\nf\n');
    sh(agent, 'commit', '--quiet', '-am', 'more');
    sh(agent, 'push', '--quiet', 'origin', 'itervox/demo-1');
    await fetchBranch(git, 'origin', 'itervox/demo-1');
    assert.deepEqual(await checkoutTracking(git, 'origin', 'itervox/demo-1'), {
      ok: true,
      how: 'fast-forwarded',
    });
    assert.equal(sh(mine, 'rev-parse', 'HEAD'), sh(agent, 'rev-parse', 'HEAD'));
    // A local commit the remote does not have: switched to, left as it is.
    writeFileSync(join(mine, 'mine.txt'), 'x\n');
    sh(mine, 'add', 'mine.txt');
    sh(mine, 'commit', '--quiet', '-m', 'mine');
    const mineHead = sh(mine, 'rev-parse', 'HEAD');
    sh(agent, 'commit', '--quiet', '--allow-empty', '-m', 'theirs');
    sh(agent, 'push', '--quiet', 'origin', 'itervox/demo-1');
    sh(mine, 'switch', '--quiet', 'main');
    await fetchBranch(git, 'origin', 'itervox/demo-1');
    assert.deepEqual(await checkoutTracking(git, 'origin', 'itervox/demo-1'), {
      ok: true,
      how: 'diverged',
    });
    assert.equal(sh(mine, 'rev-parse', 'HEAD'), mineHead);
  });
});
