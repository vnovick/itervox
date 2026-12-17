// The tracker guides (local-issues, github-issues, linear-setup): the
// acme/shop board as each tracker shows it, with that tracker's identifiers
// (ITX-n issue files, #n GitHub issues, ENG-n Linear issues), plus the
// Settings page's tracker cards for GitHub and Linear.

import type { MockApiHandle } from '../../fixtures/mockApi';
import type { Scenario } from '../../fixtures/scenarios';
import type { TrackerIssue } from '../../../src/types/schemas';
import { makeIssue, makeRunningIssue } from '../../../src/test/fixtures/issues';
import { makeRunningRow } from '../../../src/test/fixtures/snapshots';
import { ago, studioSnapshot } from '../../guide-videos/fixtures/studio';
import { installIssueData } from '../../guide-videos/fixtures/issue';
import { fixed } from './common';

interface Row {
  id: string;
  title: string;
  state: string;
  labels?: string[];
  priority?: number;
  running?: 'claude' | 'codex';
  url?: string;
  extra?: Partial<TrackerIssue>;
}

function issue(r: Row): TrackerIssue {
  const base = {
    identifier: r.id,
    title: r.title,
    state: r.state,
    labels: r.labels ?? [],
    url: r.url ?? '',
    ...(r.priority ? { priority: r.priority } : {}),
    ...r.extra,
  };
  return r.running
    ? makeRunningIssue({
        ...base,
        agentProfile: 'coder',
        agentBackend: r.running,
        lastMessage: 'Running the tests.',
      })
    : makeIssue(base);
}

function running(rows: Row[]) {
  return rows
    .filter((r) => r.running)
    .map((r, i) =>
      makeRunningRow({
        identifier: r.id,
        state: r.state,
        backend: r.running,
        sessionId: `sess-${String(i + 1)}`,
        lastEvent: 'tool_use:Edit',
        lastEventAt: ago(0.2),
        startedAt: ago(6 + i * 5),
        elapsedMs: (6 + i * 5) * 60_000,
        turnCount: 4 + i,
        tokens: 31_000 + i * 12_000,
      }),
    );
}

// --- Local issue files (ITX-n) ----------------------------------------------

export const LOCAL_ISSUE = 'ITX-4';

const LOCAL: Row[] = [
  { id: 'ITX-1', title: 'Write the quick start in the README', state: 'Backlog', labels: ['docs'] },
  { id: 'ITX-7', title: 'Colour the diff output', state: 'Backlog', labels: ['cli'] },
  {
    id: LOCAL_ISSUE,
    title: 'Add a --json flag to the report command',
    state: 'Todo',
    labels: ['cli'],
    priority: 2,
    extra: {
      description:
        'Print the report as JSON when `--json` is passed. Keep the table output as the default.',
      comments: [
        { author: 'dev', body: 'The schema is in docs/report.md.', createdAt: ago(40) },
        {
          author: 'Itervox',
          body: 'Opened a pull request: https://example.com/acme/shop/pull/18',
          createdAt: ago(12),
        },
      ],
    },
  },
  { id: 'ITX-5', title: 'Paginate the export command', state: 'In Progress', running: 'claude' },
  { id: 'ITX-6', title: 'Show the version in the footer', state: 'In Progress', running: 'codex' },
  { id: 'ITX-3', title: 'Read the config from XDG paths', state: 'In Review', labels: ['config'] },
  { id: 'ITX-2', title: 'Add a --quiet flag', state: 'Done', labels: ['cli'] },
];

export const localScenario: Scenario = {
  snapshot: studioSnapshot({
    projectName: 'acme/shop',
    trackerKind: 'local',
    activeProjectFilter: [],
    running: running(LOCAL),
    history: [],
  }),
  issues: LOCAL.map(issue),
  logs: {},
};

/** The issue detail's side panels; local tasks are on (New task). */
export function localMocks(api: MockApiHandle): void {
  // Before installIssueData: the first matching override answers.
  fixed(api, /\/api\/v1\/task-templates$/, { localTasks: true, templates: [] });
  installIssueData(api, {});
}

// --- GitHub Issues (#n) -------------------------------------------------------

const GH = 'https://github.com/acme/shop/issues';
const GITHUB: Row[] = [
  { id: '#48', title: 'Add a size guide to product pages', state: 'Backlog', labels: ['catalog'] },
  {
    id: '#44',
    title: 'Translate the cart page to Spanish',
    state: 'todo',
    labels: ['i18n'],
    priority: 3,
  },
  {
    id: '#45',
    title: 'Send a receipt email after payment',
    state: 'todo',
    labels: ['payments'],
    priority: 2,
    extra: {
      blockedBy: ['#41'],
      blockedByDetails: [{ identifier: '#41', state: 'in-progress', url: `${GH}/41` }],
    },
  },
  {
    id: '#41',
    title: 'Store the payment ID on the order',
    state: 'in-progress',
    running: 'claude',
    labels: ['payments'],
  },
  { id: '#39', title: 'Paginate the orders list', state: 'in-progress', running: 'codex' },
  { id: '#36', title: 'Fix rounding in the tax total', state: 'in-review', labels: ['checkout'] },
].map((r) => ({ ...r, url: `${GH}/${r.id.slice(1)}` }));

export const githubScenario: Scenario = {
  snapshot: studioSnapshot({
    projectName: 'acme/shop',
    trackerKind: 'github',
    activeProjectFilter: [],
    backlogStates: ['Backlog'],
    activeStates: ['todo', 'in-progress'],
    terminalStates: ['done', 'cancelled'],
    completionState: 'in-review',
    filterConditions: [
      'assignee',
      'labels_any',
      'labels_all',
      'labels_none',
      'states',
      'milestone',
    ],
    trackerScope: 'label: agent',
    running: running(GITHUB),
    history: [],
  }),
  issues: GITHUB.map(issue),
  logs: {},
};

// --- Linear (ENG-n) -----------------------------------------------------------

const LIN = 'https://linear.app/acme/issue';
const LINEAR: Row[] = [
  {
    id: 'ENG-58',
    title: 'Add a size guide to product pages',
    state: 'Backlog',
    labels: ['catalog'],
  },
  { id: 'ENG-52', title: 'Translate the cart page to Spanish', state: 'Todo', labels: ['agent'] },
  {
    id: 'ENG-55',
    title: 'Send a receipt email after payment',
    state: 'Todo',
    labels: ['agent'],
    priority: 2,
  },
  {
    id: 'ENG-49',
    title: 'Store the payment ID on the order',
    state: 'In Progress',
    running: 'claude',
    labels: ['agent'],
  },
  { id: 'ENG-47', title: 'Paginate the orders list', state: 'In Progress', running: 'codex' },
  { id: 'ENG-42', title: 'Fix rounding in the tax total', state: 'In Review', labels: ['agent'] },
].map((r) => ({ ...r, url: `${LIN}/${r.id}` }));

export const linearScenario: Scenario = {
  snapshot: studioSnapshot({
    projectName: 'acme/shop',
    trackerKind: 'linear',
    activeProjectFilter: ['checkout'],
    filterConditions: [
      'projects',
      'teams',
      'assignee',
      'labels_any',
      'labels_all',
      'labels_none',
      'priority',
      'states',
      'cycle',
      'milestone',
    ],
    trackerScope: 'checkout · label: agent  OR  me',
    running: running(LINEAR),
    history: [],
  }),
  issues: LINEAR.map(issue),
  logs: {},
};

// --- Settings: the tracker cards ----------------------------------------------

/** The tracker filter's choices and its preview, for Settings → Tracker Scope. */
export function scopeMocks(kind: 'github' | 'linear') {
  return (api: MockApiHandle): void => {
    installIssueData(api, {});
    const conditions =
      kind === 'linear'
        ? linearScenario.snapshot.filterConditions
        : githubScenario.snapshot.filterConditions;
    const filter =
      kind === 'linear'
        ? [{ projects: ['checkout'], labels_any: ['agent'] }, { assignee: 'me' }]
        : [{ labels_any: ['agent'], labels_none: ['needs-human'] }];
    fixed(api, /\/api\/v1\/tracker\/scope$/, { scope: { filter, filterMode: true, conditions } });
    fixed(api, /\/api\/v1\/tracker\/labels$/, {
      labels: ['agent', 'catalog', 'checkout', 'i18n', 'needs-human', 'payments'],
    });
    fixed(api, /\/api\/v1\/tracker\/users$/, { users: [{ id: 'u1', name: 'Dev' }] });
    fixed(api, /\/api\/v1\/tracker\/teams$/, {
      teams: [{ id: 't1', key: 'ENG', name: 'Engineering' }],
    });
    fixed(api, /\/api\/v1\/projects$/, {
      projects: [
        { id: 'p1', name: 'Checkout', slug: 'checkout' },
        { id: 'p2', name: 'Catalog', slug: 'catalog' },
      ],
    });
    api.override(/\/api\/v1\/tracker\/filter\/preview$/, (route) =>
      route.fulfill({
        status: 200,
        contentType: 'application/json',
        body: JSON.stringify(
          kind === 'linear'
            ? { count: 5, identifiers: ['ENG-52', 'ENG-55', 'ENG-49', 'ENG-47', 'ENG-42'] }
            : { count: 4, identifiers: ['#44', '#45', '#41', '#36'] },
        ),
      }),
    );
  };
}
