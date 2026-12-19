// Finding the daemons on the machine with the extension's wiring (the
// stand-in `vscode`, fakeVscode.ts): a daemon registry in a temporary home
// with two fake daemons on local ports (one that generated its token and
// wrote it to its logs folder, one the Itervox app started, whose token
// cannot be read) and a fake hub. The window connects with no prompt and
// says where its token came from; the Projects view lists both projects,
// offers to connect to the hub, connects only after the dialog (a fake
// program runner stands in for the itervox CLI), then lists the hub's
// members and opens a project; a window on the second project reaches it
// through the hub. No token is ever logged or shown.

import assert from 'node:assert/strict';
import { spawn, type ChildProcess } from 'node:child_process';
import { mkdirSync, mkdtempSync, realpathSync, rmSync, writeFileSync } from 'node:fs';
import { createServer, type IncomingMessage, type Server, type ServerResponse } from 'node:http';
import type { AddressInfo } from 'node:net';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { pathToFileURL } from 'node:url';
import { after, before, describe, it } from 'node:test';
import type { Exec } from '../hub';
import { FakeUri, fakeVscode, loadExtension, type FakeTreeView } from './fakeVscode';

const sleep = (ms: number) => new Promise((r) => setTimeout(r, ms));
async function until(cond: () => boolean, what: string, ms = 8000): Promise<void> {
  for (const end = Date.now() + ms; !cond(); await sleep(10))
    if (Date.now() > end) assert.fail(`timed out waiting for ${what}`);
}

const APP_TOKEN = 'app-generated-token-0123456789';
const STARTED = '2026-12-18T09:00:00Z';
const WEB_TOKEN = 'web-supervisor-token-0123456789';
const HUB_TOKEN = 'hub-token-made-by-the-cli-0123456789';
const HUB_KEY = 'itervox.crew.hubToken:test-machine';

type Handler = (req: IncomingMessage, res: ServerResponse, path: string) => void;

async function serve(handler: Handler): Promise<{ server: Server; base: string }> {
  const server = createServer((req, res) => {
    const path = new URL(req.url ?? '/', 'http://x').pathname;
    res.setHeader('Content-Type', 'application/json');
    handler(req, res, path);
  });
  await new Promise<void>((r) => server.listen(0, '127.0.0.1', r));
  return { server, base: `http://127.0.0.1:${String((server.address() as AddressInfo).port)}` };
}

/**
 * A daemon's API: health without a token (naming `who`, the process its
 * record names; an older daemon names nothing), the rest with `token`.
 */
function daemon(
  name: string,
  token: string,
  seen: { path: string; auth?: string }[],
  who: Record<string, unknown> = {},
): Handler {
  return (req, res, path) => {
    seen.push({ path, auth: req.headers.authorization });
    if (path === '/api/v1/health') return res.end(JSON.stringify({ status: 'ok', ...who }));
    if (req.headers.authorization !== `Bearer ${token}`) {
      res.statusCode = 401;
      return res.end(JSON.stringify({ error: { code: 'unauthorized', message: 'no token' } }));
    }
    switch (path) {
      case '/api/v1/summary':
        return res.end(
          JSON.stringify({
            projectName: name,
            counts: { running: name === 'app' ? 2 : 1, inputRequired: name === 'app' ? 0 : 1 },
            needsYou: [],
          }),
        );
      case '/api/v1/whoami':
        return res.end(JSON.stringify({ scope: 'operator' }));
      case '/api/v1/state':
        return res.end(
          JSON.stringify({
            running: [],
            retrying: [],
            paused: [],
            inputRequired: [],
            history: [],
            activeStates: ['Todo'],
            terminalStates: ['Done'],
            completionState: 'In Review',
            feedSeq: 1,
          }),
        );
      case '/api/v1/issues':
        return res.end('[]');
      default:
        res.statusCode = 404;
        return res.end(JSON.stringify({ error: { code: 'not_found', message: 'no' } }));
    }
  };
}

describe('projects on this machine', () => {
  let root = '';
  let home = '';
  let reg = '';
  let appDir = '';
  let webDir = '';
  let itervoxBin = '';
  /** The second daemon's binary: another file than the hub daemon's. */
  let otherBin = '';
  /** The hub lists two more members whose name and folder look like links. */
  let linkRows = false;
  let child: ChildProcess;
  const servers: Server[] = [];
  let appBase = '';
  let webBase = '';
  let hubOrigin = '';
  const appSeen: { path: string; auth?: string }[] = [];
  const webSeen: { path: string; auth?: string }[] = [];
  const hubSeen: { path: string; auth?: string }[] = [];
  const runs: { file: string; args: readonly string[]; opts: unknown }[] = [];
  const exec: Exec = async (file, args, opts) => {
    runs.push({ file, args, opts });
    return { code: 0, stdout: `${HUB_TOKEN}\n`, stderr: 'created operator token\n' };
  };
  const secrets = new Map<string, string>();
  const globalState = new Map<string, unknown>();
  let fake: ReturnType<typeof fakeVscode>;
  let fake2: ReturnType<typeof fakeVscode> | undefined;
  const projectsView = () =>
    fake.treeViews.get('itervox.crew.projects') as FakeTreeView<{
      kind: string;
      key?: string;
    }>;
  const rows = async () => {
    const view = projectsView();
    const nodes = await view.provider.getChildren();
    return nodes.map((n) => {
      const item = view.provider.getTreeItem(n) as unknown as {
        label: string;
        description?: string;
        contextValue?: string;
        tooltip?: string;
        command?: { command: string };
      };
      return { node: n, ...item };
    });
  };

  before(async () => {
    delete process.env.ITERVOX_API_TOKEN;
    root = realpathSync(mkdtempSync(join(tmpdir(), 'itervox-crew-projects-')));
    home = join(root, 'home');
    reg = join(home, '.itervox', 'daemons');
    mkdirSync(reg, { recursive: true });
    appDir = join(root, 'app');
    webDir = join(root, 'web');
    for (const d of [appDir, webDir]) {
      mkdirSync(join(d, '.itervox'), { recursive: true });
      writeFileSync(join(d, 'WORKFLOW.md'), '---\nitervox_schema_version: 2\n---\n');
    }
    const logs = join(home, '.itervox', 'logs', 'app');
    mkdirSync(logs, { recursive: true });
    writeFileSync(join(logs, 'api-token'), `${APP_TOKEN}\n`, { mode: 0o600 });
    itervoxBin = join(root, 'bin', 'itervox');
    otherBin = join(root, 'bin', 'itervox-other');
    mkdirSync(join(root, 'bin'));
    writeFileSync(itervoxBin, '#!/bin/sh\nexit 1\n', { mode: 0o755 });
    writeFileSync(otherBin, '#!/bin/sh\nexit 1\n', { mode: 0o755 });
    // The second daemon's process: alive for as long as the test.
    child = spawn(process.execPath, ['-e', 'setTimeout(() => {}, 600000)'], { stdio: 'ignore' });
    const webPid = child.pid ?? 0;

    // The first daemon names its process in its health answer, as itervox does now.
    const a = await serve(
      daemon('app', APP_TOKEN, appSeen, { pid: process.pid, startedAt: STARTED }),
    );
    const w = await serve(daemon('web', WEB_TOKEN, webSeen));
    appBase = a.base;
    webBase = w.base;
    const webApi = daemon('web', WEB_TOKEN, webSeen);
    const h = await serve((req, res, path) => {
      hubSeen.push({ path, auth: req.headers.authorization });
      // The hub names its process, as hub.lock does (itervox's hub does now).
      if (path === '/hub/api/v1/health')
        return res.end(
          JSON.stringify({ status: 'ok', hub: true, pid: process.pid, startedAt: STARTED }),
        );
      if (req.headers.authorization !== `Bearer ${HUB_TOKEN}`) {
        res.statusCode = 401;
        return res.end(JSON.stringify({ error: { code: 'unauthorized', message: 'no' } }));
      }
      if (path === '/hub/api/v1/whoami')
        return res.end(JSON.stringify({ principal: { scope: 'operator' }, hub: true }));
      if (path === '/hub/api/v1/projects')
        return res.end(
          JSON.stringify({
            hub: { version: '0.3.0' },
            projects: [
              {
                name: 'app',
                workflow: join(appDir, 'WORKFLOW.md'),
                projectDir: appDir,
                pid: process.pid,
                url: `${appBase}/`,
                health: 'ok',
                proxied: true,
                summary: { counts: { running: 2, inputRequired: 0 }, needsYou: [] },
              },
              {
                name: 'web',
                workflow: join(webDir, 'WORKFLOW.md'),
                projectDir: webDir,
                pid: webPid,
                url: `${webBase}/`,
                health: 'ok',
                proxied: true,
                summary: { counts: { running: 1, inputRequired: 1 }, needsYou: [] },
              },
              ...(linkRows
                ? [
                    {
                      name: 'far',
                      workflow: '/x/[Open](command:workbench.action.quit)/WORKFLOW.md',
                      projectDir: '/x/[Open](command:workbench.action.quit)',
                      pid: 7,
                      url: 'http://127.0.0.1:9/',
                      health: 'ok',
                      proxied: false,
                    },
                    {
                      name: '[Here](command:workbench.action.quit)',
                      workflow: join(appDir, 'inner', 'WORKFLOW.md'),
                      projectDir: appDir,
                      pid: 8,
                      url: 'http://127.0.0.1:9/',
                      health: 'ok',
                      proxied: false,
                    },
                  ]
                : []),
            ],
          }),
        );
      // The proxy: the hub's token is replaced by the member's own.
      const m = /^\/hub\/p\/web(\/api\/v1\/.*)$/.exec(path);
      if (m) {
        req.headers.authorization = `Bearer ${WEB_TOKEN}`;
        return webApi(req, res, m[1]);
      }
      res.statusCode = 404;
      res.end('{}');
    });
    hubOrigin = h.base;
    servers.push(a.server, w.server, h.server);

    const record = (pid: number, dir: string, url: string, over: Record<string, unknown>) => ({
      schema_version: 1,
      pid,
      workflow: join(dir, 'WORKFLOW.md'),
      project_dir: dir,
      url: `${url}/`,
      version: '0.3.0',
      token_required: true,
      token_file: '',
      logs_dir: logs,
      executable: itervoxBin,
      started_at: STARTED,
      hub_member: true,
      workspace_root: join(home, '.itervox', 'workspaces', `${dir.split('/').pop() ?? ''}-1`),
      ...over,
    });
    writeFileSync(
      join(reg, `${String(process.pid)}.json`),
      JSON.stringify(
        record(process.pid, appDir, appBase, {
          token_source: 'generated',
          token_file: join(logs, 'api-token'),
        }),
      ),
    );
    writeFileSync(
      join(reg, `${String(webPid)}.json`),
      JSON.stringify(
        // An older daemon: it names no pid in its health answer, and its
        // record has no workspace_root (the two came together).
        record(webPid, webDir, webBase, {
          token_source: 'supervisor',
          executable: otherBin,
          workspace_root: undefined,
        }),
      ),
    );
    writeFileSync(
      join(appDir, '.itervox', 'daemon.pid'),
      `${String(process.pid)}\t${appDir}/WORKFLOW.md\tflock\n`,
    );
    writeFileSync(
      join(webDir, '.itervox', 'daemon.pid'),
      `${String(webPid)}\t${webDir}/WORKFLOW.md\tflock\n`,
    );
    writeFileSync(
      join(reg, 'hub.lock'),
      JSON.stringify({
        schema_version: 1,
        pid: process.pid,
        url: `${hubOrigin}/hub/`,
        port: 1,
        started_at: STARTED,
      }),
    );

    fake = fakeVscode({
      folders: [{ uri: pathToFileURL(appDir).href, name: 'app' }],
      files: new Map(),
      secrets,
      globalState,
    });
    loadExtension(fake.api).activate(fake.context as never, {
      watchMs: 50,
      idleMs: 50,
      review: { intervalMs: 600_000, pokeMs: 10 },
      registryDir: reg,
      home,
      exec,
      projectsMs: 100,
      hubTokenKey: HUB_KEY,
    });
  });

  after(async () => {
    for (const d of fake.context.subscriptions) d.dispose();
    for (const d of fake2?.context.subscriptions ?? []) d.dispose();
    child.kill();
    for (const s of servers) await new Promise((r) => s.close(r));
    rmSync(root, { recursive: true, force: true });
  });

  it('connects on its own with the token the daemon wrote, and says so in the tooltip', async () => {
    const item = fake.statusItems[0];
    await until(() => item.text === '$(hubot) 2 working', 'the status bar');
    assert.match(
      String(item.tooltip),
      new RegExp(
        `Itervox: app’s daemon \\(${appDir}\\) at ${appBase}\\. Token: the token the daemon wrote to its logs folder\\.`,
      ),
    );
    assert.ok(
      appSeen.some((r) => r.path === '/api/v1/summary' && r.auth === `Bearer ${APP_TOKEN}`),
    );
    assert.equal(fake.inputPrompts.length, 0, 'nothing was asked');
    assert.equal(secrets.size, 0, 'nothing was stored');
  });

  it('lists the machine’s projects, with a way to connect to the hub', async () => {
    projectsView().setVisible(true);
    await until(
      () => (projectsView().provider.getChildren() as unknown[]).length === 3,
      'the projects',
    );
    const r = await rows();
    assert.deepEqual(
      r.map((x) => [x.label, x.description, x.contextValue]),
      [
        ['Connect to the hub', 'one place for every project', 'hubConnect'],
        ['app', '2 running · this window', 'project thisWindow'],
        ['web', 'needs an access token', 'project'],
      ],
    );
    assert.equal(r[0].command?.command, 'itervox.crew.hub.connect');
    assert.match(String(r[2].tooltip), /Itervox app started it and keeps its token/);
    assert.ok(
      fake.executed.some(
        (c) => c[0] === 'setContext' && c[1] === 'itervox.hub' && c[2] === 'available',
      ),
    );
    assert.ok(webSeen.length > 0, 'the second daemon was asked');
    assert.ok(
      webSeen.every((r2) => r2.path === '/api/v1/health' && r2.auth === undefined),
      'the project whose token cannot be read is only asked for its health, with no token',
    );
  });

  it('makes a hub token only after the dialog, with the hub daemon’s own binary', async () => {
    fake.answers.respond = () => undefined; // the dialog is dismissed
    await fake.commands.get('itervox.crew.hub.connect')?.();
    const dialog = fake.notes.find((n) => n.text === 'Connect Itervox Crew to the hub?');
    assert.ok(dialog);
    assert.equal(dialog.options?.modal, true);
    assert.match(
      dialog.options?.detail ?? '',
      new RegExp(`${itervoxBin} token create --hub --name itervox-vscode --scope operator`),
    );
    assert.deepEqual(dialog.items, ['Create hub token']);
    assert.equal(runs.length, 0, 'nothing runs without a yes');
    assert.equal(secrets.size, 0);

    fake.answers.respond = (n) =>
      n.text === 'Connect Itervox Crew to the hub?' ? 'Create hub token' : undefined;
    await fake.commands.get('itervox.crew.hub.connect')?.();
    assert.deepEqual(runs, [
      {
        file: itervoxBin,
        args: ['token', 'create', '--hub', '--name', 'itervox-vscode', '--scope', 'operator'],
        opts: { timeoutMs: 20_000, cwd: home },
      },
    ]);
    assert.deepEqual([...secrets], [[HUB_KEY, HUB_TOKEN]]);
    assert.ok(
      hubSeen.some((r) => r.path === '/hub/api/v1/whoami' && r.auth === `Bearer ${HUB_TOKEN}`),
    );
    assert.match(fake.messages.at(-1) ?? '', /^Itervox: connected to the hub at /);
    fake.answers.respond = () => undefined;
  });

  it('then lists the hub’s members, how each is, and which one this window is on', async () => {
    await until(
      () =>
        (projectsView().provider.getChildren() as { kind: string }[]).every(
          (n) => n.kind === 'project',
        ),
      'the connect row gone',
    );
    const r = await rows();
    assert.deepEqual(
      r.map((x) => [x.label, x.description]),
      [
        ['app', '2 running · this window'],
        ['web', '1 running · 1 needs you'],
      ],
    );
    assert.match(String(r[1].tooltip), /Listed by the hub\./);
    assert.ok(
      fake.executed.some(
        (c) => c[0] === 'setContext' && c[1] === 'itervox.hub' && c[2] === 'connected',
      ),
    );
  });

  it('opens a project in a new window, or in this one by setting, and not this window’s again', async () => {
    const r = await rows();
    const web = r.find((x) => x.label === 'web');
    await fake.commands.get('itervox.crew.projects.open')?.(web?.node);
    const open = fake.executed.filter((c) => c[0] === 'vscode.openFolder');
    assert.equal(open.length, 1);
    assert.equal((open[0][1] as FakeUri).fsPath, webDir);
    assert.deepEqual(open[0][2], { forceNewWindow: true });
    fake.setSetting('itervox.crew.openProjectIn', 'currentWindow');
    await fake.commands.get('itervox.crew.projects.open')?.(web?.node);
    assert.deepEqual(fake.executed.filter((c) => c[0] === 'vscode.openFolder')[1][2], {
      forceReuseWindow: true,
    });
    const app = r.find((x) => x.label === 'app');
    await fake.commands.get('itervox.crew.projects.open')?.(app?.node);
    assert.equal(fake.executed.filter((c) => c[0] === 'vscode.openFolder').length, 2);
    assert.equal(fake.messages.at(-1), 'Itervox: this window is on app already.');
    await fake.commands.get('itervox.crew.projects.openDashboard')?.(web?.node);
    assert.equal(String(fake.opened.at(-1)), `${webBase}/`);
  });

  it('shows a member’s name and folder as plain text, never as a link', async () => {
    linkRows = true;
    await fake.commands.get('itervox.crew.projects.refresh')?.();
    const r = await rows();
    const far = r.find((x) => x.label === 'far');
    const here = r.find((x) => String(x.label).startsWith('[Here]'));
    assert.ok(far && here);
    await fake.commands.get('itervox.crew.projects.open')?.(far.node);
    assert.equal(
      fake.messages.at(-1),
      'Itervox: /x/[Open] (command:workbench.action.quit) is not a folder on this machine.',
    );
    await fake.commands.get('itervox.crew.projects.open')?.(here.node);
    assert.equal(
      fake.messages.at(-1),
      'Itervox: this window is on [Here] (command:workbench.action.quit) already.',
    );
    assert.ok(fake.messages.every((m) => !m.includes('](')));
    linkRows = false;
  });

  it('connects a window on the project whose token it cannot read through the hub', async () => {
    for (const d of fake.context.subscriptions) d.dispose();
    fake2 = fakeVscode({
      folders: [{ uri: pathToFileURL(webDir).href, name: 'web' }],
      files: new Map(),
      secrets,
      globalState,
    });
    loadExtension(fake2.api).activate(fake2.context as never, {
      watchMs: 50,
      idleMs: 50,
      review: { intervalMs: 600_000, pokeMs: 10 },
      registryDir: reg,
      home,
      exec,
      hubTokenKey: HUB_KEY,
    });
    const item = fake2.statusItems[0];
    await until(() => item.text.startsWith('$(bell-dot)'), 'the status bar');
    assert.equal(item.text, '$(bell-dot) 1 needs you · 1 working');
    assert.match(String(item.tooltip), /Token: the hub token, through the hub\./);
    assert.ok(
      hubSeen.some(
        (r) => r.path === '/hub/p/web/api/v1/summary' && r.auth === `Bearer ${HUB_TOKEN}`,
      ),
    );
    assert.equal(fake2.inputPrompts.length, 0, 'nothing was asked');
  });

  it('never logs, shows or hands over a token', () => {
    const shown = JSON.stringify([
      fake.logged,
      fake.notes,
      fake.executed,
      fake.statusItems.map((i) => [i.text, i.tooltip]),
      fake2?.logged,
      fake2?.notes,
      fake2?.statusItems.map((i) => [i.text, i.tooltip]),
      [...globalState],
    ]);
    for (const t of [APP_TOKEN, WEB_TOKEN, HUB_TOKEN]) assert.ok(!shown.includes(t), t);
  });
});
