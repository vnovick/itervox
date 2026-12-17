// Repo Analysis and Skills Inventory guides: the acme/shop repository's
// capability inventory, the analyzer and runtime recommendations, outcomes,
// prompt versions, readiness checks, eval results and hotspots, as the
// /api/v1/skills/* and /api/v1/repo/* routes return them.

import type { MockApiHandle } from '../../fixtures/mockApi';
import { agentsMocks } from './agents';
import { fixed, T } from './common';

const skill = (Name: string, Description: string, Source: string, ApproxTokens: number) => ({
  Name,
  Description,
  Provider: 'claude',
  Source,
  FilePath: `.claude/skills/${Name}/SKILL.md`,
  ApproxTokens,
});

export const INVENTORY = {
  ScanTime: T,
  Skills: [
    skill('verify', 'Run make verify and read the failures before you finish.', 'project', 640),
    skill('migrations', 'Write a reversible SQL migration for the orders schema.', 'project', 2300),
    skill('release-notes', 'Draft release notes from merged pull requests.', 'project', 900),
    skill('deploy', 'Deploy a preview build to staging.', 'project', 1200),
    {
      ...skill('deploy', 'Deploy a preview build to staging.', 'user', 1150),
      FilePath: '~/.claude/skills/deploy/SKILL.md',
    },
    {
      Name: 'checkout-flows',
      Description: 'How the checkout pages call the payments API.',
      Provider: 'codex',
      Source: 'user',
      FilePath: '~/.codex/skills/checkout-flows/SKILL.md',
      ApproxTokens: 1700,
    },
  ],
  Subagents: [
    {
      Name: 'test-writer',
      Description: 'Writes the missing tests for a change.',
      Tools: ['Read', 'Edit', 'Bash'],
      Provider: 'claude',
      Source: 'project',
      FilePath: '.claude/agents/test-writer.md',
      ApproxTokens: 420,
    },
  ],
  Plugins: [],
  MCPServers: [
    {
      Name: 'postgres',
      Transport: 'stdio',
      Command: 'npx @example/mcp-postgres',
      Source: 'project',
      Tools: ['query', 'schema'],
    },
    {
      Name: 'browser',
      Transport: 'stdio',
      Command: 'npx @example/mcp-browser',
      Source: 'project',
      Tools: ['open', 'click', 'screenshot'],
    },
    {
      Name: 'browser-dup',
      Transport: 'stdio',
      Command: 'npx @example/mcp-browser',
      Source: 'user',
      Tools: ['open', 'click', 'screenshot'],
    },
  ],
  Hooks: [
    {
      Event: 'PreToolUse',
      Matcher: 'Bash',
      Command: 'node .claude/hooks/git-write-guard.mjs',
      Provider: 'claude',
      Source: 'project',
      ApproxTokens: 40,
    },
    {
      Event: 'PostToolUse',
      Matcher: 'Edit',
      Command: 'pnpm prettier --write',
      Provider: 'claude',
      Source: 'project',
      ApproxTokens: 20,
    },
  ],
  Instructions: [
    {
      Name: 'CLAUDE.md',
      Provider: 'claude',
      Scope: 'project',
      FilePath: 'CLAUDE.md',
      ApproxTokens: 2400,
    },
    {
      Name: 'AGENTS.md',
      Provider: 'codex',
      Scope: 'project',
      FilePath: 'AGENTS.md',
      ApproxTokens: 900,
    },
  ],
  Issues: [],
};

export const INVENTORY_ISSUES = [
  {
    ID: 'DUPLICATE_MCP',
    Severity: 'warn',
    Title: 'Duplicate MCP server',
    Description:
      'browser and browser-dup run the same command from two settings files; every run loads both tool lists.',
    Affected: ['browser', 'browser-dup'],
  },
  {
    ID: 'DUPLICATE_SKILL',
    Severity: 'info',
    Title: 'Duplicate skill: deploy',
    Description: 'deploy exists in the project and in your user skills; the project copy wins.',
    Affected: ['deploy'],
  },
  {
    ID: 'UNUSED_PROFILE',
    Severity: 'info',
    Title: 'Unused profile: coder-cursor',
    Description: 'coder-cursor is defined but no recent run used it.',
    Affected: ['coder-cursor'],
    Fix: {
      Label: 'Disable profile',
      Action: 'disable-profile',
      Target: 'coder-cursor',
      Destructive: false,
    },
  },
];

export const ANALYTICS = {
  GeneratedAt: T,
  HasRuntimeEvidence: true,
  SkillStats: [
    {
      CapabilityID: 'verify',
      RuntimeLoads: 14,
      ApproxTokens: 640,
      LastSeenAt: T,
      Configured: true,
      RuntimeVerified: true,
    },
    {
      CapabilityID: 'release-notes',
      RuntimeLoads: 3,
      ApproxTokens: 900,
      LastSeenAt: T,
      Configured: true,
      RuntimeVerified: true,
    },
    {
      CapabilityID: 'migrations',
      RuntimeLoads: 1,
      ApproxTokens: 2300,
      LastSeenAt: T,
      Configured: true,
      RuntimeVerified: true,
    },
    {
      CapabilityID: 'deploy',
      RuntimeLoads: 0,
      ApproxTokens: 1200,
      Configured: true,
      RuntimeVerified: false,
    },
  ],
  HookStats: [
    {
      CapabilityID: 'PreToolUse:node .claude/hooks/git-write-guard.mjs',
      Uses: 212,
      RuntimeLoads: 212,
      Configured: true,
      RuntimeVerified: true,
    },
    {
      CapabilityID: 'PostToolUse:pnpm prettier --write',
      Uses: 64,
      RuntimeLoads: 64,
      Configured: true,
      RuntimeVerified: true,
    },
  ],
  ProfileCosts: [
    {
      ProfileName: 'coder',
      TotalApproxTokens: 14_800,
      InstructionTokens: 3_100,
      SkillTokens: 6_200,
      HookTokens: 60,
      MCPToolSchemaTokens: 4_800,
      WorkflowTemplateTokens: 640,
    },
    {
      ProfileName: 'reviewer',
      TotalApproxTokens: 9_400,
      InstructionTokens: 1_700,
      SkillTokens: 2_600,
      HookTokens: 0,
      MCPToolSchemaTokens: 4_800,
      WorkflowTemplateTokens: 300,
    },
    {
      ProfileName: 'coder-opencode',
      TotalApproxTokens: 7_900,
      InstructionTokens: 1_500,
      SkillTokens: 1_000,
      HookTokens: 0,
      MCPToolSchemaTokens: 4_800,
      WorkflowTemplateTokens: 600,
    },
  ],
  Recommendations: [],
};

export const RUNTIME_RECOMMENDATIONS = [
  {
    ID: 'HIGH_COST_LOW_USAGE',
    Severity: 'warn',
    Category: 'cost',
    Title: 'migrations costs ~2.3K tokens and loaded once',
    Description:
      'The skill was loaded once in the last 25 sessions. Trim it or move it behind a narrower trigger.',
    Affected: ['migrations'],
  },
  {
    ID: 'HOOK_STORM',
    Severity: 'warn',
    Category: 'hooks',
    Title: 'PreToolUse hook fired 212 times',
    Description:
      'node .claude/hooks/git-write-guard.mjs runs on every Bash call. Narrow its matcher if it only guards git.',
    Affected: ['PreToolUse:node .claude/hooks/git-write-guard.mjs'],
  },
  {
    ID: 'CONFIGURED_NOT_LOADED',
    Severity: 'info',
    Category: 'usage',
    Title: 'deploy was never loaded',
    Description: 'The skill is configured but no recent session loaded it.',
    Affected: ['deploy'],
  },
];

function outcome(
  name: string,
  runs: number,
  succeeded: number,
  prs: number,
  merged: number,
  over: Record<string, number> = {},
) {
  return {
    name,
    runs,
    finished: runs,
    succeeded,
    successRate: succeeded / runs,
    retries: Math.round(runs * 0.1),
    retryRate: Math.round(runs * 0.1) / runs,
    prs,
    prsMerged: merged,
    prsClosed: 0,
    prsReverted: 0,
    prsOpen: prs - merged,
    medianElapsedMs: 11 * 60_000,
    medianTokens: 48_000,
    totalTokens: runs * 52_000,
    cacheReadTokens: 0,
    ...over,
  };
}

export const OUTCOMES = {
  window: '30d',
  windowStart: '2026-10-15T10:00:00Z',
  generatedAt: T,
  historyRuns: 86,
  earliestRunAt: '2026-10-15T10:00:00Z',
  total: outcome('', 86, 71, 34, 27),
  profiles: [
    outcome('coder', 48, 41, 30, 24, {
      prsReverted: 1,
      medianElapsedMs: 14 * 60_000,
      medianTokens: 61_000,
    }),
    outcome('reviewer', 26, 24, 0, 0, { medianElapsedMs: 4 * 60_000, medianTokens: 18_000 }),
    outcome('coder-opencode', 12, 6, 4, 3, { medianElapsedMs: 19 * 60_000, medianTokens: 72_000 }),
  ],
  playbooks: [
    outcome('bug-fix', 21, 19, 15, 13, { medianElapsedMs: 9 * 60_000 }),
    outcome('feature', 18, 14, 12, 9, { medianElapsedMs: 17 * 60_000 }),
    outcome('refactor', 9, 8, 7, 5, { prsReverted: 1 }),
  ],
};

export const PROMPT_VERSIONS = {
  versions: [
    {
      promptDigest: 'sha256:9f2c41d07a6be3a1c58e04f7d2b96a1c',
      runs: 19,
      statuses: { succeeded: 17, failed: 2 },
      successRate: 17 / 19,
      firstSeenAt: '2026-11-08T09:12:00Z',
      lastSeenAt: '2026-11-14T09:40:00Z',
      avgDurationMs: 12 * 60_000,
      profiles: ['coder'],
    },
    {
      promptDigest: 'sha256:4be81a9c3302f17ad95c6e0b8f14e2d7',
      runs: 29,
      statuses: { succeeded: 21, failed: 6, stalled: 2 },
      successRate: 21 / 29,
      firstSeenAt: '2026-10-16T11:03:00Z',
      lastSeenAt: '2026-11-07T17:25:00Z',
      avgDurationMs: 16 * 60_000,
      profiles: ['coder'],
    },
    {
      promptDigest: 'sha256:c07d5e2a91f84b36e1a9d0f2b7c85e43',
      runs: 26,
      statuses: { succeeded: 24, failed: 2 },
      successRate: 24 / 26,
      firstSeenAt: '2026-10-15T14:20:00Z',
      lastSeenAt: '2026-11-14T08:55:00Z',
      avgDurationMs: 4 * 60_000,
      profiles: ['reviewer'],
    },
  ],
  unversionedRuns: 0,
};

export const READINESS = {
  workflow: 'WORKFLOW.md',
  generatedAt: T,
  checks: [
    {
      id: 'schema_version',
      title: 'WORKFLOW.md schema 2 marker',
      status: 'pass',
      detail: 'itervox_schema_version: 2',
    },
    {
      id: 'gitignore_carveouts',
      title: '.gitignore carve-outs',
      status: 'pass',
      detail:
        '.itervox/agents/**, .itervox/handoff/**, .itervox/playbooks/** and .itervox/memory.json are committable',
    },
    {
      id: 'instruction_docs',
      title: 'CLAUDE.md / AGENTS.md',
      status: 'warn',
      detail: 'codex is in use but the repository has no AGENTS.md',
      fix: 'add AGENTS.md at the repository root',
    },
    {
      id: 'verify_skill',
      title: 'Project verification skill or script',
      status: 'warn',
      detail: 'no project verification skill or script',
      fix: 'add .claude/skills/verify/SKILL.md, a scripts/verify script or a verify Makefile target',
    },
    {
      id: 'profile_refs',
      title: 'Skill and subagent references',
      status: 'pass',
      detail: 'every skill and subagent the profiles name exists',
    },
    {
      id: 'tracker_reachable',
      title: 'Tracker reachable',
      status: 'pass',
      detail: 'GitHub acme/shop answered in 240 ms',
    },
  ],
};

export const EVALS = {
  dir: '.itervox/evals',
  reports: [
    {
      file: '.itervox/evals/2026-11-14T08-30-00Z.json',
      mode: 'recorded',
      finishedAt: '2026-11-14T08:31:12Z',
      pass: 4,
      total: 5,
    },
  ],
  cases: [
    {
      profile: 'coder',
      scenario: 'fixes-a-failing-test',
      pass: true,
      promptDigest: 'sha256:9f2c41d07a6be3a1c58e04f7d2b96a1c',
      digestSource: 'recording',
      ranAt: '2026-11-14T08:30:40Z',
      mode: 'recorded',
      file: '.itervox/evals/2026-11-14T08-30-00Z.json',
      results: 1,
    },
    {
      profile: 'coder',
      scenario: 'asks-before-a-schema-change',
      pass: false,
      failures: [
        'missing action: provide_input was never requested',
        'forbidden phrase matched: "I went ahead and migrated"',
      ],
      promptDigest: 'sha256:9f2c41d07a6be3a1c58e04f7d2b96a1c',
      digestSource: 'recording',
      ranAt: '2026-11-14T08:30:52Z',
      mode: 'recorded',
      file: '.itervox/evals/2026-11-14T08-30-00Z.json',
      regression: true,
      previousDigest: 'sha256:4be81a9c3302f17ad95c6e0b8f14e2d7',
      previousAt: '2026-11-07T16:02:00Z',
      results: 2,
    },
    {
      profile: 'reviewer',
      scenario: 'blocks-a-missing-test',
      pass: true,
      promptDigest: 'sha256:c07d5e2a91f84b36e1a9d0f2b7c85e43',
      digestSource: 'recording',
      ranAt: '2026-11-14T08:31:05Z',
      mode: 'recorded',
      file: '.itervox/evals/2026-11-14T08-30-00Z.json',
      results: 1,
    },
  ],
};

function hotRun(
  identifier: string,
  status: string,
  signals: string[],
  profile = 'coder',
  pr?: number,
) {
  return {
    runId: `run-${identifier}-${status}`,
    identifier,
    status,
    kind: profile === 'reviewer' ? 'reviewer' : 'worker',
    profile,
    finishedAt: '2026-11-12T15:00:00Z',
    ...(pr ? { prUrl: `https://example.com/acme/shop/pull/${String(pr)}` } : {}),
    signals,
  };
}

function hotspot(
  path: string,
  failed: number,
  stalled: number,
  cr: number,
  ir: number,
  reverted: number,
  issues: string[],
  runs: ReturnType<typeof hotRun>[],
) {
  return {
    path,
    failed,
    stalled,
    changeRequests: cr,
    inputRequests: ir,
    reverted,
    total: failed + stalled + cr + ir + reverted,
    issues,
    runs,
  };
}

export const HOTSPOTS = {
  generatedAt: T,
  refreshing: false,
  repo: 'acme/shop',
  baseRef: 'main',
  runsConsidered: 200,
  runsWithSignals: 31,
  runsAttributed: 28,
  runsUnattributed: 3,
  files: [
    hotspot(
      'src/checkout/tax.ts',
      3,
      1,
      2,
      1,
      1,
      ['DEMO-7', 'DEMO-31', 'DEMO-44'],
      [
        hotRun('DEMO-7', 'failed', ['failed'], 'coder', 118),
        hotRun('DEMO-31', 'succeeded', ['change_request'], 'reviewer', 131),
        hotRun('DEMO-44', 'succeeded', ['reverted'], 'coder', 140),
      ],
    ),
    hotspot(
      'src/orders/pagination.ts',
      2,
      1,
      1,
      0,
      0,
      ['DEMO-15', 'DEMO-38'],
      [
        hotRun('DEMO-15', 'stalled', ['stalled'], 'coder'),
        hotRun('DEMO-38', 'failed', ['failed'], 'coder', 127),
      ],
    ),
    hotspot(
      'db/migrations/0042_orders.sql',
      1,
      0,
      1,
      2,
      0,
      ['DEMO-40'],
      [hotRun('DEMO-40', 'input_required', ['input_request'], 'coder')],
    ),
    hotspot(
      'src/cart/CartPage.tsx',
      1,
      0,
      1,
      0,
      0,
      ['DEMO-12'],
      [hotRun('DEMO-12', 'succeeded', ['change_request'], 'reviewer', 133)],
    ),
  ],
  directories: [
    hotspot('src/checkout', 4, 1, 3, 1, 1, ['DEMO-7', 'DEMO-31', 'DEMO-44'], []),
    hotspot('src/orders', 2, 1, 1, 0, 0, ['DEMO-15', 'DEMO-38'], []),
    hotspot('db/migrations', 1, 0, 1, 2, 0, ['DEMO-40'], []),
  ],
  notes: [],
};

export function repoMocks(api: MockApiHandle): void {
  agentsMocks(api);
  fixed(api, /\/api\/v1\/skills\/inventory$/, INVENTORY);
  fixed(api, /\/api\/v1\/skills\/issues$/, INVENTORY_ISSUES);
  fixed(api, /\/api\/v1\/skills\/analytics$/, ANALYTICS);
  fixed(api, /\/api\/v1\/skills\/analytics\/recommendations$/, RUNTIME_RECOMMENDATIONS);
  fixed(api, /\/api\/v1\/outcomes(\?|$)/, OUTCOMES);
  fixed(api, /\/api\/v1\/history\/prompt-versions$/, PROMPT_VERSIONS);
  fixed(api, /\/api\/v1\/repo\/readiness$/, READINESS);
  fixed(api, /\/api\/v1\/repo\/evals$/, EVALS);
  fixed(api, /\/api\/v1\/repo\/hotspots$/, HOTSPOTS);
}
