// The agent-profiles guide: the acme/shop project with a small team of
// profiles (an implementer, a reviewer on another backend, QA, docs and the
// merge bot), a week of outcomes for their track records, the skills
// inventory the prompt editor suggests from, and a reference check that
// underlines a skill the repository does not have. Generic data only.

import type { Route } from '@playwright/test';
import type { MockApiHandle } from '../../fixtures/mockApi';
import type { Scenario } from '../../fixtures/scenarios';
import { ISSUES, studioSnapshot } from '../../guide-videos/fixtures/studio';
import { makeIssue } from '../../../src/test/fixtures/issues';
import { makeProfileDef } from '../../../src/test/fixtures/snapshots';
import type { ProfileDef } from '../../../src/types/schemas';
import { fixed, json, quietIssuePanels, runContext } from './common';
import { INVENTORY } from './repo';

function profile(
  name: string,
  command: string,
  backend: string,
  soul: string,
  instructions: string,
  allowedActions: ProfileDef['allowedActions'],
) {
  return makeProfileDef({
    command,
    backend,
    soul,
    prompt: instructions,
    instructions,
    soulFile: `.itervox/agents/${name}/SOUL.md`,
    instructionsFile: `.itervox/agents/${name}/INSTRUCTIONS.md`,
    allowedActions,
  });
}

export const TEAM = {
  coder: profile(
    'coder',
    'claude --model claude-sonnet-4-6',
    'claude',
    '# coder\n\nYou are the implementer for acme/shop. You make small, tested changes and leave the code easier to read than you found it.',
    'Implement {{ issue.identifier }} in its worktree: the smallest change that solves it, a test that proves it, then open a pull request.\n\n- Use the `verify` skill before you finish.',
    ['comment', 'move_state'],
  ),
  'docs-writer': profile(
    'docs-writer',
    'claude --model claude-sonnet-4-6',
    'claude',
    '# docs-writer\n\nYou keep the docs true to the code.',
    'Update the docs page the issue names, run the docs build, and open a pull request.',
    ['comment'],
  ),
  'merge-bot': profile(
    'merge-bot',
    'claude --model claude-haiku-4-5-20251001',
    'claude',
    '# merge-bot\n\nYou land reviewed pull requests, never anything else.',
    'Merge the approved pull request once its required checks pass.',
    ['comment', 'comment_pr', 'merge_pr', 'move_state'],
  ),
  qa: profile(
    'qa',
    'claude --model claude-haiku-4-5-20251001',
    'claude',
    '# qa\n\nYou check a change against what the issue asked for.',
    'Check the change against the acceptance criteria and comment a pass or fail report.',
    ['comment', 'move_state'],
  ),
  reviewer: profile(
    'reviewer',
    'codex --model gpt-5.3-codex',
    'codex',
    '# reviewer\n\nYou read every diff twice and say plainly what breaks.',
    'Review the pull request against the issue; record a verdict with line comments.',
    ['comment_pr'],
  ),
};

const ISSUE_ID = 'DEMO-17';

const issues = [
  makeIssue({
    identifier: ISSUE_ID,
    title: 'Email receipt after payment',
    state: 'Todo',
    labels: ['payments'],
    url: 'https://example.com/acme/shop/issues/17',
    agentProfile: 'coder',
  }),
  ...ISSUES.filter((i) => i.identifier !== ISSUE_ID),
];

export const profilesScenario: Scenario = {
  snapshot: studioSnapshot({
    availableProfiles: Object.keys(TEAM),
    profileDefs: TEAM,
    reviewerProfile: 'reviewer',
    autoReview: true,
    defaultBackend: 'claude',
    availableModels: {
      claude: [
        { id: 'claude-opus-4-6', label: 'Opus 4.6 - Most powerful' },
        { id: 'claude-sonnet-4-6', label: 'Sonnet 4.6 - Balanced' },
        { id: 'claude-haiku-4-5-20251001', label: 'Haiku 4.5 - Fast, cost-effective' },
      ],
      codex: [
        { id: 'gpt-5.3-codex', label: 'GPT-5.3-Codex - Frontier coding' },
        { id: 'gpt-5.1-codex-mini', label: 'GPT-5.1-Codex Mini - Faster, cheaper' },
      ],
    },
  }),
  issues,
  logs: {},
};

export const PROFILE_ISSUE = ISSUE_ID;

const row = (name: string, o: Record<string, number>) => ({
  name,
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
  ...o,
});

const MIN = 60_000;

const OUTCOMES = {
  window: '7d',
  windowStart: '2026-11-07T10:00:00Z',
  generatedAt: '2026-11-14T10:00:00Z',
  historyRuns: 66,
  total: row('', { runs: 66 }),
  profiles: [
    row('coder', {
      runs: 24,
      finished: 22,
      succeeded: 19,
      successRate: 19 / 22,
      prs: 15,
      prsMerged: 12,
      medianElapsedMs: 17 * MIN,
    }),
    row('reviewer', {
      runs: 18,
      finished: 18,
      succeeded: 17,
      successRate: 17 / 18,
      medianElapsedMs: 5 * MIN,
    }),
    row('merge-bot', {
      runs: 12,
      finished: 12,
      succeeded: 12,
      successRate: 1,
      medianElapsedMs: 2 * MIN,
    }),
    row('qa', { runs: 9, finished: 9, succeeded: 8, successRate: 8 / 9, medianElapsedMs: 6 * MIN }),
    row('docs-writer', {
      runs: 3,
      finished: 3,
      succeeded: 3,
      successRate: 1,
      prs: 2,
      prsMerged: 2,
      medianElapsedMs: 11 * MIN,
    }),
  ],
  playbooks: [],
};

/** The skill name the reference check reports as missing. */
export const MISSING_SKILL = 'deploy-prod';

/**
 * POST /api/v1/skills/check-refs: the daemon's doctor check over the draft
 * prompt. Every `<name>` skill reference resolves except MISSING_SKILL.
 */
function checkRefs(route: Route) {
  let text = '';
  let name = 'coder';
  try {
    const body = route.request().postDataJSON() as { text?: string; profile?: string };
    text = body.text ?? '';
    name = body.profile || name;
  } catch {
    // An empty check.
  }
  const refs = [];
  const at = text.indexOf(`\`${MISSING_SKILL}\` skill`);
  if (at >= 0) {
    refs.push({
      kind: 'skill',
      name: MISSING_SKILL,
      from: at + 1,
      to: at + 1 + MISSING_SKILL.length,
      status: 'missing',
      severity: 'warn',
      issueId: 'MISSING_SKILL_REF',
      message: `Profile "${name}" (claude) references skill "${MISSING_SKILL}", but no skill with that name was found in .claude/skills (project or user) or an installed Claude plugin.`,
    });
  }
  return route.fulfill(json({ backend: 'claude', sshHosts: [], refs }));
}

/** The routes the Agents page, the profile editor and the issue detail read. */
export function profilesMocks(api: MockApiHandle): void {
  quietIssuePanels(api);
  api.override(/\/api\/v1\/skills\/check-refs$/, checkRefs);
  fixed(api, /\/api\/v1\/skills\/profile-backends$/, {
    default: 'claude',
    profiles: Object.fromEntries(Object.entries(TEAM).map(([name, def]) => [name, def.backend])),
  });
  fixed(api, /\/api\/v1\/skills\/inventory$/, INVENTORY);
  fixed(api, /\/api\/v1\/outcomes/, OUTCOMES);
  fixed(api, /\/api\/v1\/task-templates$/, { localTasks: false, templates: [] });
  fixed(
    api,
    new RegExp(`/api/v1/issues/${ISSUE_ID}/context$`),
    runContext({
      identifier: ISSUE_ID,
      run: null,
    }),
  );
}
