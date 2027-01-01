import { readFileSync } from 'node:fs';
import { resolve } from 'node:path';
import { describe, expect, it } from 'vitest';
import {
  KIND_LABELS,
  effectiveRoute,
  matrixProjects,
  setSnooze,
  snoozedUntil,
  toggleRoute,
} from '../hubNotifications';
import type { HubNotificationSettings } from '../../types/schemas';

const BASE: HubNotificationSettings = {
  version: 1,
  digest_interval_minutes: 15,
  channels: {},
  defaults: { run_failed: ['push', 'desktop'], pr_merged: [] },
  projects: { beta: { routes: { run_failed: [] } } },
};

// #229 — the settings edits behind the Notifications matrix.
describe('hubNotifications', () => {
  it('reads a project route, else the default', () => {
    expect(effectiveRoute(BASE, 'alpha', 'run_failed')).toEqual(['push', 'desktop']);
    expect(effectiveRoute(BASE, 'beta', 'run_failed')).toEqual([]);
    expect(effectiveRoute(BASE, 'alpha', 'unknown')).toEqual([]);
  });

  it('toggles a channel into a project route without touching the defaults', () => {
    const on = toggleRoute(BASE, 'alpha', 'pr_merged', 'slack', true);
    expect(on.projects.alpha.routes?.pr_merged).toEqual(['slack']);
    expect(
      toggleRoute(on, 'alpha', 'pr_merged', 'slack', true).projects.alpha.routes?.pr_merged,
    ).toEqual(['slack']);
    const off = toggleRoute(BASE, 'alpha', 'run_failed', 'push', false);
    expect(off.projects.alpha.routes?.run_failed).toEqual(['desktop']);
    expect(BASE.defaults.run_failed).toEqual(['push', 'desktop']);
  });

  it('sets and clears a snooze', () => {
    const now = Date.parse('2026-10-22T09:00:00Z');
    const s = setSnooze(BASE, 'alpha', '2026-10-22T10:00:00Z');
    expect(snoozedUntil(s, 'alpha', now)?.toISOString()).toBe('2026-10-22T10:00:00.000Z');
    expect(snoozedUntil(s, 'alpha', Date.parse('2026-10-22T10:00:00Z'))).toBeNull();
    expect(snoozedUntil(setSnooze(s, 'alpha', null), 'alpha', now)).toBeNull();
    expect(snoozedUntil(setSnooze(BASE, 'x', 'garbage'), 'x', now)).toBeNull();
  });

  it('labels every kind the hub routes, the brief proposal and the halt too', () => {
    // internal/hub NotificationKinds, in display order.
    expect(Object.keys(KIND_LABELS)).toEqual([
      'input_required',
      'guardrail_approval',
      'input_suggested',
      'plan_questions',
      'plan_answered',
      'needs_person',
      'run_failed',
      'review_verdict',
      'pr_merged',
      'lesson_proposed',
      'brief_proposed',
      'dispatch_paused',
      'halted',
      'issue_stopped',
      'systemic_fault',
    ]);
    expect(KIND_LABELS.brief_proposed).toBe('Brief proposal');
    // #409
    expect(KIND_LABELS.plan_questions).toBe('Plan questions');
    expect(KIND_LABELS.needs_person).toBe('Needs a person');
    // #375
    expect(KIND_LABELS.halted).toBe('Daemon halted');
    expect(KIND_LABELS.issue_stopped).toBe('Issue stopped');
  });

  it('keeps the Go list and the labels in step (#375)', () => {
    // vitest runs with cwd = the web/ package root.
    const src = String(
      readFileSync(resolve(process.cwd(), '../internal/hub/notify_settings.go'), 'utf8'),
    );
    const list = /var NotificationKinds = \[\]string\{([^}]*)\}/.exec(src)?.[1] ?? '';
    const names = [...list.matchAll(/Kind\w+/g)].map((m) => m[0]);
    const values = new Map(
      [...src.matchAll(/(Kind\w+)\s*=\s*"([a-z_]+)"/g)].map((m) => [m[1], m[2]]),
    );
    const goKinds = names.map((n) => values.get(n));
    expect(goKinds.length).toBeGreaterThanOrEqual(11);
    expect(goKinds).toEqual(Object.keys(KIND_LABELS));
  });

  it('lists members and projects with saved settings once, sorted', () => {
    expect(matrixProjects(['gamma', 'beta'], BASE)).toEqual(['beta', 'gamma']);
  });
});
