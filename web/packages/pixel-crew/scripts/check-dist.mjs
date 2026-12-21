#!/usr/bin/env node
// Refuses to publish a package whose dist/ was not built: every file the
// package.json exports must exist (`pnpm build:pixel-crew` in web/).

import { existsSync, readFileSync } from 'node:fs';
import { dirname, join, resolve } from 'node:path';
import { fileURLToPath } from 'node:url';

const pkg = resolve(dirname(fileURLToPath(import.meta.url)), '..');
const manifest = JSON.parse(readFileSync(join(pkg, 'package.json'), 'utf8'));
const targets = Object.values(manifest.exports).flatMap((e) =>
  typeof e === 'string' ? [e] : Object.values(e),
);
const missing = targets.filter((t) => !existsSync(join(pkg, t)));
if (missing.length > 0) {
  console.error(
    `@itervox/pixel-crew: dist/ is not built (missing ${missing.join(', ')}); run \`pnpm build:pixel-crew\` in web/ first.`,
  );
  process.exit(1);
}
console.log(`@itervox/pixel-crew: dist/ has all ${String(targets.length)} exported files.`);
