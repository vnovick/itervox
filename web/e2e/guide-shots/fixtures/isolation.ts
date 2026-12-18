// Process isolation guide: a coder run inside bubblewrap with
// `egress: allowlist`. The registry is reached through the run's proxy; an
// upload to a host that is not on the allowlist is refused, and so is the
// agent's own `git push` (push: daemon). The log lines are the daemon's own
// wording (worker isolation line, egress refusal, guardrail refusal).

import { readFileSync } from 'node:fs';
import { dirname, resolve } from 'node:path';
import { fileURLToPath } from 'node:url';
import { expect, type Page } from '@playwright/test';
import type { MockApiHandle } from '../../fixtures/mockApi';
import type { Scenario } from '../../fixtures/scenarios';
import { installTourData } from '../../fixtures/tourData';
import type { IssueLogEntry } from '../../../src/types/schemas';
import { makeIssue, makeRunningIssue } from '../../../src/test/fixtures/issues';
import { makeRunningRow, makeSnapshot } from '../../../src/test/fixtures/snapshots';
import { fixed, quietIssuePanels, runContext } from './common';

export const ISSUE = 'DEMO-1';
const SESSION = 'run-DEMO-1';
const WS = '/srv/itervox/workspaces/acme-shop';

const log = (
  time: string,
  event: IssueLogEntry['event'],
  message: string,
  over: Partial<IssueLogEntry> = {},
): IssueLogEntry => ({
  level: event === 'warn' ? 'WARN' : 'INFO',
  event,
  message,
  time,
  sessionId: SESSION,
  ...over,
});

const LOGS: IssueLogEntry[] = [
  log('10:00:02', 'info', 'worker: → In Progress'),
  log('10:00:02', 'info', 'worker: starting (backend=claude)'),
  log(
    '10:00:02',
    'info',
    `worker: isolation: process via bubblewrap; write: ${WS}/worktrees/DEMO-1, ${WS}/.bare/worktrees/DEMO-1, ${WS}/.bare/objects, ${WS}/.bare/refs, /tmp; denied: ${WS}; network: egress allowlist via proxy (api.anthropic.com, console.anthropic.com, registry.npmjs.org, registry.yarnpkg.com, pypi.org, files.pythonhosted.org, proxy.golang.org, sum.golang.org, crates.io, index.crates.io, static.crates.io, rubygems.org, docs.example.com)`,
  ),
  log('10:00:05', 'text', 'Running the tests, then uploading the coverage report.'),
  log('10:00:06', 'action', 'Bash — npm ci', { tool: 'Bash' }),
  log('10:00:21', 'action', 'Bash — npm test -- --coverage', { tool: 'Bash' }),
  log(
    '10:00:34',
    'action',
    'Bash — curl -sS -T coverage/coverage.json https://uploads.example.com/coverage',
    {
      tool: 'Bash',
    },
  ),
  log(
    '10:00:34',
    'warn',
    'worker: egress refused: uploads.example.com:443 (not_allowed); add it to agent.egress_allow to allow it',
  ),
  log(
    '10:00:37',
    'text',
    'The upload was refused (403 from the proxy): uploads.example.com is not on the allowlist. Keeping the report in the workspace.',
  ),
  log('10:00:39', 'action', 'Bash — git push origin HEAD', { tool: 'Bash' }),
  log('10:00:39', 'warn', 'guardrails: refused patch_out: git push origin HEAD'),
  log(
    '10:00:42',
    'text',
    'Pushing is refused as well: this profile emits patches and Itervox pushes after its checks. Committing the change and finishing.',
  ),
];

const issues = [
  makeRunningIssue({
    identifier: ISSUE,
    title: 'Upload the coverage report after the tests',
    agentProfile: 'coder',
    agentBackend: 'claude',
    branchName: 'itervox/demo-1',
    labels: ['ci'],
  }),
  makeIssue({ identifier: 'DEMO-2', title: 'Document the export API', state: 'Todo' }),
];

export const scenario: Scenario = {
  snapshot: makeSnapshot({
    capabilities: ['run_context'],
    maxConcurrentAgents: 3,
    running: [
      makeRunningRow({
        identifier: ISSUE,
        backend: 'claude',
        profile: 'coder',
        isolation: 'bubblewrap',
        lastEvent: 'tool_use:Bash',
        sessionId: SESSION,
      }),
    ],
  }),
  issues,
  logs: { [ISSUE]: LOGS },
};

export function mocks(api: MockApiHandle): void {
  quietIssuePanels(api);
  fixed(
    api,
    /\/api\/v1\/issues\/[^/]+\/context$/,
    runContext({
      identifier: ISSUE,
      run: {
        runId: SESSION,
        profile: 'coder',
        currentStep: 'Committing the change; Itervox pushes after its checks.',
        guardrailBlocks: 1,
      },
      changedFiles: [
        { path: 'scripts/coverage.sh', status: 'A', additions: 12, deletions: 0 },
        { path: 'package.json', status: 'M', additions: 1, deletions: 1 },
      ],
    }),
  );
}

// Settings → All settings, filtered to the project-wide defaults these
// guides talk about (agent.isolation, agent.egress*, agent.permission_mode),
// each set in the project layer (.itervox/settings.jsonc). Shared with the
// agent-permissions guide's spec.
const SCHEMA: unknown = JSON.parse(
  readFileSync(
    resolve(
      dirname(fileURLToPath(import.meta.url)),
      '../../../../site/public/schema/settings.schema.json',
    ),
    'utf8',
  ),
);

function layer(name: string, path: string, values: Record<string, unknown>) {
  return {
    name,
    path,
    writable: true,
    exists: true,
    raw: '{}',
    version: 'v1',
    values,
    unknown: [],
  };
}

/** Settings page mocks with `values` set in the project layer. */
export function settingsMocks(values: Record<string, unknown>) {
  return (api: MockApiHandle): void => {
    // The first override registered for a URL wins: these go before the tour's.
    fixed(api, /\/api\/v1\/settings\/schema$/, SCHEMA);
    fixed(api, /\/api\/v1\/settings\/layers$/, {
      schemaUrl: 'https://itervox.dev/schema/settings.schema.json',
      layers: [
        layer('user', '~/.itervox/settings.jsonc', {}),
        layer('project', '.itervox/settings.jsonc', values),
        layer('local', '.itervox/settings.local.jsonc', {}),
      ],
      effective: Object.entries(values).map(([key, value]) => ({ key, value, layer: 'project' })),
    });
    installTourData(api);
  };
}

export const allSettings = (p: Page) =>
  p.locator('section[aria-labelledby="section-all-settings"]');

/** Type `text` into the All settings filter and wait for `label`. */
export async function filterSettings(p: Page, text: string, label: string): Promise<void> {
  await p.addStyleTag({ content: '.sticky{position:static!important}' });
  await allSettings(p)
    .getByRole('searchbox', { name: 'Filter settings' })
    .or(allSettings(p).getByLabel('Filter settings'))
    .first()
    .fill(text);
  await expect(allSettings(p).getByText(label, { exact: true }).first()).toBeVisible();
}
