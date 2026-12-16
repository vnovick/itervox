import type { Plan } from '../../../../types/schemas';

/** A draft plan as the daemon serves it (the contract's sample, trimmed). */
export const draftPlanJson = {
  version: 1,
  identifier: 'ITV-412',
  status: 'draft',
  revision: 2,
  createdAt: '2026-12-09T08:00:00Z',
  updatedAt: '2026-12-09T08:20:00Z',
  draftedBy: 'profile:planner',
  baseCommit: '0123456789abcdef0123456789abcdef01234567',
  grounded: true,
  summary: 'Find a comment by its key on retry instead of posting it again.',
  steps: [
    {
      id: 's1',
      title: 'Add a by-key lookup to the Jira client',
      detail: 'GET comment properties.',
      files: ['internal/tracker/jira/issue.go'],
      size: 'S',
    },
    {
      id: 's2',
      title: 'Outbox: look the key up before a retry',
      files: ['cmd/itervox/outbox_flusher.go', 'internal/tracker/jira/writes.go'],
      size: 'M',
      shared: true,
    },
    { id: 's3', title: 'Test a retry after a lost response', files: ['jira/*_test.go'] },
  ],
  flow: {
    nodes: [
      { id: 'n1', label: 'Agent run', status: 'unchanged' },
      { id: 'n2', label: 'Outbox', status: 'changed' },
      { id: 'n3', label: 'Find comment by key', status: 'new' },
      { id: 'n4', label: 'Jira Cloud API', status: 'external' },
    ],
    edges: [
      { from: 'n1', to: 'n2' },
      { from: 'n2', to: 'n3', label: 'on retry', new: true },
      { from: 'n3', to: 'n4', label: 'reads keys' },
    ],
  },
  questions: [
    {
      id: 'q1',
      text: 'If Jira refuses comment properties, what should happen?',
      options: ['Fail the comment', 'Post without a key'],
      recommended: 0,
    },
  ],
  assumptions: ['The account can edit its own comments.'],
  risks: ['Paging may miss a key.'],
  checks: ['go test -race ./internal/tracker/jira/...'],
  tokens: { input: 41000, output: 3200 },
};

export function makePlan(over: Partial<Plan> = {}): Plan {
  return {
    identifier: 'ITV-1',
    status: 'draft',
    steps: [],
    children: [],
    questions: [],
    assumptions: [],
    risks: [],
    checks: [],
    ...over,
  };
}
