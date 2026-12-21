// projects.ts: the Projects view's rows from the hub (and the daemons it
// does not serve) or from the registry, each daemon asked for its summary
// only with a token it may be sent; the row's line and tooltip.

import assert from 'node:assert/strict';
import { createServer, type Server } from 'node:http';
import type { AddressInfo } from 'node:net';
import { after, before, describe, it } from 'node:test';
import type { HubState } from '../hub';
import {
  projectDescription,
  projectTooltip,
  readProjects,
  type ProjectRow,
  type ProjectsDeps,
} from '../projects';
import type { DaemonRecord } from '../registry';

describe('readProjects', () => {
  let server: Server;
  let base = '';
  const auth: (string | undefined)[] = [];
  const TOKEN = 'app-generated-token-123';

  before(async () => {
    server = createServer((req, res) => {
      auth.push(req.headers.authorization);
      res.setHeader('Content-Type', 'application/json');
      if (req.headers.authorization !== `Bearer ${TOKEN}`) {
        res.statusCode = 401;
        res.end(JSON.stringify({ error: { code: 'unauthorized', message: 'no' } }));
        return;
      }
      res.end(
        JSON.stringify({
          projectName: 'app',
          counts: { running: 3, inputRequired: 2 },
          needsYou: [],
        }),
      );
    });
    await new Promise<void>((r) => server.listen(0, '127.0.0.1', r));
    base = `http://127.0.0.1:${String((server.address() as AddressInfo).port)}`;
  });
  after(() => new Promise((r) => server.close(r)));

  const rec = (over: Partial<DaemonRecord>): DaemonRecord => ({
    pid: 1,
    workflow: '/work/app/WORKFLOW.md',
    projectDir: '/work/app',
    base,
    version: '0.3.0',
    tokenRequired: true,
    tokenSource: 'generated',
    tokenFile: '/logs/api-token',
    logsDir: '/logs',
    executable: '',
    hubMember: true,
    workspaceRoot: '',
    startedAt: '2026-12-18T09:00:00Z',
    echoes: false,
    ...over,
  });
  const deps = (
    o: Partial<Omit<ProjectsDeps, 'daemons'>> & { daemons: DaemonRecord[] },
  ): ProjectsDeps => ({
    hub: async () => ({ kind: 'absent' }),
    healthy: async () => true,
    tokenFor: async () => undefined,
    thisWindow: () => undefined,
    ...o,
    daemons: async () => o.daemons,
  });

  it('lists the registry’s daemons with their summaries, read with each one’s own token', async () => {
    const app = rec({});
    const web = rec({
      pid: 2,
      workflow: '/work/web/WORKFLOW.md',
      projectDir: '/work/web',
      tokenSource: 'supervisor',
      tokenFile: '',
    });
    const gone = rec({
      pid: 3,
      workflow: '/work/old/WORKFLOW.md',
      projectDir: '/work/old',
      base: 'http://127.0.0.1:9',
    });
    auth.length = 0;
    const st = await readProjects(
      deps({
        daemons: [web, app, gone],
        healthy: async (r) => r.base === base,
        tokenFor: async (r) => (r.workflow === app.workflow ? TOKEN : undefined),
        thisWindow: () => app.workflow,
      }),
    );
    assert.equal(st.hub, 'absent');
    assert.deepEqual(
      st.rows.map((r) => [r.name, r.health, projectDescription(r)]),
      [
        ['app', 'ok', '3 running · 2 need you · this window'],
        ['old', 'unreachable', 'not answering'],
        ['web', 'unauthorized', 'needs an access token'],
      ],
    );
    assert.match(st.rows[2].problem ?? '', /Itervox app started it/);
    assert.deepEqual(auth, [`Bearer ${TOKEN}`], 'only the daemon whose token it is was asked');
  });

  it('lists the hub’s members, then the daemons the hub does not serve', async () => {
    const lock = {
      pid: 9,
      origin: 'http://127.0.0.1:8089',
      version: '0.3.0',
      workflow: '',
      startedAt: '',
      echoes: false,
    };
    const hub: HubState = {
      kind: 'connected',
      lock,
      scope: 'operator',
      projects: [
        {
          name: 'web',
          workflow: '/work/web/WORKFLOW.md',
          projectDir: '/work/web',
          pid: 2,
          base: 'http://127.0.0.1:8091',
          version: '0.3.0',
          health: 'ok',
          error: '',
          proxied: true,
          summary: { running: 1, waiting: 1, needsYou: [] },
        },
        {
          name: 'api',
          workflow: '/work/api/WORKFLOW.md',
          projectDir: '/work/api',
          pid: 4,
          base: 'http://127.0.0.1:8092',
          version: '0.3.0',
          health: 'unreachable',
          error: 'dial tcp: connection refused',
          proxied: false,
        },
      ],
    };
    const solo = rec({ hubMember: false });
    const st = await readProjects(
      deps({
        hub: async () => hub,
        daemons: [
          solo,
          rec({ pid: 2, workflow: '/work/web/WORKFLOW.md', projectDir: '/work/web' }),
        ],
        tokenFor: async () => TOKEN,
        thisWindow: () => '/work/web/WORKFLOW.md',
      }),
    );
    assert.equal(st.hubOrigin, 'http://127.0.0.1:8089');
    assert.deepEqual(
      st.rows.map((r) => [r.name, r.from, projectDescription(r)]),
      [
        ['api', 'hub', 'not answering'],
        ['app', 'registry', '3 running · 2 need you'],
        ['web', 'hub', '1 running · 1 needs you · this window'],
      ],
    );
    assert.equal(st.rows[0].problem, 'dial tcp: connection refused');
  });

  it('says how a row is in its tooltip', () => {
    const row: ProjectRow = {
      key: '/work/app/WORKFLOW.md',
      name: 'app',
      dir: '/work/app',
      base: 'http://127.0.0.1:8090',
      version: '0.3.0',
      health: 'ok',
      summary: { running: 0, waiting: 0, needsYou: [] },
      thisWindow: false,
      from: 'registry',
    };
    assert.equal(projectDescription(row), '0 running');
    assert.equal(
      projectTooltip(row),
      'app\n/work/app\nhttp://127.0.0.1:8090 · itervox 0.3.0\n0 running\nListed from the daemon registry.',
    );
  });
});
