#!/usr/bin/env node
// Finding the daemons, the hub and an issue's worktree against real
// daemons, with the extension's own code (out/). Starts two itervox daemons
// (ITERVOX_BIN, else <repo>/itervox from `make build`) in a temporary
// folder with HOME set to it, so the daemon registry, the hub and its token
// store live there and never in your home; their outbound HTTP(S) goes to a
// closed local port, and no issue has a pull request. A stand-in `claude`
// edits the issue's worktree and finishes. Then it checks that:
//
//   - each daemon's health answer, and the hub's, names the pid and start
//     time of its registry record (hub.lock): what the editor compares
//     before it sends a token there
//   - each project's window finds its daemon in the registry (from the
//     project folder and from a folder inside it) and connects with the
//     token the daemon generated: its summary answers 200; a folder
//     elsewhere finds none
//   - the second daemon, whose token the Itervox app would hold
//     (ITERVOX_SUPERVISOR_TOKEN), is said to need a token the editor
//     cannot read
//   - `itervox token create --hub ...`, run as the extension runs it
//     (execFile, no shell), makes a token the hub takes (whoami), and the
//     hub lists both projects with their summaries
//   - with it, the second project's window connects through the hub, and
//     the Projects view lists both, this window's marked
//   - an issue's worktreePath from the daemon's diff passes the checks; a
//     window on it, handed over the daemon, connects with the generated
//     token, the daemon confirms which issue it is, and its review is read
//     there: the agent's change and its new file
//
// No real agent CLI, tracker or model is used. Needs `pnpm build` first.
//
// Usage: node scripts/check-projects.mjs

import { execFileSync, spawn } from 'node:child_process';
import { randomBytes } from 'node:crypto';
import {
  chmodSync,
  existsSync,
  lstatSync,
  mkdirSync,
  mkdtempSync,
  readFileSync,
  realpathSync,
  rmSync,
  statSync,
  writeFileSync,
} from 'node:fs';
import { createRequire } from 'node:module';
import { createServer } from 'node:net';
import { tmpdir } from 'node:os';
import { dirname, join, resolve } from 'node:path';
import { fileURLToPath, pathToFileURL } from 'node:url';

const ext = resolve(dirname(fileURLToPath(import.meta.url)), '..');
const repo = resolve(ext, '../..');
const require = createRequire(import.meta.url);
const bin = process.env.ITERVOX_BIN ?? join(repo, 'itervox');

let failed = false;
const say = (line) => console.log(`projects check: ${line}`);
const check = (cond, line) => {
  say(`${cond ? 'ok  ' : 'FAIL'} ${line}`);
  if (!cond) failed = true;
};
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));

if (!existsSync(bin)) {
  console.error(
    `projects check: no itervox binary at ${bin}: run \`make build\` (or go build -o itervox ./cmd/itervox) in the repository, or set ITERVOX_BIN`,
  );
  process.exit(1);
}
for (const file of ['out/machine.js', 'out/discovery.js', 'out/hub.js', 'out/worktree.js']) {
  if (!existsSync(join(ext, file))) {
    console.error(`projects check: ${file} is missing; run \`pnpm build\` first`);
    process.exit(1);
  }
}
const { Machine, nodeTokenFileIO } = require('../out/machine.js');
const { discover } = require('../out/discovery.js');
const {
  HubWatch,
  hubClient,
  hubWhoami,
  itervoxBinary,
  mintHubToken,
  nodeExec,
} = require('../out/hub.js');
const { daemonClient, parseJSON } = require('../out/client.js');
const { daemonDiff } = require('../out/changes.js');
const { gitIn } = require('../out/git.js');
const { leaveHandoff, takeHandoff } = require('../out/handoff.js');
const { readProjects, projectDescription } = require('../out/projects.js');
const { readSummary } = require('../out/summary.js');
const {
  checkWorktree,
  identifyWorktree,
  openWorktreeCheckout,
  worktreeChanges,
} = require('../out/worktree.js');
const { readTokenFile, sameProcess } = require('../out/registry.js');

/** The stand-in `claude`: edits its folder (the worktree), then finishes. */
const FAKE_CLAUDE = `#!/usr/bin/env node
const fs = require('node:fs');
const args = process.argv.slice(2);
if (args.includes('--version')) { console.log('2.1.0 (Claude Code)'); process.exit(0); }
let prompt = '';
try { prompt = fs.readFileSync(0, 'utf8'); } catch {}
const id = (prompt.match(/DEMO-\\d+/) || ['DEMO-0'])[0];
try { fs.appendFileSync('README.md', 'changed by ' + id + '\\n'); } catch {}
fs.writeFileSync('notes-' + id + '.md', 'notes for ' + id + '\\n');
const sid = 'fake-' + id + '-' + process.pid;
const out = (o) => process.stdout.write(JSON.stringify(o) + '\\n');
out({ type: 'system', subtype: 'init', session_id: sid });
out({ type: 'assistant', session_id: sid,
      message: { content: [{ type: 'text', text: 'Done.' }], usage: { input_tokens: 10, output_tokens: 5 } } });
out({ type: 'result', subtype: 'success', session_id: sid, is_error: false, result: 'Done.' });
`;

async function freePort() {
  return new Promise((res, rej) => {
    const srv = createServer();
    srv.on('error', rej);
    srv.listen(0, '127.0.0.1', () => {
      const { port } = srv.address();
      srv.close(() => res(port));
    });
  });
}

const root = realpathSync(mkdtempSync(join(tmpdir(), 'itervox-crew-projects-check-')));
const home = join(root, 'home');
const registry = join(home, '.itervox', 'daemons');
mkdirSync(join(root, 'bin'), { recursive: true });
mkdirSync(home, { recursive: true });
writeFileSync(join(root, 'bin', 'claude'), FAKE_CLAUDE);
chmodSync(join(root, 'bin', 'claude'), 0o755);
const git = (cwd, ...args) =>
  execFileSync('git', ['-c', 'init.defaultBranch=main', ...args], {
    cwd,
    env: {
      ...process.env,
      GIT_AUTHOR_NAME: 'Check',
      GIT_AUTHOR_EMAIL: 'check@example.test',
      GIT_COMMITTER_NAME: 'Check',
      GIT_COMMITTER_EMAIL: 'check@example.test',
      GIT_TERMINAL_PROMPT: '0',
    },
    stdio: ['ignore', 'pipe', 'pipe'],
    encoding: 'utf8',
  }).trim();

const [alphaPort, betaPort, hubPort] = [await freePort(), await freePort(), await freePort()];
const supervisorToken = randomBytes(24).toString('hex');

/** A project: a git repository with its origin, WORKFLOW.md committed. */
function project(name, port, workspace) {
  const origin = join(root, `${name}.git`);
  const dir = join(root, name);
  git(root, 'init', '--quiet', '--bare', origin);
  git(root, 'clone', '--quiet', origin, dir);
  writeFileSync(
    join(dir, 'WORKFLOW.md'),
    `---
itervox_schema_version: 2
tracker:
  kind: memory
  active_states: ["Todo", "In Progress"]
  terminal_states: ["Done", "Cancelled"]
  working_state: "In Progress"
  completion_state: "In Review"
polling:
  interval_ms: 1000
agent:
  command: "${join(root, 'bin', 'claude')}"
  max_concurrent_agents: 2
  max_turns: 1
  max_retries: 0
  turn_timeout_ms: 120000
  read_timeout_ms: 60000
  stall_timeout_ms: 0
workspace:
  root: "${join(root, `${name}-ws`)}"
${workspace(origin)}
server:
  host: "127.0.0.1"
  port: ${String(port)}
hub:
  port: ${String(hubPort)}
---
Work on {{ issue.identifier }}: {{ issue.title }}.
`,
  );
  writeFileSync(join(dir, 'README.md'), `# ${name}\n`);
  writeFileSync(join(dir, '.gitignore'), '.itervox/\n');
  mkdirSync(join(dir, 'src'));
  writeFileSync(join(dir, 'src', 'index.ts'), 'export {};\n');
  git(dir, 'add', '-A');
  git(dir, 'commit', '--quiet', '-m', 'base');
  git(dir, 'push', '--quiet', 'origin', 'main');
  return dir;
}

const alpha = project('alpha', alphaPort, (origin) => `  worktree: true\n  clone_url: "${origin}"`);
const beta = project('beta', betaPort, () => '');

const logs = [];
const daemons = [];
function start(dir, extraEnv) {
  const env = { ...process.env };
  for (const k of ['ITERVOX_API_TOKEN', 'ITERVOX_SUPERVISOR_TOKEN', 'GH_TOKEN', 'GITHUB_TOKEN'])
    delete env[k];
  // A short drain: on SIGTERM the daemon cancels its stand-in agents after 2 s.
  const proc = spawn(bin, ['--shutdown-grace', '2s', '-workflow', join(dir, 'WORKFLOW.md')], {
    cwd: dir,
    env: {
      ...env,
      HOME: home,
      PATH: `${join(root, 'bin')}:${process.env.PATH ?? ''}`,
      ITERVOX_USER_SETTINGS: 'off',
      // Nothing leaves the machine: every outbound request goes to a closed port.
      HTTPS_PROXY: 'http://127.0.0.1:9',
      HTTP_PROXY: 'http://127.0.0.1:9',
      https_proxy: 'http://127.0.0.1:9',
      http_proxy: 'http://127.0.0.1:9',
      NO_PROXY: '127.0.0.1,localhost,::1',
      no_proxy: '127.0.0.1,localhost,::1',
      ...extraEnv,
    },
    stdio: ['ignore', 'pipe', 'pipe'],
  });
  const log = [];
  proc.stdout.on('data', (c) => log.push(String(c)));
  proc.stderr.on('data', (c) => log.push(String(c)));
  logs.push(log);
  daemons.push(proc);
  return proc;
}

async function until(what, fn, ms = 30_000) {
  for (const end = Date.now() + ms; Date.now() < end; await sleep(250)) {
    const v = await fn();
    if (v) return v;
  }
  throw new Error(`timed out waiting for ${what}`);
}

const folder = (path) => ({ id: pathToFileURL(path).href, name: path.split('/').pop(), path });
const io = (path, machine, extra = {}) => ({
  folders: [folder(path)],
  read: async () => null,
  stored: async () => undefined,
  env: undefined,
  registry: machine,
  ...extra,
});

try {
  const alphaProc = start(alpha, {});
  await until('the hub', () => {
    try {
      return readFileSync(join(registry, 'hub.lock'), 'utf8').includes(`:${String(hubPort)}`);
    } catch {
      return false;
    }
  });
  start(beta, { ITERVOX_SUPERVISOR_TOKEN: supervisorToken });
  say(
    `two daemons started (pids ${String(alphaProc.pid)}, ${String(daemons[1].pid)}), the hub on port ${String(hubPort)}`,
  );

  // 1. Each window finds its daemon in the registry and connects with no setup.
  const machine = new Machine({ dir: registry, reuseMs: 0 });
  const recs = await until('both registry records', async () => {
    const r = await machine.daemons();
    return r.length === 2 ? r : null;
  });
  check(
    recs.every((r) => r.workspaceRoot !== '') && recs.some((r) => r.tokenSource === 'generated'),
    `the registry lists both daemons with their workspace roots: ${recs.map((r) => `${r.pid} ${r.tokenSource}`).join(', ')}`,
  );
  // Each daemon answers its health check as the process its record names.
  for (const r of recs) {
    const h = await daemonClient(r.base, '').get('/api/v1/health');
    const body = h ? parseJSON(h.body) : null;
    check(
      h?.status === 200 &&
        body?.pid === r.pid &&
        body?.startedAt === r.startedAt &&
        r.startedAt !== '' &&
        sameProcess(body, r),
      `${r.projectDir.split('/').pop()}'s health names its record's pid and start time (${String(body?.pid)} ${String(body?.startedAt)}; record ${String(r.pid)} ${r.startedAt})`,
    );
  }
  const fa = await discover(io(alpha, machine));
  check(
    fa.kind === 'found' &&
      fa.via === 'registry' &&
      fa.base === `http://127.0.0.1:${String(alphaPort)}` &&
      fa.tokenFrom === 'token-file' &&
      fa.project?.name === 'alpha',
    `the alpha window finds its daemon in the registry, with the token it generated (${fa.kind} ${fa.tokenFrom ?? ''})`,
  );
  const sum = await daemonClient(fa.base, fa.token).get('/api/v1/summary');
  check(
    sum?.status === 200 && readSummary(parseJSON(sum.body)) !== null,
    `alpha's summary answers ${String(sum?.status)} with that token`,
  );
  const inner = await discover(io(join(alpha, 'src'), machine));
  check(
    inner.kind === 'found' && inner.base === fa.base,
    'a window on a folder inside alpha finds the same daemon',
  );
  const none = await discover(io(root, machine));
  check(none.kind === 'no-daemon', `a folder outside every project finds none (${none.kind})`);

  // 2. The supervised daemon's token cannot be read here.
  const fb = await discover(io(beta, machine));
  check(
    fb.kind === 'found' && fb.tokenFrom === 'none' && fb.unreadable === 'supervisor',
    `the beta window finds its daemon and says its token cannot be read (${fb.tokenFrom}, ${fb.unreadable ?? ''})`,
  );
  const refused = await daemonClient(fb.base, fb.token).get('/api/v1/summary');
  check(
    refused?.status === 401,
    `beta refuses a read without its token (${String(refused?.status)})`,
  );

  // 3. The hub token, made as the extension makes it.
  const lock = await machine.hubLock();
  check(
    lock?.origin === `http://127.0.0.1:${String(hubPort)}`,
    `hub.lock names the hub at ${lock?.origin}`,
  );
  const hh = await daemonClient(`${lock.origin}/hub`, '').get('/api/v1/health');
  const hb = hh ? parseJSON(hh.body) : null;
  check(
    hh?.status === 200 &&
      hb?.hub === true &&
      hb?.pid === lock.pid &&
      hb?.startedAt === lock.startedAt &&
      lock.startedAt !== '' &&
      sameProcess(hb, lock),
    `the hub's health names hub.lock's pid and start time (${String(hb?.pid)} ${String(hb?.startedAt)}; lock ${String(lock.pid)} ${lock.startedAt})`,
  );
  const hubRec = recs.find((r) => r.pid === lock?.pid);
  const which = itervoxBinary(hubRec, '', (p) => existsSync(p));
  check(
    which.from === 'hub-daemon',
    `the token is made with the hub daemon's own binary (${which.bin})`,
  );
  process.env.HOME = home; // the CLI writes the hub's token store under HOME
  const made = await mintHubToken(nodeExec, which.bin, { cwd: home });
  check(
    made.ok === true,
    `itervox token create --hub printed a token (${made.ok ? 'ok' : made.why})`,
  );
  if (!made.ok) throw new Error('no hub token');
  // The hub reads its token store again within a moment of another process's write (as the extension, ask again).
  const who = await until(
    'the hub to take the new token',
    async () => {
      const w = await hubWhoami(hubClient(lock.origin, made.token));
      return w.ok || w.why !== 'refused' ? w : null;
    },
    5_000,
  );
  check(who.ok && who.scope === 'operator', `the hub takes it: whoami ${JSON.stringify(who)}`);
  const hub = new HubWatch({
    lock: () => machine.hubLock(),
    token: async () => made.token,
    ttlMs: 0,
  });
  const st = await until('the hub listing both projects with their summaries', async () => {
    const s = await hub.state();
    return s.kind === 'connected' && s.projects.length === 2 && s.projects.every((p) => p.summary)
      ? s
      : null;
  });
  check(
    st.projects.map((p) => `${p.name} ${p.health} ${String(p.proxied)}`).join(', ') ===
      'alpha ok true, beta ok true',
    `the hub lists both projects: ${st.projects.map((p) => `${p.name} ${p.health} proxied=${String(p.proxied)}`).join(', ')}`,
  );

  // 4. With the hub token, beta's window connects through the hub.
  const viaHub = new Machine({ dir: registry, reuseMs: 0, viaHub: (r) => hub.route(r) });
  const fb2 = await discover(io(beta, viaHub));
  const through =
    fb2.kind === 'found' ? await daemonClient(fb2.base, fb2.token).get('/api/v1/summary') : null;
  check(
    fb2.kind === 'found' &&
      fb2.tokenFrom === 'hub' &&
      fb2.base === `${lock.origin}/hub/p/beta` &&
      through?.status === 200,
    `beta's window connects through the hub (${fb2.base ?? ''}: ${String(through?.status)})`,
  );
  const rows = await readProjects({
    hub: () => hub.state(),
    daemons: () => viaHub.daemons(),
    healthy: (r) => viaHub.healthy(r),
    tokenFor: (r) => readTokenFile(nodeTokenFileIO, r),
    thisWindow: () => (fa.kind === 'found' ? fa.project?.workflow : undefined),
  });
  check(
    rows.rows.length === 2 && rows.rows[0].thisWindow && !rows.rows[1].thisWindow,
    `the Projects view lists ${rows.rows.map((r) => `${r.name} (${projectDescription(r)})`).join(', ')}`,
  );

  // 5. An issue's worktree, opened as a window of its own.
  const client = daemonClient(fa.base, fa.token, undefined, 20_000);
  const { identifier, worktreePath } = await until(
    'an alpha issue with a worktree the agent changed',
    async () => {
      for (let n = 1; n <= 10; n++) {
        const id = `DEMO-${String(n)}`;
        const d = await daemonDiff(client, id, 'worktree');
        if (d.worktreePath && existsSync(join(d.worktreePath, `notes-${id}.md`)))
          return { identifier: id, worktreePath: d.worktreePath };
      }
      return null;
    },
    60_000,
  );
  const fs = {
    realpath: async (p) => {
      try {
        return realpathSync(p);
      } catch {
        return null;
      }
    },
    isDir: async (p) => {
      try {
        return statSync(p).isDirectory();
      } catch {
        return false;
      }
    },
    exists: async (p) => {
      try {
        lstatSync(p);
        return true;
      } catch {
        return false;
      }
    },
  };
  const checked = await checkWorktree(fs, worktreePath, { projectDir: alpha, home });
  check(
    checked.ok === true,
    `the daemon's worktreePath for ${identifier} passes the checks: ${worktreePath}`,
  );
  const memory = new Map();
  const global = { get: (k) => memory.get(k), update: async (k, v) => void memory.set(k, v) };
  await leaveHandoff(
    global,
    {
      target: checked.path,
      base: fa.project.base,
      workflow: fa.project.workflow,
      source: pathToFileURL(alpha).href,
      identifier,
    },
    Date.now(),
  );
  const handed = await takeHandoff(global, checked.path, Date.now());
  const fw = await discover(
    io(checked.path, machine, {
      connection: { base: handed.base, workflow: handed.workflow, source: handed.source },
    }),
  );
  check(
    fw.kind === 'found' &&
      fw.base === fa.base &&
      fw.tokenFrom === 'token-file' &&
      fw.worktree?.folder === checked.path,
    `a window on it finds alpha's daemon through its workspace root, with the generated token (${fw.kind} ${fw.tokenFrom ?? ''})`,
  );
  const wsum =
    fw.kind === 'found' ? await daemonClient(fw.base, fw.token).get('/api/v1/summary') : null;
  check(wsum?.status === 200, `and is connected: the summary answers ${String(wsum?.status)}`);
  // As the extension asks: a diff the daemon did not answer is not "no worktree".
  const worktreeOf = async (x) => {
    const d = await daemonDiff(client, x, 'worktree');
    if (!d.ok) throw new Error(`the daemon did not say (${String(d.status)})`);
    return d.worktreePath;
  };
  const id = await identifyWorktree({
    folder: checked.path,
    root: fw.worktree.root,
    handedOver: handed.identifier,
    worktreePath: worktreeOf,
    identifiers: async () => [],
    realpath: fs.realpath,
  });
  check(
    id?.identifier === identifier,
    `the daemon confirms the window is ${identifier}'s worktree`,
  );
  const blind = await identifyWorktree({
    folder: checked.path,
    root: fw.worktree.root,
    worktreePath: worktreeOf,
    identifiers: async () => [],
    realpath: fs.realpath,
  });
  check(
    blind?.identifier === identifier,
    'and so it does with no handover, from the folder and the daemon',
  );
  const co = await openWorktreeCheckout((d) => gitIn(d), checked.path);
  const review = co.ok ? await worktreeChanges(co.value, identifier, 'main') : co;
  const files = review.ok
    ? review.value.files.map((f) => `${f.path} ${f.status}${f.untracked ? ' new' : ''}`)
    : [];
  check(
    review.ok &&
      files.includes('README.md M') &&
      files.includes(`notes-${identifier}.md A new`) &&
      review.value.worktree === checked.path,
    `its review is read in the worktree: ${files.join(', ')}`,
  );
} catch (err) {
  failed = true;
  say(`FAIL ${String(err)}`);
  for (const log of logs) console.error(log.join('').split('\n').slice(-25).join('\n'));
} finally {
  for (const proc of daemons) proc.kill('SIGTERM');
  await Promise.all(
    daemons.map(
      (proc) =>
        new Promise((r) => {
          if (proc.exitCode !== null) return r();
          const t = setTimeout(() => {
            proc.kill('SIGKILL');
            r();
          }, 15000);
          proc.on('exit', () => {
            clearTimeout(t);
            r();
          });
        }),
    ),
  );
  rmSync(root, { recursive: true, force: true });
}
say(failed ? 'FAILED' : 'all checks passed');
process.exit(failed ? 1 : 0);
