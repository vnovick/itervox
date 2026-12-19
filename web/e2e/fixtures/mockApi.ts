// Route-mocked /api/v1/* handler for Lane-2 Playwright tests.
//
// Contract:
//  - Read-only GETs return scenario data.
//  - Mutations (POST/PUT/PATCH/DELETE) are recorded into `recordedMutations`
//    and return 200 by default, or whatever the override map returns.
//  - Any /api/v1/* request that isn't matched here fails the test loud-fast,
//    so a stray direct fetch surfaces as a missing-mock error rather than a
//    silent component-state mismatch.

import type { Page, Route } from '@playwright/test';
import type { IssueLogEntry, StateSnapshot, TrackerIssue } from '../../src/types/schemas';
import type { Scenario } from './scenarios';

export interface RecordedMutation {
  method: string;
  url: string;
  body: unknown;
}

export interface MockApiHandle {
  recordedMutations: RecordedMutation[];
  /** Replace the active scenario after install — useful for mid-test transitions. */
  setScenario: (scenario: Scenario) => void;
  /** Override one route's response. The first override registered for a URL wins. */
  override: (matcher: RegExp, handler: (route: Route) => Promise<void> | void) => void;
}

const API_PREFIX = /\/api\/v1\//;

function jsonRoute(route: Route, body: unknown, status = 200) {
  return route.fulfill({
    status,
    contentType: 'application/json',
    body: JSON.stringify(body),
  });
}

function plainTextRoute(route: Route, body: string, status = 200) {
  return route.fulfill({ status, contentType: 'text/plain', body });
}

export async function installMockApi(page: Page, scenario: Scenario): Promise<MockApiHandle> {
  const handle: MockApiHandle = {
    recordedMutations: [],
    setScenario: () => {
      // Replaced below once `current` is captured in the closure.
    },
    override: () => {
      // Replaced below.
    },
  };

  let current: Scenario = scenario;
  const overrides: Array<{ matcher: RegExp; handler: (route: Route) => Promise<void> | void }> = [];

  handle.setScenario = (next) => {
    current = next;
  };
  handle.override = (matcher, handler) => {
    overrides.push({ matcher, handler });
  };

  await page.route('**/api/v1/**', async (route) => {
    const request = route.request();
    const url = request.url();
    const method = request.method();

    // Override hooks first.
    for (const { matcher, handler } of overrides) {
      if (matcher.test(url)) {
        await handler(route);
        return;
      }
    }

    // Mutations: record and return 200 unless an override said otherwise.
    if (method !== 'GET' && method !== 'HEAD') {
      let body: unknown = null;
      try {
        body = request.postDataJSON();
      } catch {
        body = request.postData();
      }
      handle.recordedMutations.push({ method, url, body });
      await jsonRoute(route, { ok: true });
      return;
    }

    // GET endpoints — pattern-match by path.
    const path = new URL(url).pathname;

    if (/\/api\/v1\/health$/.test(path)) {
      return plainTextRoute(route, 'ok');
    }
    if (/\/api\/v1\/state$/.test(path)) {
      return jsonRoute(route, current.snapshot satisfies StateSnapshot);
    }
    if (/\/api\/v1\/events$/.test(path)) {
      // SSE — emit one snapshot frame and close. Full SSE behavior in mockSse.ts.
      const frame = `event: snapshot\ndata: ${JSON.stringify(current.snapshot)}\n\n`;
      return route.fulfill({
        status: 200,
        contentType: 'text/event-stream',
        body: frame,
      });
    }
    if (/\/api\/v1\/issues$/.test(path)) {
      return jsonRoute(route, current.issues satisfies TrackerIssue[]);
    }
    {
      const m = path.match(/\/api\/v1\/issues\/([^/]+)$/);
      if (m) {
        const id = decodeURIComponent(m[1]);
        const issue = current.issues.find((i) => i.identifier === id);
        if (!issue) return jsonRoute(route, { error: 'not_found' }, 404);
        return jsonRoute(route, issue);
      }
    }
    {
      const m = path.match(/\/api\/v1\/issues\/([^/]+)\/logs$/);
      if (m) {
        const id = decodeURIComponent(m[1]);
        const logs: IssueLogEntry[] = current.logs[id] ?? [];
        return jsonRoute(route, logs);
      }
    }
    {
      const m = path.match(/\/api\/v1\/issues\/([^/]+)\/sublogs$/);
      if (m) {
        return jsonRoute(route, []);
      }
    }
    {
      const m = path.match(/\/api\/v1\/issues\/([^/]+)\/(log-stream|sublog-stream)$/);
      if (m) {
        // SSE stream stub — emit the matching log entries (or empty for sublog) and close.
        const id = decodeURIComponent(m[1]);
        const kind = m[2];
        const entries: IssueLogEntry[] = kind === 'log-stream' ? (current.logs[id] ?? []) : [];
        // Frames carry `<generation>-<seq>` ids like the daemon's logbuffer
        // (CORE-027). The mock closes the stream after the last frame, so the
        // client reconnects and receives the same frames again; without ids
        // the resume/de-dupe rules cannot recognise the replay and every
        // reconnect appended the lines again (3 → 6 → 9 …).
        const body = entries
          .map((e, i) => `id: e2e-${String(i + 1)}\nevent: log\ndata: ${JSON.stringify(e)}\n\n`)
          .join('');
        return route.fulfill({ status: 200, contentType: 'text/event-stream', body });
      }
    }
    if (/\/api\/v1\/logs\/identifiers$/.test(path)) {
      return jsonRoute(
        route,
        current.issues.map((i) => i.identifier),
      );
    }
    if (/\/api\/v1\/logs$/.test(path)) {
      return jsonRoute(route, []);
    }
    if (/\/api\/v1\/projects(\/filter)?$/.test(path)) {
      return jsonRoute(route, []);
    }
    if (/\/api\/v1\/settings\/models$/.test(path)) {
      return jsonRoute(route, current.snapshot.availableModels ?? {});
    }
    // Skills inventory endpoints — default to "empty inventory + no issues"
    // so any spec that loads /repo (where SkillsCard mounts, #200) doesn't
    // trigger console.error on a 599. Specs that care about skills override
    // these via api.override(...).
    if (/\/api\/v1\/skills\/inventory$/.test(path)) {
      return jsonRoute(route, {
        ScanTime: new Date().toISOString(),
        Skills: [],
        Plugins: [],
        MCPServers: [],
        Hooks: [],
        Instructions: [],
        Issues: [],
      });
    }
    if (/\/api\/v1\/skills\/issues$/.test(path)) {
      return jsonRoute(route, []);
    }
    if (/\/api\/v1\/skills\/analytics$/.test(path)) {
      // Return 200 with an empty-but-valid snapshot. A 503 here would be
      // accurate to the daemon's "no runtime evidence" branch but it shows
      // up in the browser as a `console.error: Failed to load resource (503)`
      // which trips the `expectNoConsoleErrors` guard in unrelated specs.
      return jsonRoute(route, {
        GeneratedAt: new Date().toISOString(),
        SkillStats: [],
        HookStats: [],
        ProfileCosts: [],
        Recommendations: [],
      });
    }
    if (/\/api\/v1\/skills\/analytics\/recommendations$/.test(path)) {
      return jsonRoute(route, []);
    }
    // Repo Analysis (#200): prompt versions and the readiness checks.
    if (/\/api\/v1\/history\/prompt-versions$/.test(path)) {
      return jsonRoute(route, { versions: [], unversionedRuns: 0 });
    }
    if (/\/api\/v1\/history$/.test(path)) {
      return jsonRoute(route, { history: current.snapshot.history ?? [] });
    }
    // Crew mode: what each running run did last (a name, never a target).
    if (/\/api\/v1\/run-activity$/.test(path)) {
      const at = new Date().toISOString();
      return jsonRoute(route, {
        runs: (current.snapshot.running ?? []).map((r) => ({
          identifier: r.identifier,
          runId: r.runId ?? r.identifier,
          lastTool: 'Edit',
          lastToolAt: at,
          updatedAt: at,
          subagents: 0,
        })),
      });
    }
    // The Sessions panel and crew mode's Floor: no sessions started by hand.
    if (/\/api\/v1\/sessions$/.test(path)) {
      return jsonRoute(route, { generatedAt: new Date().toISOString(), sessions: [] });
    }
    // Run and PR outcomes (the Agents page's track record, Repo Analysis):
    // nothing measured yet in the window.
    if (/\/api\/v1\/outcomes$/.test(path)) {
      const span = new URL(url).searchParams.get('window') ?? '7d';
      const none = {
        runs: 0,
        finished: 0,
        succeeded: 0,
        successRate: 0,
        retries: 0,
        retryRate: 0,
        prs: 0,
        prsMerged: 0,
        prsClosed: 0,
        prsReverted: 0,
        prsOpen: 0,
        medianElapsedMs: 0,
        medianTokens: 0,
        totalTokens: 0,
        cacheReadTokens: 0,
      };
      const now = new Date();
      return jsonRoute(route, {
        window: span,
        windowStart: new Date(now.getTime() - 7 * 86_400_000).toISOString(),
        generatedAt: now.toISOString(),
        historyRuns: 0,
        total: { name: 'all', ...none },
        profiles: [],
        playbooks: [],
      });
    }
    // Repo Analysis (#201): no saved eval reports, no hotspots yet.
    if (/\/api\/v1\/repo\/evals$/.test(path)) {
      return jsonRoute(route, { dir: '.itervox/evals', reports: [], cases: [] });
    }
    if (/\/api\/v1\/repo\/hotspots$/.test(path)) {
      return jsonRoute(route, {
        generatedAt: new Date().toISOString(),
        refreshing: false,
        runsConsidered: 0,
        runsWithSignals: 0,
        runsAttributed: 0,
        runsUnattributed: 0,
        files: [],
        directories: [],
      });
    }
    if (/\/api\/v1\/repo\/readiness$/.test(path)) {
      return jsonRoute(route, {
        workflow: 'WORKFLOW.md',
        generatedAt: new Date().toISOString(),
        checks: [
          {
            id: 'schema_version',
            title: 'WORKFLOW.md schema 2 marker',
            status: 'pass',
            detail: 'itervox_schema_version: 2',
          },
        ],
      });
    }

    // Signed checks: no records by default (the issue panel's empty state).
    {
      const m = path.match(/\/api\/v1\/issues\/([^/]+)\/attestations$/);
      if (m) {
        return jsonRoute(route, { identifier: decodeURIComponent(m[1]), runs: [] });
      }
    }

    // Unhandled — fail loud so the spec author sees a missing route stub.
    await route.fulfill({
      status: 599,
      contentType: 'text/plain',
      body: `mockApi: unhandled GET ${path} — add a stub in mockApi.ts`,
    });
  });

  return handle;
}
