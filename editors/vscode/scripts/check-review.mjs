#!/usr/bin/env node
// Review in the editor against real git. Makes a temporary project: a bare
// "origin" with a base branch (main) and an agent's branch that adds,
// modifies, deletes and renames files (one with a space in its path, one
// binary), plus a branch the agent never pushed; your checkout is a clone
// of it. A fake daemon on a local port serves the issue rows, the state
// (the tracker's completion state, the run's pull request), the diff's
// base, and takes POST .../review-continue. Then, with the extension's own
// code (out/), it checks that:
//
//   - the readiness rule lists the issue in the completion state, and its
//     branch is the one the daemon's worker uses
//   - the branch is fetched and compared with its merge base on main: each
//     changed file's status (A/M/D/R), path and +/− counts
//   - both sides of each diff are the files at the merge base and at the
//     head (empty for the missing side of an added or deleted file)
//   - comments on the diff's lines carry the lines quoted as diff lines,
//     and the review sent is the request the dashboard's draft sends
//   - a branch that is not on the remote is said to be so, nothing fetched
//   - check out refuses while a tracked file has uncommitted changes and
//     touches nothing, then creates a local branch tracking the remote one
//
// No daemon binary, agent CLI or tracker is used. Needs `pnpm build` first.
//
// Usage: node scripts/check-review.mjs

import { execFileSync } from 'node:child_process';
import { existsSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs';
import { createServer } from 'node:http';
import { createRequire } from 'node:module';
import { tmpdir } from 'node:os';
import { dirname, join, resolve } from 'node:path';
import { fileURLToPath } from 'node:url';

const ext = resolve(dirname(fileURLToPath(import.meta.url)), '..');
const require = createRequire(import.meta.url);

let failed = false;
const say = (line) => console.log(`review check: ${line}`);
const check = (cond, line) => {
  say(`${cond ? 'ok  ' : 'FAIL'} ${line}`);
  if (!cond) failed = true;
};
const same = (a, b) => JSON.stringify(a) === JSON.stringify(b);

for (const file of ['out/git.js', 'out/changes.js', 'out/review.js', 'out/reviewWatcher.js']) {
  if (!existsSync(join(ext, file))) {
    console.error(`review check: ${file} is missing; run \`pnpm build\` first`);
    process.exit(1);
  }
}
const git = require('../out/git.js');
const {
  checkoutBranch,
  failureText,
  loadChanges,
  openCheckout,
  daemonBase,
} = require('../out/changes.js');
const review = require('../out/review.js');
const { ReviewWatcher } = require('../out/reviewWatcher.js');
const { daemonClient } = require('../out/client.js');

/** git for setting the repositories up (what is checked runs its own). */
const sh = (dir, ...args) =>
  execFileSync('git', args, {
    cwd: dir,
    env: git.gitEnv(process.env),
    encoding: 'utf8',
    stdio: ['ignore', 'pipe', 'pipe'],
  }).trim();
const lines = (n, upper) =>
  Array.from({ length: n }, (_, i) => (i + 1 === upper ? `LINE ${i + 1}` : `line ${i + 1}`))
    .join('\n')
    .concat('\n');

const root = mkdtempSync(join(tmpdir(), 'itervox-crew-review-check-'));
const origin = join(root, 'origin.git');
const agent = join(root, 'agent');
const mine = join(root, 'mine');
sh(root, 'init', '--quiet', '--bare', '-b', 'main', origin);
sh(root, 'clone', '--quiet', origin, agent);
sh(agent, 'config', 'user.email', 'agent@example.com');
sh(agent, 'config', 'user.name', 'Agent');
writeFileSync(join(agent, 'export.ts'), lines(20));
writeFileSync(join(agent, 'legacy.ts'), 'old code\n');
writeFileSync(join(agent, 'notes.md'), 'one\ntwo\nthree\nfour\nfive\nsix\n');
writeFileSync(join(agent, 'logo.bin'), Buffer.from([0, 1, 2, 3]));
sh(agent, 'add', '-A');
sh(agent, 'commit', '--quiet', '-m', 'base');
sh(agent, 'push', '--quiet', 'origin', 'main');
const branch = 'itervox/eng-42';
sh(agent, 'switch', '--quiet', '-c', branch);
writeFileSync(join(agent, 'export.ts'), `${lines(20, 3)}line 21\n`);
sh(agent, 'rm', '--quiet', 'legacy.ts');
mkdirSync(join(agent, 'docs'));
sh(agent, 'mv', 'notes.md', 'docs/release notes.md');
writeFileSync(join(agent, 'docs/release notes.md'), 'one\ntwo\nthree\nfour\nfive\nsix\nseven\n');
writeFileSync(join(agent, 'csv writer.ts'), 'export const csv = 1;\n');
writeFileSync(join(agent, 'logo.bin'), Buffer.from([0, 9, 9, 3]));
sh(agent, 'add', '-A');
sh(agent, 'commit', '--quiet', '-m', 'CSV export');
sh(agent, 'push', '--quiet', 'origin', branch);
// main moves on after the branch left it: the review must not show it.
sh(agent, 'switch', '--quiet', 'main');
writeFileSync(join(agent, 'unrelated.ts'), 'landed on main later\n');
sh(agent, 'add', '-A');
sh(agent, 'commit', '--quiet', '-m', 'unrelated');
sh(agent, 'push', '--quiet', 'origin', 'main');
sh(root, 'clone', '--quiet', origin, mine);
sh(mine, 'config', 'user.email', 'me@example.com');
sh(mine, 'config', 'user.name', 'Me');

const TOKEN = 'operator-token';
const PR = 'https://github.example.com/acme/app/pull/42';
const posted = [];
const server = createServer((req, res) => {
  const url = new URL(req.url ?? '/', 'http://daemon.test');
  res.setHeader('Content-Type', 'application/json');
  if (req.headers.authorization !== `Bearer ${TOKEN}`) {
    res.statusCode = 401;
    res.end(JSON.stringify({ error: { code: 'unauthorized', message: 'no token' } }));
    return;
  }
  if (req.method === 'POST' && /\/review-continue$/.test(url.pathname)) {
    let body = '';
    req.on('data', (c) => (body += c));
    req.on('end', () => {
      posted.push({ path: url.pathname, body: JSON.parse(body) });
      res.statusCode = 202;
      res.end(
        JSON.stringify({
          agent: { delivery: 'queued', movedTo: 'Todo' },
          pr: { posted: true, prUrl: PR },
        }),
      );
    });
    return;
  }
  switch (url.pathname) {
    case '/api/v1/state':
      res.end(
        JSON.stringify({
          running: [],
          completionState: 'In Review',
          activeStates: ['Todo', 'In Progress'],
          terminalStates: ['Done'],
          history: [
            {
              identifier: 'ENG-42',
              finishedAt: new Date().toISOString(),
              status: 'succeeded',
              kind: 'worker',
              prUrl: PR,
              prOutcome: 'open',
            },
          ],
          capabilities: ['review_continue'],
        }),
      );
      return;
    case '/api/v1/issues':
      res.end(
        JSON.stringify([
          {
            identifier: 'ENG-42',
            title: 'Add CSV export',
            state: 'In Review',
            orchestratorState: 'idle',
          },
          {
            identifier: 'ENG-9',
            title: 'Never pushed',
            state: 'In Review',
            orchestratorState: 'idle',
          },
          {
            identifier: 'ENG-1',
            title: 'Still going',
            state: 'In Progress',
            orchestratorState: 'running',
          },
        ]),
      );
      return;
    case '/api/v1/issues/ENG-42/diff':
      res.end(JSON.stringify({ identifier: 'ENG-42', base: 'origin/main', files: [] }));
      return;
    default:
      res.statusCode = 404;
      res.end(JSON.stringify({ error: { code: 'not_found', message: 'no route' } }));
  }
});
await new Promise((r) => server.listen(0, '127.0.0.1', r));
const base = `http://127.0.0.1:${server.address().port}`;
const found = {
  kind: 'found',
  folder: { id: `file://${mine}`, name: 'mine' },
  base,
  token: TOKEN,
  tokenFrom: 'stored',
};

try {
  // 1. The list.
  const watcher = new ReviewWatcher({ discover: async () => found, onChange: () => undefined });
  await watcher.poll();
  const ready = watcher.state.ready;
  check(
    same(
      ready.map((r) => [r.identifier, r.branch, r.why, r.pr?.url]),
      [
        ['ENG-42', branch, 'completion-state', PR],
        ['ENG-9', 'itervox/eng-9', 'completion-state', undefined],
      ],
    ),
    `ready for review: ${ready.map((r) => `${r.identifier} (${r.branch})`).join(', ')}; ENG-1 still running is not`,
  );

  // 2. The changes.
  const co = await openCheckout((dir) => git.gitIn(dir), join(mine));
  check(
    co.ok && co.value.root === mine && co.value.remote === 'origin',
    `checkout ${co.ok ? `${co.value.root}, remote ${co.value.remote}` : JSON.stringify(co)}`,
  );
  const hint = await daemonBase(daemonClient(base, TOKEN), 'ENG-42');
  check(hint === 'main', `the daemon's base: ${hint}`);
  const loaded = await loadChanges(co.value, 'ENG-42', branch, hint);
  if (!loaded.ok) throw new Error(`load: ${JSON.stringify(loaded.failure)}`);
  const ch = loaded.value;
  const files = ch.files
    .map(
      (f) =>
        `${f.status} ${f.oldPath ? `${f.oldPath} -> ` : ''}${f.path} ${f.binary ? 'binary' : `+${f.additions} -${f.deletions}`}`,
    )
    .sort();
  check(
    same(files, [
      'A csv writer.ts +1 -0',
      'D legacy.ts +0 -1',
      'M export.ts +2 -1',
      'M logo.bin binary',
      'R notes.md -> docs/release notes.md +1 -0',
    ]),
    `changed files against main at ${ch.mergeBase.slice(0, 7)}: ${files.join(' | ')}`,
  );
  check(
    ch.mergeBase === sh(agent, 'rev-parse', 'main~1') && ch.head === sh(agent, 'rev-parse', branch),
    'compared from the merge base (not main as it is now) to the branch head',
  );

  // 3. Both sides.
  const sides = async (path) => {
    const f = ch.files.find((x) => x.path === path);
    const { base: b, head: h } = review.docsFor('ENG-42', ch.mergeBase, ch.head, f);
    const read = async (d) => {
      const rev = review.docRev(d);
      return rev ? (await git.fileAt(co.value.git, rev, review.docFile(d))).toString('utf8') : '';
    };
    return [await read(b), await read(h)];
  };
  const [eb, eh] = await sides('export.ts');
  check(
    eb === lines(20) && eh === `${lines(20, 3)}line 21\n`,
    'export.ts: the base and the head as committed',
  );
  const [ab, ah] = await sides('csv writer.ts');
  check(
    ab === '' && ah === 'export const csv = 1;\n',
    '"csv writer.ts" (added): nothing on the left, the file on the right',
  );
  const [db, dh] = await sides('legacy.ts');
  check(
    db === 'old code\n' && dh === '',
    'legacy.ts (deleted): the file on the left, nothing on the right',
  );
  const [rb, rh] = await sides('docs/release notes.md');
  check(
    rb === 'one\ntwo\nthree\nfour\nfive\nsix\n' && rh === `${rb}seven\n`,
    '"docs/release notes.md" (renamed from notes.md): the old file on the left, the new on the right',
  );

  // 4. Comments, and the review sent.
  const hunks = await git.fileHunks(co.value.git, ch.mergeBase, ch.head, 'export.ts');
  const removed = await git.fileHunks(co.value.git, ch.mergeBase, ch.head, 'legacy.ts');
  check(
    same(hunks.head, [
      [1, 6],
      [18, 21],
    ]) &&
      same(hunks.base, [
        [1, 6],
        [18, 20],
      ]),
    `comments go on the diff's lines: head ${JSON.stringify(hunks.head)}, base ${JSON.stringify(hunks.base)}`,
  );
  const mem = new Map();
  const drafts = new review.Drafts({
    get: (k) => mem.get(k),
    update: async (k, v) => void mem.set(k, structuredClone(v)),
  });
  const meta = { title: 'Add CSV export', branch };
  await drafts.add('ENG-42', meta, {
    path: 'export.ts',
    side: 'RIGHT',
    line: 3,
    body: 'Why upper case?',
    quote: review.quoteLines(eh, 3, 3, 'RIGHT', hunks),
    head: ch.head,
  });
  await drafts.add('ENG-42', meta, {
    path: 'export.ts',
    side: 'RIGHT',
    line: 21,
    startLine: 18,
    body: 'Test the last line.',
    quote: review.quoteLines(eh, 18, 21, 'RIGHT', hunks),
    head: ch.head,
  });
  await drafts.add('ENG-42', meta, {
    path: 'legacy.ts',
    side: 'LEFT',
    line: 1,
    body: 'Keep this for one more release.',
    quote: review.quoteLines(db, 1, 1, 'LEFT', removed),
    head: ch.head,
  });
  const req = review.reviewRequest(drafts.get('ENG-42').comments, 'Otherwise fine.', {
    moveToActive: true,
    alsoPostOnPR: true,
  });
  const sent = await review.sendReview(daemonClient(base, TOKEN), 'ENG-42', req);
  const want = {
    path: '/api/v1/issues/ENG-42/review-continue',
    body: {
      comments: [
        { path: 'export.ts', line: 3, side: 'RIGHT', body: 'Why upper case?', quote: '+LINE 3' },
        {
          path: 'export.ts',
          line: 21,
          side: 'RIGHT',
          startLine: 18,
          startSide: 'RIGHT',
          body: 'Test the last line.',
          quote: ' line 18\n line 19\n line 20\n+line 21',
        },
        {
          path: 'legacy.ts',
          line: 1,
          side: 'LEFT',
          body: 'Keep this for one more release.',
          quote: '-old code',
        },
      ],
      note: 'Otherwise fine.',
      moveToActive: true,
      alsoPostOnPR: true,
    },
  };
  check(same(posted, [want]), `the review sent: ${JSON.stringify(posted[0]?.body)}`);
  check(
    sent.ok &&
      review.sentText('ENG-42', sent) ===
        'Sent to ENG-42: it moves to Todo, and a new run continues with your review.',
    `the daemon took it: "${sent.ok ? review.sentText('ENG-42', sent) : JSON.stringify(sent)}"`,
  );

  // 5. A branch that is not on the remote.
  const missing = await loadChanges(co.value, 'ENG-9', 'itervox/eng-9', 'main');
  check(
    !missing.ok && missing.failure.why === 'not-pushed',
    `ENG-9: ${missing.ok ? 'loaded?' : failureText(missing.failure)}`,
  );
  // A branch name git would read as an option is never used.
  const evil = await loadChanges(co.value, 'ENG-66', '--upload-pack=touch /tmp/x', 'main');
  check(
    !evil.ok && evil.failure.why === 'bad-branch',
    `a branch named like an option: ${evil.ok ? 'used!' : evil.failure.why}`,
  );

  // 6. Check out.
  writeFileSync(join(mine, 'export.ts'), 'my own change\n');
  const dirty = await checkoutBranch(co.value, branch);
  check(
    dirty.ok &&
      !dirty.value.ok &&
      dirty.value.why === 'dirty' &&
      readFileSync(join(mine, 'export.ts'), 'utf8') === 'my own change\n' &&
      sh(mine, 'rev-parse', '--abbrev-ref', 'HEAD') === 'main' &&
      sh(mine, 'stash', 'list') === '',
    'check out with an uncommitted change: refused; the change, the branch and the stash untouched',
  );
  sh(mine, 'checkout', '--quiet', '--', 'export.ts');
  const out = await checkoutBranch(co.value, branch);
  check(
    out.ok &&
      out.value.ok &&
      out.value.how === 'created' &&
      sh(mine, 'rev-parse', '--abbrev-ref', 'HEAD') === branch &&
      sh(mine, 'rev-parse', '--abbrev-ref', '@{upstream}') === `origin/${branch}` &&
      sh(mine, 'rev-parse', 'HEAD') === ch.head,
    `checked out ${branch}, tracking origin/${branch}, at the head reviewed`,
  );
} catch (err) {
  failed = true;
  say(`FAIL ${String(err?.stack ?? err)}`);
} finally {
  await new Promise((r) => server.close(r));
  rmSync(root, { recursive: true, force: true });
}
say(failed ? 'FAILED' : 'all checks passed');
process.exit(failed ? 1 : 0);
