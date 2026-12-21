// Project brief guide: Memory → Knowledge with one Linear project, checkout,
// whose approved brief has a stale section and a proposal waiting.

import type { MockApiHandle } from '../../fixtures/mockApi';
import { ago } from '../../guide-videos/fixtures/studio';
import { fixed } from './common';
import { linearScenario } from './trackers';

export const briefScenario = linearScenario;

const LIN = 'https://linear.app/acme';
const cite = (kind: string, id: string, title: string, days: number) => ({
  kind,
  id,
  title,
  url: `${LIN}/${kind}/${id}`,
  updatedAt: ago(days * 24 * 60),
});
const CITES = [
  cite('project', 'checkout', 'Checkout', 46),
  cite('document', 'prd', 'PRD', 1),
  cite('milestone', 'beta', 'Beta', 12),
];

const BRIEF = `# Project brief: Checkout

## Project: Checkout
_Source: [Checkout](${LIN}/project/checkout), updated 2026-11-01_

A one-page checkout: cart, address and payment on one screen.

## Document: PRD
_Source: [PRD](${LIN}/document/prd), updated 2026-11-02_

Goals: a one-page checkout under two seconds; guest checkout stays.

## Milestone: Beta
_Source: [Beta](${LIN}/milestone/beta), updated 2026-11-20_

Ships to 10% of shoppers behind the one_page_checkout flag.`;

const PROPOSAL = BRIEF.replace(
  'Goals: a one-page checkout under two seconds; guest checkout stays.',
  'Goals: a one-page checkout under two seconds; guest checkout stays;\nsaved cards are offered first. Apple Pay is out of scope for the beta.',
).replace('updated 2026-11-02', 'updated 2026-12-16');

export function briefMocks(api: MockApiHandle): void {
  fixed(api, /\/api\/v1\/memory$/, {
    enabled: true,
    tokenBudget: 2000,
    promptShareTokens: 8000,
    schemaUrl: 'https://itervox.dev/schema/memory.schema.json',
    files: [{ scope: 'project', path: '.itervox/memory.json', exists: true, writable: true }],
    entries: [],
  });
  fixed(api, /\/api\/v1\/knowledge$/, {
    enabled: true,
    supported: true,
    projects: [
      {
        slug: 'checkout',
        brief: BRIEF,
        briefPath: '.itervox/knowledge/checkout.md',
        citations: CITES,
        status: {
          slug: 'checkout',
          checkedAt: ago(20),
          staleness: { stale: ['document:prd'], removed: [], new: [] },
        },
        proposal: {
          slug: 'checkout',
          projectName: 'Checkout',
          createdAt: ago(19),
          draftedBy: 'profile:reviewer',
          fingerprint: 'f3a9',
          reason: 'stale',
          brief: PROPOSAL,
          sources: CITES,
        },
      },
    ],
  });
}
