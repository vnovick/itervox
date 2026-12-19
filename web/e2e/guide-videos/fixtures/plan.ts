// The plan routes for the guide videos (plan-and-review.spec.ts):
// GET/POST/DELETE /issues/{id}/plan, POST …/plan/approve and …/plan/split,
// answered from a per-issue store the video changes while it records (a
// draft lands, the plan is approved or split). Plus the plans themselves:
// generic acme/shop data, DEMO-n issues.

import type { Route } from '@playwright/test';
import type { MockApiHandle } from '../../fixtures/mockApi';
import { ago, json } from './studio';

/** A plan as the daemon serves it (internal/issueplan.Plan). */
export type PlanBody = Record<string, unknown> & { identifier: string; status: string };

export interface PlanHooks {
  /** POST …/plan: the plan to answer with (status drafting). */
  onDraft?: (id: string, note: string) => PlanBody;
  /** POST …/plan/approve: the approved plan and the state the issue moved to. */
  onApprove?: (id: string, answers: Record<string, string>) => { plan: PlanBody; movedTo?: string };
  /** POST …/plan/split: the split plan. */
  onSplit?: (id: string, answers: Record<string, string>) => PlanBody;
}

/** The issue's plan, per identifier; null = no plan (404 no_plan). */
export class PlanStore {
  private plans = new Map<string, PlanBody | null>();
  constructor(initial: Record<string, PlanBody | null> = {}) {
    for (const [k, v] of Object.entries(initial)) this.plans.set(k, v);
  }
  get(id: string): PlanBody | null {
    return this.plans.get(id) ?? null;
  }
  set(id: string, plan: PlanBody | null): void {
    this.plans.set(id, plan);
  }
}

function idOf(route: Route): string {
  const path = new URL(route.request().url()).pathname;
  return decodeURIComponent(path.split('/issues/')[1]?.split('/')[0] ?? '');
}

function body(route: Route): Record<string, unknown> {
  try {
    return (route.request().postDataJSON() as Record<string, unknown> | null) ?? {};
  } catch {
    return {};
  }
}

export function installPlans(api: MockApiHandle, store: PlanStore, hooks: PlanHooks = {}): void {
  const noPlan = (route: Route) =>
    route.fulfill({
      status: 404,
      contentType: 'application/json',
      body: JSON.stringify({ error: { code: 'no_plan', message: 'the issue has no plan' } }),
    });
  api.override(/\/api\/v1\/issues\/[^/]+\/plan\/approve$/, (route) => {
    const id = idOf(route);
    const answers = (body(route).answers ?? {}) as Record<string, string>;
    const res = hooks.onApprove?.(id, answers) ?? {
      plan: { ...store.get(id)!, status: 'approved', answers, approvedAt: ago(0) },
    };
    store.set(id, res.plan);
    return route.fulfill(json({ plan: res.plan, queuedAt: ago(0), movedTo: res.movedTo }));
  });
  api.override(/\/api\/v1\/issues\/[^/]+\/plan\/split$/, (route) => {
    const id = idOf(route);
    const answers = (body(route).answers ?? {}) as Record<string, string>;
    const plan = hooks.onSplit?.(id, answers) ?? store.get(id)!;
    store.set(id, plan);
    return route.fulfill(json({ plan }));
  });
  api.override(/\/api\/v1\/issues\/[^/]+\/plan(\?|$)/, (route) => {
    const id = idOf(route);
    const method = route.request().method();
    if (method === 'GET') {
      const plan = store.get(id);
      return plan ? route.fulfill(json(plan)) : noPlan(route);
    }
    if (method === 'DELETE') {
      store.set(id, null);
      return route.fulfill({ status: 204 });
    }
    const note = String(body(route).note ?? '');
    const plan = hooks.onDraft?.(id, note) ?? { identifier: id, status: 'drafting' };
    store.set(id, plan);
    return route.fulfill({ ...json(plan), status: 202 });
  });
}

const BASE = {
  version: 1,
  draftedBy: 'profile:planner',
  baseCommit: '4f1c2a9e7b3d5f60a8c1e2d3b4a5968778695a4b',
  grounded: true,
};

// --- DEMO-17: email a receipt after payment (draft, approve) ---------------

export const RECEIPT_ID = 'DEMO-17';

export function receiptDrafting(note: string): PlanBody {
  return {
    ...BASE,
    identifier: RECEIPT_ID,
    status: 'drafting',
    revision: 1,
    createdAt: ago(0),
    updatedAt: ago(0),
    ...(note ? { note } : {}),
  };
}

export function receiptPlan(note: string): PlanBody {
  return {
    ...receiptDrafting(note),
    status: 'draft',
    updatedAt: ago(0),
    summary:
      'Send one receipt email when a payment succeeds, from the payment webhook, and keep its ID on the order so a retried webhook does not send it twice.',
    steps: [
      {
        id: 's1',
        title: 'Render the receipt email',
        detail: 'Line items, tax and total, in the same layout as the order page.',
        files: ['src/email/receipt.tsx'],
        size: 'S',
      },
      {
        id: 's2',
        title: 'Send it when a payment succeeds',
        detail: 'The payment webhook calls sendReceipt once the order is marked paid.',
        files: ['src/payments/webhook.ts', 'src/email/send.ts'],
        size: 'M',
        shared: true,
        dependsOn: ['s1'],
      },
      {
        id: 's3',
        title: 'Keep the receipt ID on the order',
        files: ['src/orders/model.ts', 'db/migrations/*.sql'],
        size: 'S',
      },
      {
        id: 's4',
        title: 'Test a retried webhook sends one receipt',
        files: ['src/payments/webhook.test.ts'],
        size: 'S',
        dependsOn: ['s2', 's3'],
      },
    ],
    flow: {
      nodes: [
        { id: 'n1', label: 'Payment provider', status: 'external' },
        { id: 'n2', label: 'Payment webhook', status: 'changed' },
        { id: 'n3', label: 'Order store', status: 'changed' },
        { id: 'n4', label: 'Send receipt', status: 'new' },
        { id: 'n5', label: 'Email service', status: 'external' },
      ],
      edges: [
        { from: 'n1', to: 'n2', label: 'payment succeeded' },
        { from: 'n2', to: 'n3', label: 'mark paid' },
        { from: 'n2', to: 'n4', label: 'once per order', new: true },
        { from: 'n4', to: 'n5', label: 'send', new: true },
      ],
    },
    questions: [
      {
        id: 'q1',
        text: 'Send a receipt for an order with a zero total?',
        options: ['No, skip it', 'Yes, always'],
        recommended: 0,
      },
      {
        id: 'q2',
        text: 'Which address gets the receipt?',
        options: ['The account email', 'The email given at checkout'],
        recommended: 0,
      },
    ],
    assumptions: ['The email service is already configured for order emails.'],
    risks: ['A webhook retried before the order is saved could send two receipts.'],
    checks: ['pnpm test src/payments src/email', 'pnpm lint'],
    tokens: { input: 38_400, output: 2_900 },
  };
}

// --- DEMO-22: order search in the admin (split) -----------------------------

export const SEARCH_ID = 'DEMO-22';
export const SEARCH_CHILDREN = ['DEMO-31', 'DEMO-32', 'DEMO-33'];

export function searchPlan(): PlanBody {
  return {
    ...BASE,
    identifier: SEARCH_ID,
    status: 'draft',
    revision: 1,
    createdAt: ago(9),
    updatedAt: ago(8),
    summary:
      'Let staff find an order by number or customer email from the admin orders page: an index, a search endpoint, and a search box.',
    steps: [
      {
        id: 's1',
        title: 'Index orders by number and email',
        files: ['db/migrations/*.sql', 'src/orders/repo.ts'],
        size: 'S',
      },
      {
        id: 's2',
        title: 'Add the search box to the orders page',
        files: ['src/admin/OrdersPage.tsx', 'src/admin/SearchBox.tsx'],
        size: 'M',
      },
      {
        id: 's3',
        title: 'Serve GET /admin/orders?q= and wire the box to it',
        files: ['src/admin/api/orders.ts', 'src/admin/OrdersPage.tsx'],
        size: 'M',
        dependsOn: ['s1', 's2'],
      },
    ],
    flow: {
      nodes: [
        { id: 'n1', label: 'Orders page', status: 'changed' },
        { id: 'n2', label: 'Search endpoint', status: 'new' },
        { id: 'n3', label: 'Orders table', status: 'changed' },
      ],
      edges: [
        { from: 'n1', to: 'n2', label: 'q=', new: true },
        { from: 'n2', to: 'n3', label: 'indexed lookup' },
      ],
    },
    questions: [
      {
        id: 'q1',
        text: 'Match part of an email, or only the whole address?',
        options: ['Whole address', 'Any part'],
        recommended: 0,
      },
    ],
    assumptions: ['Only staff accounts can open the admin.'],
    risks: [],
    checks: ['pnpm test src/admin src/orders'],
    tokens: { input: 22_100, output: 1_800 },
  };
}

export function searchSplit(answers: Record<string, string>): PlanBody {
  return {
    ...searchPlan(),
    status: 'split',
    answers,
    updatedAt: ago(0),
    children: [
      {
        stepId: 's1',
        identifier: SEARCH_CHILDREN[0],
        url: 'https://example.com/acme/shop/issues/31',
      },
      {
        stepId: 's2',
        identifier: SEARCH_CHILDREN[1],
        url: 'https://example.com/acme/shop/issues/32',
      },
      {
        stepId: 's3',
        identifier: SEARCH_CHILDREN[2],
        url: 'https://example.com/acme/shop/issues/33',
      },
    ],
  };
}

// --- DEMO-7: fix rounding in the tax total (review) -------------------------

export const ROUNDING_ID = 'DEMO-7';

export function roundingPlan(): PlanBody {
  return {
    ...BASE,
    identifier: ROUNDING_ID,
    status: 'approved',
    revision: 1,
    createdAt: ago(95),
    updatedAt: ago(80),
    approvedAt: ago(80),
    summary: 'Round the tax once, on the order total, instead of per line item.',
    steps: [
      {
        id: 's1',
        title: 'Round once, on the total',
        files: ['src/cart/tax.ts'],
        size: 'S',
      },
      {
        id: 's2',
        title: 'Same rounding in the receipt',
        files: ['src/email/receipt.tsx', 'src/cart/format.ts'],
        size: 'S',
      },
      {
        id: 's3',
        title: 'Test totals with many small items',
        files: ['src/cart/tax.test.ts'],
        size: 'S',
      },
    ],
    flow: { nodes: [], edges: [] },
    questions: [],
    answers: {},
    assumptions: [],
    risks: [],
    checks: ['pnpm test src/cart'],
  };
}
