#!/usr/bin/env node
// The extension's answers against the real daemon. Starts the itervox
// binary (ITERVOX_BIN, else <repo>/itervox from `make build`) in a
// temporary project: the memory tracker's demo issues, and a stand-in
// `claude` that asks a question (odd-numbered issues) or runs
// `terraform apply`, which the guardrails hold for a person's approval
// (even-numbered ones). Then, with the extension's own code (out/), it
// checks that:
//
//   - the summary's Needs you lane shows a question and an approval
//   - GET /api/v1/whoami tells a viewer token from an operator token
//   - a viewer token's answer is refused (insufficient_scope) and changes nothing
//   - an operator's reply, approval and rejection are taken and leave the lane
//   - the guardrail shim ran the approved command (a stub `terraform`) and
//     not the rejected one
//   - the answered issues, finished, are ready for review (the readiness
//     rule over the daemon's own issue list and state), and the review the
//     editor sends is refused with a viewer token and taken with an
//     operator token
//
// No real agent CLI, tracker or model is used. The daemon runs with HOME
// set to the temporary folder (its registry record and logs stay there),
// without the hub, and its outbound HTTP(S) goes to a closed local port.
// Needs `pnpm build` first.
//
// Usage: node scripts/check-daemon.mjs

import { spawn } from 'node:child_process';
import { randomBytes } from 'node:crypto';
import {
  chmodSync,
  existsSync,
  mkdirSync,
  mkdtempSync,
  readFileSync,
  rmSync,
  writeFileSync,
} from 'node:fs';
import { createRequire } from 'node:module';
import { createServer } from 'node:net';
import { tmpdir } from 'node:os';
import { dirname, join, resolve } from 'node:path';
import { fileURLToPath } from 'node:url';

const ext = resolve(dirname(fileURLToPath(import.meta.url)), '..');
const repo = resolve(ext, '../..');
const require = createRequire(import.meta.url);
const bin = process.env.ITERVOX_BIN ?? join(repo, 'itervox');

let failed = false;
const say = (line) => console.log(`daemon check: ${line}`);
const check = (cond, line) => {
  say(`${cond ? 'ok  ' : 'FAIL'} ${line}`);
  if (!cond) failed = true;
};
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));

if (!existsSync(bin)) {
  console.error(
    `daemon check: no itervox binary at ${bin}: run \`make build\` in the repository, or set ITERVOX_BIN`,
  );
  process.exit(1);
}
for (const file of [
  'out/watcher.js',
  'out/answer.js',
  'out/client.js',
  'out/reviewWatcher.js',
  'out/review.js',
]) {
  if (!existsSync(join(ext, file))) {
    console.error(`daemon check: ${file} is missing; run \`pnpm build\` first`);
    process.exit(1);
  }
}
const { SummaryWatcher } = require('../out/watcher.js');
const { answer } = require('../out/answer.js');
const { daemonClient, parseJSON } = require('../out/client.js');
const { requestKey } = require('../out/needsYou.js');
const { ReviewWatcher } = require('../out/reviewWatcher.js');
const { reviewRequest, sendReview } = require('../out/review.js');

/** The stand-in `claude`: stream-json lines, as itervox reads them. */
const FAKE_CLAUDE = `#!/usr/bin/env node
const fs = require('node:fs');
const path = require('node:path');
const { spawnSync } = require('node:child_process');
const args = process.argv.slice(2);
if (args.includes('--version')) { console.log('2.1.0 (Claude Code)'); process.exit(0); }
let prompt = '';
try { prompt = fs.readFileSync(0, 'utf8'); } catch {}
const id = (prompt.match(/DEMO-\\d+/) || ['DEMO-0'])[0];
const at = args.indexOf('--resume');
const resumed = at >= 0 ? args[at + 1] : '';
const sid = resumed || 'fake-' + id + '-' + process.pid;
const out = (o) => process.stdout.write(JSON.stringify(o) + '\\n');
const turn = (text) => {
  out({ type: 'system', subtype: 'init', session_id: sid });
  out({ type: 'assistant', session_id: sid,
        message: { content: [{ type: 'text', text }], usage: { input_tokens: 10, output_tokens: 5 } } });
  out({ type: 'result', subtype: 'success', session_id: sid, is_error: false, result: text });
};
if (resumed) { turn('Done.'); process.exit(0); }
if (Number(id.split('-')[1]) % 2 === 1) {
  turn('Which format should ' + id + ' keep, JSON or YAML?\\n\\n<!-- itervox:needs-input -->');
  process.exit(0);
}
const r = spawnSync('terraform', ['apply', '-auto-approve'], { encoding: 'utf8' });
const said = (String(r.stdout || '') + String(r.stderr || '')).trim().split('\\n').join(' | ');
fs.appendFileSync(path.join(__dirname, '..', 'marks.log'), id + ' exit=' + r.status + ' ' + said + '\\n');
turn('Applied for ' + id + '.');
`;

/** The "real" terraform the shim runs once approved: a stub, whatever is installed. */
const STUB_TERRAFORM = `#!/bin/sh
echo "stub terraform ran: $*"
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

const root = mkdtempSync(join(tmpdir(), 'itervox-crew-check-'));
mkdirSync(join(root, 'bin'));
writeFileSync(join(root, 'bin', 'claude'), FAKE_CLAUDE);
chmodSync(join(root, 'bin', 'claude'), 0o755);
writeFileSync(join(root, 'bin', 'terraform'), STUB_TERRAFORM);
chmodSync(join(root, 'bin', 'terraform'), 0o755);
const port = await freePort();
const base = `http://127.0.0.1:${String(port)}`;
const admin = randomBytes(24).toString('hex');
writeFileSync(
  join(root, 'WORKFLOW.md'),
  `---
itervox_schema_version: 2
tracker:
  kind: memory
  active_states: ["Todo", "In Progress"]
  terminal_states: ["Done", "Cancelled"]
  working_state: "In Progress"
  completion_state: "Done"
polling:
  interval_ms: 1000
agent:
  command: "${join(root, 'bin', 'claude')}"
  max_concurrent_agents: 4
  max_turns: 2
  max_retries: 0
  turn_timeout_ms: 120000
  read_timeout_ms: 60000
  stall_timeout_ms: 0
workspace:
  root: "${join(root, 'workspaces')}"
server:
  host: "127.0.0.1"
  port: ${String(port)}
---
Work on {{ issue.identifier }}: {{ issue.title }}.
`,
);

const daemonLog = [];
mkdirSync(join(root, 'home'));
// A short drain: on SIGTERM the daemon cancels its stand-in agents (their
// process groups) after 2 s instead of 30, so none outlives the check.
const proc = spawn(
  bin,
  ['--no-hub', '--shutdown-grace', '2s', '-workflow', join(root, 'WORKFLOW.md')],
  {
    cwd: root,
    env: {
      ...process.env,
      HOME: join(root, 'home'),
      PATH: `${join(root, 'bin')}:${process.env.PATH ?? ''}`,
      ITERVOX_API_TOKEN: admin,
      ITERVOX_USER_SETTINGS: 'off',
      HTTPS_PROXY: 'http://127.0.0.1:9',
      HTTP_PROXY: 'http://127.0.0.1:9',
      https_proxy: 'http://127.0.0.1:9',
      http_proxy: 'http://127.0.0.1:9',
      NO_PROXY: '127.0.0.1,localhost,::1',
      no_proxy: '127.0.0.1,localhost,::1',
    },
    stdio: ['ignore', 'pipe', 'pipe'],
  },
);
proc.stdout.on('data', (c) => daemonLog.push(String(c)));
proc.stderr.on('data', (c) => daemonLog.push(String(c)));

const adminClient = daemonClient(base, admin);
try {
  for (let i = 0; ; i++) {
    const h = await adminClient.get('/api/v1/health');
    if (h?.status === 200) break;
    if (i > 100 || proc.exitCode !== null) throw new Error('the daemon did not start');
    await sleep(100);
  }
  say(`itervox started at ${base}`);

  // A viewer and an operator token, as `itervox token create` makes them.
  const token = async (name, scope) => {
    const res = await adminClient.post('/api/v1/tokens', { name, scope });
    const secret = parseJSON(res?.body ?? '')?.secret;
    if (res?.status !== 201 || typeof secret !== 'string')
      throw new Error(`creating the ${scope} token: ${String(res?.status)} ${res?.body ?? ''}`);
    return secret;
  };
  const viewer = await token('vscode-viewer', 'viewer');
  const operator = await token('vscode-operator', 'operator');

  // The extension's watcher, once per token.
  const found = (t) => ({
    kind: 'found',
    folder: { id: `file://${root}`, name: 'check' },
    base,
    token: t,
    tokenFrom: 'stored',
  });
  const watch = (t) =>
    new SummaryWatcher({ discover: async () => found(t), onChange: () => undefined });
  const asOperator = watch(operator);
  const asViewer = watch(viewer);

  // The lane fills as the stand-in agents ask.
  let question;
  let approval;
  let toReject;
  for (let i = 0; i < 180 && !(question && approval && toReject); i++) {
    await asOperator.poll();
    const lane = asOperator.state.summary?.needsYou ?? [];
    question ??= lane.find((r) => r.kind === 'question');
    const approvals = lane.filter((r) => r.kind === 'approval');
    approval ??= approvals[0];
    toReject ??= approvals.find((r) => r.identifier !== approval?.identifier);
    if (!(question && approval && toReject)) await sleep(500);
  }
  check(
    question !== undefined,
    `a question in the summary: ${question?.identifier} "${question?.summary}"`,
  );
  check(
    approval !== undefined,
    `an approval in the summary: ${approval?.identifier} "${approval?.summary}"`,
  );
  check(toReject !== undefined, `a second approval to reject: ${toReject?.identifier}`);
  if (!question || !approval || !toReject) throw new Error('the lane never had all three');

  await asViewer.poll();
  check(
    asOperator.state.scope === 'operator' && asViewer.state.scope === 'viewer',
    `whoami: the operator token is "${asOperator.state.scope}", the viewer token "${asViewer.state.scope}"`,
  );

  const lane = async () => {
    const res = await daemonClient(base, operator).get('/api/v1/state');
    return (parseJSON(res?.body ?? '')?.needsYou ?? []).map((r) => r.identifier);
  };
  const viewerTry = await answer(daemonClient(base, viewer), question, {
    kind: 'reply',
    text: 'JSON',
  });
  check(
    viewerTry.ok === false && viewerTry.why === 'scope',
    `a viewer token's reply is refused: ${JSON.stringify(viewerTry)}`,
  );
  check(
    (await lane()).includes(question.identifier),
    `${question.identifier} still waits after it`,
  );

  const reply = await answer(daemonClient(base, operator), question, {
    kind: 'reply',
    text: 'Keep JSON.',
  });
  check(
    reply.ok === true,
    `the operator's reply to ${question.identifier} is taken: ${JSON.stringify(reply)}`,
  );
  const approve = await answer(daemonClient(base, operator), approval, { kind: 'approve' });
  check(
    approve.ok === true,
    `the operator's approval of ${approval.identifier} is taken: ${JSON.stringify(approve)}`,
  );
  const reject = await answer(daemonClient(base, operator), toReject, { kind: 'reject' });
  check(
    reject.ok === true,
    `the operator's rejection of ${toReject.identifier} is taken: ${JSON.stringify(reject)}`,
  );

  // All three leave the lane (the question resumes; the approvals are decided).
  const answered = [requestKey(question), requestKey(approval), requestKey(toReject)];
  let left = answered.length;
  for (let i = 0; i < 40 && left > 0; i++) {
    await asOperator.poll();
    const rows = asOperator.state.summary?.needsYou ?? [];
    left = rows.filter((r) => answered.includes(requestKey(r))).length;
    if (left > 0) await sleep(250);
  }
  check(left === 0, `the three requests left the Needs you lane (${String(left)} left)`);

  // What the stand-in agents saw: the shim ran the approved command once,
  // and refused the rejected one.
  const mark = async (id) => {
    for (let i = 0; i < 40; i++) {
      const marks = existsSync(join(root, 'marks.log'))
        ? readFileSync(join(root, 'marks.log'), 'utf8')
        : '';
      const line = marks.split('\n').find((l) => l.startsWith(`${id} `));
      if (line) return line;
      await sleep(250);
    }
    return '';
  };
  const ran = await mark(approval.identifier);
  check(
    ran.includes('exit=0') && ran.includes('stub terraform ran: apply -auto-approve'),
    `the approved command ran once: "${ran}"`,
  );
  const refused = await mark(toReject.identifier);
  check(
    refused !== '' && !refused.includes('exit=0') && !refused.includes('stub terraform ran'),
    `the rejected command did not run: "${refused}"`,
  );

  // Answering what was already answered sends nothing.
  const again = await answer(daemonClient(base, operator), question, {
    kind: 'reply',
    text: 'again',
  });
  check(
    again.ok === false && (again.why === 'gone' || again.why === 'changed'),
    `answering ${question.identifier} again sends nothing: ${JSON.stringify(again)}`,
  );

  // Review in the editor, against the same daemon: the issues whose agents
  // finished are in the completion state (Done), so ready for review; the
  // review the editor sends is refused with a viewer token and taken with
  // an operator token.
  const reviewWatch = new ReviewWatcher({
    discover: async () => found(operator),
    onChange: () => undefined,
  });
  const answeredIds = [question.identifier, approval.identifier, toReject.identifier];
  let ready = [];
  for (let i = 0; i < 60; i++) {
    await reviewWatch.poll(true);
    ready = reviewWatch.state.ready;
    if (answeredIds.every((id) => ready.some((r) => r.identifier === id))) break;
    await sleep(500);
  }
  check(
    answeredIds.every((id) => ready.some((r) => r.identifier === id)) &&
      ready.every(
        (r) =>
          r.why === 'completion-state' &&
          r.state === 'Done' &&
          /^itervox\/demo-\d+$/.test(r.branch),
      ),
    `ready for review (in Done, no agent on them): ${ready.map((r) => `${r.identifier} ${r.branch}`).join(', ')}`,
  );
  const target = approval.identifier;
  const req = reviewRequest(
    [
      {
        id: 'c1',
        path: 'export.ts',
        side: 'RIGHT',
        line: 3,
        body: 'Why upper case?',
        quote: '+LINE 3',
        head: '',
      },
    ],
    'Otherwise fine.',
    { moveToActive: true, alsoPostOnPR: false },
  );
  const asViewerReview = await sendReview(daemonClient(base, viewer), target, req);
  check(
    asViewerReview.ok === false && asViewerReview.why === 'scope',
    `a viewer token's review is refused: ${JSON.stringify(asViewerReview)}`,
  );
  const asOperatorReview = await sendReview(daemonClient(base, operator), target, req);
  check(
    asOperatorReview.ok === true && asOperatorReview.delivery === 'queued',
    `the operator's review of ${target} is taken (202): ${JSON.stringify(asOperatorReview)}`,
  );
} catch (err) {
  failed = true;
  say(`FAIL ${String(err)}`);
  console.error(daemonLog.join('').split('\n').slice(-40).join('\n'));
} finally {
  proc.kill('SIGTERM');
  await new Promise((r) => {
    const t = setTimeout(() => {
      proc.kill('SIGKILL');
      r();
    }, 15000);
    proc.on('exit', () => {
      clearTimeout(t);
      r();
    });
  });
  rmSync(root, { recursive: true, force: true });
}
say(failed ? 'FAILED' : 'all checks passed');
process.exit(failed ? 1 : 0);
