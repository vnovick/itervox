#!/usr/bin/env node
// The Floor benchmark (opt-in, not part of `make verify`): bundles
// @itervox/pixel-crew for the browser, draws the Floor in headless Chromium
// and reports what one frame costs — the motion step (cues included), the
// background and the foreground (effects included) — with AGENTS agents, a
// burst going off every three seconds and a page handed over every four.
// The crew plan's bar is a frame under 1 ms with 10 agents; the package
// README's numbers come from here.
//
//   pnpm bench:floor                      # 10 agents, 600 frames, 3 px per pixel
//   AGENTS=40 FRAMES=1200 pnpm bench:floor
//   PW_CHROMIUM_PATH=/path/to/chrome pnpm bench:floor
//   MAX_MS=2 pnpm bench:floor             # the bar (mean frame), default 1
//
// Exits 1 when the mean frame is MAX_MS or more.

import { mkdtempSync, readFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join, resolve } from 'node:path';
import { fileURLToPath } from 'node:url';
import { chromium } from '@playwright/test';
import { build } from 'vite';

const here = fileURLToPath(new URL('.', import.meta.url));
const entry = resolve(here, '../packages/pixel-crew/src/index.ts');
const agents = Number(process.env.AGENTS ?? 10);
const frames = Number(process.env.FRAMES ?? 600);
const scale = Number(process.env.SCALE ?? 3);
const maxMs = Number(process.env.MAX_MS ?? 1);

const out = mkdtempSync(join(tmpdir(), 'floor-bench-'));
await build({
  configFile: false,
  logLevel: 'warn',
  publicDir: false,
  build: {
    outDir: out,
    emptyOutDir: true,
    minify: true,
    target: 'es2020',
    lib: { entry, name: 'PixelCrew', formats: ['iife'], fileName: () => 'pixel-crew.iife.js' },
  },
});
const bundle = readFileSync(join(out, 'pixel-crew.iife.js'), 'utf8');

const browser = await chromium.launch(
  process.env.PW_CHROMIUM_PATH ? { executablePath: process.env.PW_CHROMIUM_PATH } : {},
);
try {
  const page = await browser.newPage();
  await page.setContent('<!doctype html><canvas id="bg"></canvas><canvas id="fg"></canvas>');
  await page.addScriptTag({ content: bundle });
  const r = await page.evaluate(
    ({ agents, frames, scale }) => {
      const C = window.PixelCrew;
      const states = ['running', 'editing', 'searching', 'command', 'thinking', 'reviewing'];
      const backends = ['claude', 'codex', 'opencode', 'cursor', 'omp'];
      const input = {
        slots: 4,
        local: [],
        remote: [{ host: 'ssh-a', agents: [] }],
        help: [],
        lobby: [],
      };
      for (let i = 0; i < agents; i++) {
        const a = {
          identifier: `BENCH-${String(i + 1)}`,
          profile: `p${String(i % 4)}`,
          backend: backends[i % backends.length],
          state: states[i % states.length],
          helpers: i % 3,
        };
        if (i % 5 === 3) input.help.push({ ...a, state: 'input', helpers: 0 });
        else if (i % 5 === 4)
          input.lobby.push({ ...a, state: 'retrying', carry: 'partial', helpers: 0 });
        else if (i % 7 === 6) input.remote[0].agents.push(a);
        else input.local.push({ ...a, mail: i % 4 === 0 ? 'queued' : undefined });
      }
      input.slots = Math.max(4, input.local.length);
      const L = C.computeFloorLayout(input, 0, 'landscape');
      const bg = document.getElementById('bg');
      const fg = document.getElementById('fg');
      bg.width = fg.width = L.w * scale;
      bg.height = fg.height = L.h * scale;
      const bctx = bg.getContext('2d');
      const fctx = fg.getContext('2d');
      const m = C.newMotion();
      C.retarget(m, L);
      const fx = C.newEffects();
      const cache = C.newSceneCache();
      const kinds = ['sparks', 'fireworks', 'stamp-ok', 'bulb', 'reply', 'barrier'];
      const times = [];
      let t = 1000;
      for (let f = 0; f < frames; f++) {
        t += 33;
        if (f % 90 === 0)
          C.addBurst(fx, {
            kind: kinds[(f / 90) % kinds.length],
            x: 60 + ((f * 7) % 300),
            y: 40,
            start: t,
            seed: f,
          });
        // Every four seconds someone carries a page to someone else and hands it over.
        if (f % 120 === 60 && L.people.length > 1) {
          const k = Math.floor(f / 120);
          const from = L.people[k % L.people.length];
          const to = L.people[(k + 1) % L.people.length];
          const them = to.key ?? to.identifier;
          C.playCue(
            m,
            {
              id: f,
              who: from.key ?? from.identifier,
              steps: [
                { do: 'carry', item: 'page' },
                { do: 'walk', to: { person: them, follow: true } },
                { do: 'give', to: them },
                { do: 'say', icon: 'check', text: 'Handing over the export change' },
                { do: 'burst', kind: 'handoff' },
                { do: 'wait', ms: 400 },
              ],
            },
            fx,
            t,
          );
        }
        const t0 = performance.now();
        const placed = C.step(m, 33, { fx, now: t });
        C.drawBackground(bctx, L, scale, t, cache);
        C.drawForeground(fctx, L, scale, t, placed, null, cache, fx);
        times.push(performance.now() - t0);
      }
      // The first frames build the caches: report the steady state.
      const steady = times.slice(30).sort((a, b) => a - b);
      const at = (q) => steady[Math.min(steady.length - 1, Math.floor(steady.length * q))];
      return {
        w: L.w,
        h: L.h,
        people: L.people.length,
        mean: steady.reduce((s, x) => s + x, 0) / steady.length,
        p50: at(0.5),
        p95: at(0.95),
        max: steady[steady.length - 1],
      };
    },
    { agents, frames, scale },
  );
  const ms = (x) => `${x.toFixed(3)} ms`;
  console.log(
    `floor-bench: ${String(agents)} agents (${String(r.people)} on the floor), ${String(r.w)}x${String(r.h)} px at ${String(scale)}x, ${String(frames)} frames`,
  );
  console.log(
    `floor-bench: frame mean ${ms(r.mean)}, p50 ${ms(r.p50)}, p95 ${ms(r.p95)}, max ${ms(r.max)}`,
  );
  if (r.mean >= maxMs) {
    console.error(`floor-bench: the mean frame is over the ${String(maxMs)} ms bar`);
    process.exitCode = 1;
  } else console.log(`floor-bench: under the ${String(maxMs)} ms bar`);
} finally {
  await browser.close();
}
