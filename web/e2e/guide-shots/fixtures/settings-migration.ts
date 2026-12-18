// Settings migration guide (site/src/content/docs/guides/settings-migration.mdx):
// the Settings page after `itervox init --update` moved the tracker and hooks
// keys out of WORKFLOW.md: the project layer (.itervox/settings.jsonc) holds
// them, with the YAML comments carried over as // comments.

import { readFileSync } from 'node:fs';
import { dirname, resolve } from 'node:path';
import { fileURLToPath } from 'node:url';
import type { MockApiHandle } from '../../fixtures/mockApi';
import { depsMocks } from './deps';
import { fixed } from './common';

const SCHEMA: unknown = JSON.parse(
  readFileSync(
    resolve(
      dirname(fileURLToPath(import.meta.url)),
      '../../../../site/public/schema/settings.schema.json',
    ),
    'utf8',
  ),
);

/** .itervox/settings.jsonc as the move writes it (the guide's "After"). */
export const MOVED = `{
  "$schema": "https://itervox.dev/schema/settings.schema.json",
  // How Itervox reaches the team's issues.
  "tracker": {
    "kind": "linear", // the team's tracker
    "api_key": "$LINEAR_API_KEY",
    "project_slug": "core",
  },
  "hooks": {
    "timeout_ms": 90000,
  },
}
`;

function layer(name: string, path: string, raw: string, values: Record<string, unknown>) {
  return {
    name,
    path,
    writable: true,
    exists: raw !== '',
    raw,
    version: 'v1',
    values,
    unknown: [],
  };
}

export function settingsMigrationMocks(api: MockApiHandle): void {
  depsMocks(api);
  fixed(api, /\/api\/v1\/settings\/schema$/, SCHEMA);
  const project = {
    'tracker.kind': 'linear',
    'tracker.api_key': '$LINEAR_API_KEY',
    'tracker.project_slug': 'core',
    'hooks.timeout_ms': 90000,
  };
  fixed(api, /\/api\/v1\/settings\/layers$/, {
    schemaUrl: 'https://itervox.dev/schema/settings.schema.json',
    layers: [
      layer('user', '~/.itervox/settings.jsonc', '', {}),
      layer('project', '.itervox/settings.jsonc', MOVED, project),
      layer('local', '.itervox/settings.local.jsonc', '', {}),
    ],
    effective: Object.entries(project).map(([key, value]) => ({ key, value, layer: 'project' })),
  });
}
