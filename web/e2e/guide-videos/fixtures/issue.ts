// The issue detail's routes for the guide videos: run context (the Now
// panel), the diff and one file's patch (Changes → Files), the lanes
// (Changes → Lanes) and the evidence report (Evidence), per identifier.
// Each map entry is a function so a video can change what it returns while
// it records.

import type { Route } from '@playwright/test';
import type { MockApiHandle } from '../../fixtures/mockApi';
import { fixed, json } from './studio';

export interface ChangedFile {
  path: string;
  status: string;
  additions: number;
  deletions: number;
}

export interface IssueData {
  /** `/issues/{id}/context` body (see runContext). */
  context?: () => unknown;
  /** Files and their unified patches (Changes → Files). */
  diff?: () => { files: ChangedFile[]; patches: Record<string, string>; prUrl?: string };
  /** `/issues/{id}/lanes` body. */
  lanes?: () => unknown;
  /** `/issues/{id}/evidence` body. */
  evidence?: () => unknown;
}

function idOf(route: Route, tail: string): string {
  const path = new URL(route.request().url()).pathname;
  return decodeURIComponent(path.split('/issues/')[1]?.replace(tail, '') ?? '');
}

/** A `/issues/{id}/context` body: a live run with the given fields. */
export function runContext(
  identifier: string,
  run: Record<string, unknown> | null,
  changedFiles: ChangedFile[] = [],
) {
  const now = new Date().toISOString();
  return {
    identifier,
    run:
      run === null
        ? null
        : {
            runId: `run-${identifier}`,
            live: true,
            profile: 'coder',
            backend: 'claude',
            startedAt: now,
            updatedAt: now,
            toolCalls: 9,
            turnCount: 2,
            totalTokens: 21_300,
            queuedSteers: 0,
            steers: [],
            guardrailBlocks: 0,
            ...run,
          },
    changedFiles,
    handoffs: [],
  };
}

export function installIssueData(api: MockApiHandle, data: Record<string, IssueData>): void {
  const notFound = (route: Route) =>
    route.fulfill({
      status: 404,
      contentType: 'application/json',
      body: JSON.stringify({ error: { code: 'not_found', message: 'not found' } }),
    });
  fixed(api, /\/api\/v1\/issues\/[^/]+\/decisions$/, { identifier: '', runs: [] });
  fixed(api, /\/api\/v1\/playbooks$/, { enabled: false, playbooks: [] });
  fixed(api, /\/api\/v1\/steering\/phrases$/, {
    phrases: [{ label: 'Wrap up', message: 'Wrap up and open the PR.' }],
  });
  fixed(api, /\/api\/v1\/skills\/profile-backends$/, {
    default: 'claude',
    profiles: { coder: 'claude', qa: 'codex', reviewer: 'codex', 'input-responder': 'claude' },
  });
  fixed(api, /\/api\/v1\/task-templates$/, { localTasks: false, templates: [] });
  api.override(/\/api\/v1\/issues\/[^/]+\/context$/, (route) => {
    const id = idOf(route, '/context');
    const ctx = data[id]?.context?.() ?? runContext(id, null);
    return route.fulfill(json(ctx));
  });
  api.override(/\/api\/v1\/issues\/[^/]+\/diff(\?|$)/, (route) => {
    const url = new URL(route.request().url());
    const id = idOf(route, '/diff');
    const d = data[id]?.diff?.();
    if (!d) return notFound(route);
    const file = url.searchParams.get('file');
    const source = d.prUrl ? 'pr' : 'worktree';
    if (file) {
      const patch = d.patches[file] ?? '';
      return route.fulfill(
        json({
          identifier: id,
          base: 'main',
          file: d.files.find((f) => f.path === file),
          patch,
          bytes: patch.length,
          maxBytes: 262_144,
          source,
        }),
      );
    }
    return route.fulfill(
      json({
        identifier: id,
        base: 'main',
        mergeBase: '7c41e09a2d5b',
        headSha: 'e5a91c2f08d3',
        hunksAllowed: true,
        source,
        sources: d.prUrl ? ['pr', 'worktree'] : ['worktree'],
        ...(d.prUrl ? { prUrl: d.prUrl } : {}),
        files: d.files,
      }),
    );
  });
  api.override(/\/api\/v1\/issues\/[^/]+\/lanes$/, (route) => {
    const body = data[idOf(route, '/lanes')]?.lanes?.();
    return body ? route.fulfill(json(body)) : notFound(route);
  });
  api.override(/\/api\/v1\/issues\/[^/]+\/evidence$/, (route) => {
    const body = data[idOf(route, '/evidence')]?.evidence?.();
    return body ? route.fulfill(json(body)) : notFound(route);
  });
}

/** A unified patch for `path` from hunk lines (` `, `+`, `-` prefixed). */
export function patch(path: string, header: string, lines: string[]): string {
  return [
    `diff --git a/${path} b/${path}`,
    `--- a/${path}`,
    `+++ b/${path}`,
    header,
    ...lines,
    '',
  ].join('\n');
}
