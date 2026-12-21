#!/usr/bin/env node
// Runs the unit tests (out/test/*.test.js, built by `pnpm build`) with
// Node's own test runner. The files are listed here so it works the same
// on every Node version and shell.

import { spawnSync } from 'node:child_process';
import { existsSync, readdirSync } from 'node:fs';
import { dirname, join, resolve } from 'node:path';
import { fileURLToPath } from 'node:url';

const dir = join(resolve(dirname(fileURLToPath(import.meta.url)), '..'), 'out/test');
const files = existsSync(dir)
  ? readdirSync(dir)
      .filter((f) => f.endsWith('.test.js'))
      .sort()
      .map((f) => join(dir, f))
  : [];
if (files.length === 0) {
  console.error('itervox-crew test: no tests in out/test; run `pnpm build` first');
  process.exit(1);
}
const run = spawnSync(process.execPath, ['--test', ...files], { stdio: 'inherit' });
process.exit(run.status ?? 1);
