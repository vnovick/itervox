// A machine for the worktree tests (worktree.extension.test.ts,
// handoff.extension.test.ts): in a temporary folder, a project checkout and
// its origin, the agents' worktrees of it under the daemon's workspace root
// (ENG-42: a commit on its branch, pushed, then a change not committed and
// a new file; ENG-43: never pushed), a fake daemon on a local port whose
// diff names those worktrees, and the daemon registry in a temporary home.
// What the daemon answers is changed through `daemon`.

import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import { mkdirSync, mkdtempSync, realpathSync, rmSync, writeFileSync } from 'node:fs';
import { createServer, type Server } from 'node:http';
import type { AddressInfo } from 'node:net';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { gitEnv } from '../git';

export const sleep = (ms: number) => new Promise((r) => setTimeout(r, ms));

export async function until(cond: () => boolean, what: string, ms = 10000): Promise<void> {
  for (const end = Date.now() + ms; !cond(); await sleep(10))
    if (Date.now() > end) assert.fail(`timed out waiting for ${what}`);
}

export const sh = (dir: string, ...args: string[]): string =>
  execFileSync('git', args, {
    cwd: dir,
    env: gitEnv(process.env),
    encoding: 'utf8',
    stdio: ['ignore', 'pipe', 'pipe'],
  }).trim();

export const WORLD_TOKEN = 'generated-token-0123456789abcdef';
export const STARTED_AT = '2026-12-18T09:00:00Z';
export const PR_URL = 'https://github.com/acme/project/pull/42';

export interface WorktreeWorld {
  root: string;
  home: string;
  reg: string;
  project: string;
  /** The daemon's workspace root. */
  ws: string;
  /** ENG-42's worktree. */
  tree: string;
  /** ENG-43's worktree (its branch never pushed). */
  tree43: string;
  base: string;
  /** Every request the daemon got, with its Authorization header. */
  seen: { path: string; auth?: string }[];
  /** Review requests the daemon took. */
  sent: { path: string; body: Record<string, unknown> }[];
  /** What the daemon answers; the tests change it. */
  daemon: {
    /** ENG-42's agent is at work. */
    running: boolean;
    /** ENG-43 is listed. */
    unpushed: boolean;
    /** An issue's diff answers this status instead (504: git did not answer in time). */
    diffStatus: Record<string, number>;
    /** An issue's worktreePath instead of its worktree. */
    worktreePath: Record<string, string>;
    /** ENG-42 has this pull request (in the state's history), whose head is `prHead`. */
    pr: boolean;
    prHead: string;
  };
  /** Writes the daemon's registry record, `over` its fields. */
  writeRecord(over?: Record<string, unknown>): void;
  close(): Promise<void>;
}

export async function worktreeWorld(name: string): Promise<WorktreeWorld> {
  const root = realpathSync(mkdtempSync(join(tmpdir(), `itervox-crew-${name}-`)));
  const home = join(root, 'home');
  const reg = join(home, '.itervox', 'daemons');
  mkdirSync(reg, { recursive: true });
  const origin = join(root, 'origin.git');
  const project = join(root, 'project');
  const ws = join(home, '.itervox', 'workspaces', 'project-1');
  const tree = join(ws, 'worktrees', 'ENG-42');
  const tree43 = join(ws, 'worktrees', 'ENG-43');
  sh(root, 'init', '--quiet', '--bare', '-b', 'main', origin);
  sh(root, 'clone', '--quiet', origin, project);
  sh(project, 'config', 'user.email', 'me@example.com');
  sh(project, 'config', 'user.name', 'Me');
  writeFileSync(join(project, 'keep.ts'), 'one\ntwo\nthree\nfour\nfive\n');
  writeFileSync(join(project, 'WORKFLOW.md'), '---\nitervox_schema_version: 2\n---\n');
  sh(project, 'add', '-A');
  sh(project, 'commit', '--quiet', '-m', 'base');
  sh(project, 'push', '--quiet', 'origin', 'main');
  mkdirSync(join(ws, 'worktrees'), { recursive: true });
  sh(project, 'worktree', 'add', '--quiet', '-b', 'itervox/eng-42', tree, 'origin/main');
  writeFileSync(join(tree, 'keep.ts'), 'one\nTWO\nthree\nfour\nfive\n');
  // A file the commit adds and nothing changes since: its lines are the pull request's.
  writeFileSync(join(tree, 'clean.ts'), 'export const clean = 1;\n');
  sh(tree, 'add', 'clean.ts');
  sh(tree, 'commit', '--quiet', '-am', 'ENG-42: two');
  sh(tree, 'push', '--quiet', 'origin', 'itervox/eng-42');
  // What the agent has not committed yet.
  writeFileSync(join(tree, 'keep.ts'), 'one\nTWO\nthree\nfour\nfive\nsix\n');
  writeFileSync(join(tree, 'added.ts'), 'export const a = 1;\n');
  sh(project, 'worktree', 'add', '--quiet', '-b', 'itervox/eng-43', tree43, 'origin/main');
  writeFileSync(join(tree43, 'keep.ts'), 'one\ntwo\nthree\nfour\nfive\nsix\n');

  const seen: WorktreeWorld['seen'] = [];
  const sent: WorktreeWorld['sent'] = [];
  const daemon: WorktreeWorld['daemon'] = {
    running: false,
    unpushed: false,
    diffStatus: {},
    worktreePath: {},
    pr: false,
    prHead: sh(tree, 'rev-parse', 'HEAD'),
  };
  const trees: Record<string, string> = { 'ENG-42': tree, 'ENG-43': tree43 };
  const issue = (id: string) => ({
    identifier: id,
    title: id === 'ENG-42' ? 'Two' : 'Six',
    state: 'In Review',
    orchestratorState: id === 'ENG-42' && daemon.running ? 'running' : 'idle',
  });
  const server: Server = createServer((req, res) => {
    const url = new URL(req.url ?? '/', 'http://x');
    const path = url.pathname;
    seen.push({ path: `${path}${url.search}`, auth: req.headers.authorization });
    res.setHeader('Content-Type', 'application/json');
    if (path === '/api/v1/health')
      return res.end(JSON.stringify({ status: 'ok', pid: process.pid, startedAt: STARTED_AT }));
    if (req.headers.authorization !== `Bearer ${WORLD_TOKEN}`) {
      res.statusCode = 401;
      return res.end(JSON.stringify({ error: { code: 'unauthorized', message: 'no' } }));
    }
    const diff = /^\/api\/v1\/issues\/([^/]+)\/diff$/.exec(path);
    if (diff) {
      const id = decodeURIComponent(diff[1]);
      const status = daemon.diffStatus[id];
      if (status) {
        res.statusCode = status;
        return res.end(
          JSON.stringify({ error: { code: 'diff_timeout', message: 'git did not answer' } }),
        );
      }
      if (!trees[id]) {
        res.statusCode = 404;
        return res.end(JSON.stringify({ error: { code: 'no_worktree', message: 'none' } }));
      }
      const pr = id === 'ENG-42' && daemon.pr && url.searchParams.get('source') !== 'worktree';
      return res.end(
        JSON.stringify({
          identifier: id,
          base: 'origin/main',
          files: [],
          worktreePath: daemon.worktreePath[id] ?? trees[id],
          ...(pr ? { source: 'pr', prUrl: PR_URL, headSha: daemon.prHead } : {}),
        }),
      );
    }
    const continued = /^\/api\/v1\/issues\/([^/]+)\/review-continue$/.exec(path);
    if (req.method === 'POST' && continued) {
      let body = '';
      req.on('data', (c: Buffer) => (body += c.toString()));
      req.on('end', () => {
        sent.push({ path, body: JSON.parse(body) as Record<string, unknown> });
        res.end(JSON.stringify({ delivery: 'queued' }));
      });
      return;
    }
    const one = /^\/api\/v1\/issues\/([^/]+)$/.exec(path);
    if (one && trees[decodeURIComponent(one[1])])
      return res.end(JSON.stringify(issue(decodeURIComponent(one[1]))));
    switch (path) {
      case '/api/v1/summary':
        return res.end(
          JSON.stringify({
            counts: { running: daemon.running ? 1 : 0, inputRequired: 0 },
            needsYou: [],
          }),
        );
      case '/api/v1/whoami':
        return res.end(JSON.stringify({ scope: 'operator' }));
      case '/api/v1/state':
        return res.end(
          JSON.stringify({
            running: daemon.running ? [{ identifier: 'ENG-42', kind: 'worker' }] : [],
            retrying: [],
            paused: [],
            inputRequired: [],
            history: daemon.pr
              ? [
                  {
                    identifier: 'ENG-42',
                    finishedAt: '2026-12-18T10:00:00Z',
                    prUrl: PR_URL,
                    prOutcome: 'open',
                  },
                ]
              : [],
            activeStates: ['Todo', 'In Progress'],
            terminalStates: ['Done'],
            completionState: 'In Review',
            capabilities: ['review_continue'],
            feedSeq: 1,
          }),
        );
      case '/api/v1/issues':
        return res.end(
          JSON.stringify([issue('ENG-42'), ...(daemon.unpushed ? [issue('ENG-43')] : [])]),
        );
      default:
        res.statusCode = 404;
        return res.end(JSON.stringify({ error: { code: 'not_found', message: 'no' } }));
    }
  });
  await new Promise<void>((r) => server.listen(0, '127.0.0.1', r));
  const base = `http://127.0.0.1:${String((server.address() as AddressInfo).port)}`;

  const logs = join(home, '.itervox', 'logs', 'project');
  mkdirSync(logs, { recursive: true });
  writeFileSync(join(logs, 'api-token'), `${WORLD_TOKEN}\n`, { mode: 0o600 });
  const writeRecord = (over: Record<string, unknown> = {}) =>
    writeFileSync(
      join(reg, `${String(process.pid)}.json`),
      JSON.stringify({
        schema_version: 1,
        pid: process.pid,
        workflow: join(project, 'WORKFLOW.md'),
        project_dir: project,
        url: `${base}/`,
        version: '0.3.0',
        started_at: STARTED_AT,
        token_required: true,
        token_source: 'generated',
        token_file: join(logs, 'api-token'),
        logs_dir: logs,
        executable: '',
        hub_member: false,
        workspace_root: ws,
        ...over,
      }),
    );
  writeRecord();
  mkdirSync(join(project, '.itervox'));
  writeFileSync(
    join(project, '.itervox', 'daemon.pid'),
    `${String(process.pid)}\t${project}/WORKFLOW.md\tflock\n`,
  );
  return {
    root,
    home,
    reg,
    project,
    ws,
    tree,
    tree43,
    base,
    seen,
    sent,
    daemon,
    writeRecord,
    async close() {
      await new Promise((r) => server.close(r));
      rmSync(root, { recursive: true, force: true });
    },
  };
}
