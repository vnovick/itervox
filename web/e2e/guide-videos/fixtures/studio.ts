// Shared data for the guide videos: one generic project (`acme/shop`, DEMO-n
// issues, example.com URLs) and a `Live` scenario a video can change while it
// records (a save lands, a run starts). A video's own data lives in
// fixtures/<video>.ts; add to this file only what two videos need.

import type { Route } from '@playwright/test';
import type { MockApiHandle } from '../../fixtures/mockApi';
import type { Scenario } from '../../fixtures/scenarios';
import type { StateSnapshot, TrackerIssue } from '../../../src/types/schemas';
import { makeIssue, makeRunningIssue } from '../../../src/test/fixtures/issues';
import {
  makeHistoryRow,
  makeProfileDef,
  makeRunningRow,
  makeSnapshot,
  type MakeSnapshotOverrides,
} from '../../../src/test/fixtures/snapshots';

/** An ISO time `min` minutes before now, so "2m ago" reads right in the video. */
export function ago(min: number): string {
  return new Date(Date.now() - min * 60_000).toISOString();
}

export function json(body: unknown) {
  return { status: 200, contentType: 'application/json', body: JSON.stringify(body) };
}

/** Answer GETs on `re` with `body` (mutations get `{ok: true}`), as an override. */
export function fixed(api: MockApiHandle, re: RegExp, body: unknown | (() => unknown)): void {
  api.override(re, (route: Route) =>
    route.request().method() === 'GET'
      ? route.fulfill(json(typeof body === 'function' ? (body as () => unknown)() : body))
      : route.fulfill(json({ ok: true })),
  );
}

export const STATES = {
  backlogStates: ['Backlog'],
  activeStates: ['Todo', 'In Progress'],
  terminalStates: ['Done', 'Cancelled'],
  completionState: 'In Review',
};

export const PROFILES = {
  availableProfiles: ['coder', 'input-responder', 'qa', 'reviewer'],
  profileDefs: {
    coder: makeProfileDef({
      command: 'claude',
      backend: 'claude',
      prompt: 'Implement the issue. Keep the change small and tested.',
      instructions: 'Implement the issue. Keep the change small and tested.',
      soulFile: '.itervox/agents/coder/SOUL.md',
      instructionsFile: '.itervox/agents/coder/INSTRUCTIONS.md',
    }),
    'input-responder': makeProfileDef({
      prompt: 'Answer the blocked run’s question once, with provide-input. Never edit files.',
      instructions: 'Answer the blocked run’s question once, with provide-input. Never edit files.',
      command: 'claude',
      backend: 'claude',
      allowedActions: ['provide_input'],
      soulFile: '.itervox/agents/input-responder/SOUL.md',
      instructionsFile: '.itervox/agents/input-responder/INSTRUCTIONS.md',
    }),
    qa: makeProfileDef({
      prompt: 'Validate the change against the issue and comment a pass/fail report.',
      instructions: 'Validate the change against the issue and comment a pass/fail report.',
      command: 'codex',
      backend: 'codex',
      allowedActions: ['comment', 'move_state'],
      soulFile: '.itervox/agents/qa/SOUL.md',
      instructionsFile: '.itervox/agents/qa/INSTRUCTIONS.md',
    }),
    reviewer: makeProfileDef({
      prompt: 'Review the pull request; comment on bugs and missing tests.',
      instructions: 'Review the pull request; comment on bugs and missing tests.',
      command: 'codex',
      backend: 'codex',
      allowedActions: ['comment'],
      soulFile: '.itervox/agents/reviewer/SOUL.md',
      instructionsFile: '.itervox/agents/reviewer/INSTRUCTIONS.md',
    }),
  },
};

export const ISSUES: TrackerIssue[] = [
  makeRunningIssue({
    identifier: 'DEMO-12',
    title: 'Add a discount code field to checkout',
    state: 'In Progress',
    agentProfile: 'coder',
    agentBackend: 'claude',
    labels: ['checkout'],
    url: 'https://example.com/acme/shop/issues/12',
    lastMessage: 'Writing the validation for expired codes.',
  }),
  makeRunningIssue({
    identifier: 'DEMO-15',
    title: 'Paginate the orders list',
    state: 'In Progress',
    agentProfile: 'coder',
    agentBackend: 'codex',
    labels: ['orders'],
    url: 'https://example.com/acme/shop/issues/15',
    lastMessage: 'Running the orders tests.',
  }),
  makeIssue({
    identifier: 'DEMO-9',
    title: 'Show stock levels on the product page',
    state: 'Ready for QA',
    labels: ['catalog'],
    url: 'https://example.com/acme/shop/issues/9',
  }),
  makeIssue({
    identifier: 'DEMO-17',
    title: 'Email receipt after payment',
    state: 'Todo',
    labels: ['payments'],
    url: 'https://example.com/acme/shop/issues/17',
  }),
  makeIssue({
    identifier: 'DEMO-18',
    title: 'Translate the cart page to Spanish',
    state: 'Backlog',
    labels: ['i18n'],
    url: 'https://example.com/acme/shop/issues/18',
  }),
  makeIssue({
    identifier: 'DEMO-7',
    title: 'Fix rounding in the tax total',
    state: 'In Review',
    labels: ['checkout'],
    url: 'https://example.com/acme/shop/issues/7',
  }),
];

export function runningRows() {
  return [
    makeRunningRow({
      identifier: 'DEMO-12',
      state: 'In Progress',
      backend: 'claude',
      sessionId: 'sess-demo-12',
      lastEvent: 'tool_use:Edit',
      lastEventAt: ago(0.2),
      startedAt: ago(6),
      elapsedMs: 6 * 60_000,
      turnCount: 4,
      tokens: 41_200,
    }),
    makeRunningRow({
      identifier: 'DEMO-15',
      state: 'In Progress',
      backend: 'codex',
      sessionId: 'sess-demo-15',
      lastEvent: 'tool_use:Bash',
      lastEventAt: ago(0.4),
      startedAt: ago(11),
      elapsedMs: 11 * 60_000,
      turnCount: 7,
      tokens: 63_900,
    }),
  ];
}

export function historyRows() {
  return [
    makeHistoryRow({
      identifier: 'DEMO-7',
      title: 'Fix rounding in the tax total',
      status: 'succeeded',
      backend: 'claude',
      sessionId: 'sess-demo-7',
      startedAt: ago(70),
      finishedAt: ago(52),
      elapsedMs: 18 * 60_000,
    }),
  ];
}

/** The base snapshot every video starts from; `over` replaces fields. */
export function studioSnapshot(over: MakeSnapshotOverrides = {}): StateSnapshot {
  const snap = makeSnapshot({
    projectName: 'acme/shop',
    trackerKind: 'github',
    activeProjectFilter: ['acme/shop'],
    capabilities: ['run_context'],
    maxConcurrentAgents: 3,
    ...STATES,
    ...PROFILES,
    running: runningRows(),
    history: historyRows(),
    ...over,
  });
  // makeSnapshot deep-merges profileDefs onto its own `default` profile.
  if (!snap.availableProfiles?.includes('default')) delete snap.profileDefs?.default;
  return snap;
}

/**
 * A scenario the video can change while it records: the recorder's live
 * event stream re-reads /state every 700 ms, so a change shows within a
 * second.
 */
export class Live {
  scenario: Scenario;
  /** The scenario as the first install found it, for `restart`. */
  private first: Scenario | null = null;
  constructor(scenario: Scenario) {
    this.scenario = scenario;
  }

  /** Call from the video's `mocks`: /state (and so the live event stream) answers from here. */
  install(api: MockApiHandle): void {
    this.first ??= this.scenario;
    api.setScenario(this.scenario);
    this.api = api;
  }

  /**
   * Back to the scenario the first take started from. A `crew: true` video
   * records twice in one process, so its `mocks` call this before `install`:
   * otherwise the crew take would start where the plain one ended.
   */
  restart(): void {
    if (this.first) this.scenario = this.first;
  }

  private api: MockApiHandle | null = null;

  update(fn: (s: Scenario) => Scenario): void {
    this.scenario = fn(this.scenario);
    this.api?.setScenario(this.scenario);
  }

  snapshot(over: MakeSnapshotOverrides): void {
    this.update((s) => {
      const next = { ...s.snapshot, ...over } as StateSnapshot;
      next.counts = {
        ...next.counts,
        running: next.running.length,
        retrying: next.retrying.length,
        paused: next.paused.length,
      };
      return { ...s, snapshot: next };
    });
  }
}
