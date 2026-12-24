#!/usr/bin/env node
// #211 — bundle budget for the embedded dashboard. Reads the `vite build`
// output (internal/server/web/dist by default) and fails when a chunk, the
// initial load or the total JavaScript grows past its cap, or when a chunk
// regains a dependency it must not carry (xyflow in the Dashboard chunk,
// antd / react-js-cron anywhere). Run after `pnpm build` by `pnpm
// bundle:budget`, `make web-bundle-budget` (part of `make verify`) and the
// Web CI job. Raise a cap deliberately, in the same change that needs it.

import { existsSync, readdirSync, readFileSync, statSync } from 'node:fs';
import { join } from 'node:path';

const KB = 1024;

export const BUDGET = {
  /**
   * All JavaScript in assets/ (before #211: 2,118,115 bytes). Raised from
   * 1900 KiB by #251: the New task form (+8.4 KiB in the Dashboard chunk)
   * and its lazy issue-detail and query chunks took the total to ~1901 KiB.
   * Raised from 1920 KiB for the issue view, the embedded desktop shell and
   * the diff review upgrades, which together leave the visual refresh no
   * headroom under the old cap. Raised from 2200 KiB by #298: the live
   * terminal's renderer (@xterm/xterm + fit, ~286 KiB) in its own lazy
   * TmuxTerminal chunk, loaded only when a live terminal opens. Raised from
   * 2260 KiB for 0.3.4: the terminal follow-ups, the desktop terminal
   * window page, the Lanes view (its React Flow diagram is a lazy chunk)
   * and the local-models profile field together reach ~2261 KiB; 2320 KiB
   * leaves room without hiding a regression the size of a new dependency.
   * Raised from 2320 KiB for the plan & review companion: its page, the
   * Plan view and the flow diagram (~33 KiB, all lazy; React Flow stays in
   * its shared chunk) took the total to ~2335 KiB.
   * Raised from 2380 KiB for crew mode: @itervox/pixel-crew (the sprite
   * atlas and animator with the board, ~12 KiB; the Floor engine in its own
   * lazy FloorPanel chunk, ~28 KiB) took the total to ~2396 KiB.
   * Raised from 2420 KiB for #375: the tree before it already measured
   * ~2423 KiB, and the halt (its confirm, the halted banner, the pause notes,
   * the phone's project halt and issue pause, ~12 KiB, mostly lazy) takes the
   * total to ~2436 KiB; 2460 KiB leaves room without hiding a regression the
   * size of a new dependency.
   * Raised from 2460 KiB for the planning conversation and attachments: the
   * composer (paste, drop and pick files), the attachment chips and
   * previews, the plan conversation and its reply box and the plan-first
   * hold (~17 KiB over 0.3.5's ~2445 KiB, mostly in lazy issue-detail and
   * Plan chunks; ~1.7 KiB in the initial load) took the total to ~2462 KiB;
   * 2500 KiB leaves room without hiding a regression the size of a new
   * dependency.
   */
  totalJsBytes: 2500 * KB,
  /**
   * The entry script plus its modulepreloads from index.html (before #211:
   * 499,682). Raised from 520 KiB with the total: the visual refresh's shell
   * sat at ~515 KiB, and the embedded shell's top bar and More menu load
   * with it.
   */
  initialJsBytes: 600 * KB,
  /** Any single chunk (the CodeMirror prompt editor is the largest, ~393 kB). */
  maxChunkBytes: 410 * KB,
  /** Per-chunk caps and forbidden markers, matched on the hashed file name. */
  chunks: [
    {
      // Before #211: 361,077 bytes, with @xyflow/react bundled in.
      name: 'Dashboard',
      pattern: /^Dashboard-[\w-]+\.js$/,
      maxBytes: 200 * KB,
      forbid: ['react-flow__', '@xyflow'],
    },
    {
      // #298: the terminal renderer stays in its lazy chunk, and only there.
      name: 'TmuxTerminal',
      pattern: /^TmuxTerminal-[\w-]+\.js$/,
      maxBytes: 300 * KB,
      forbid: [],
    },
    {
      // The issue detail's Evidence tab (~9.3 KiB): lazy, loaded only when
      // the tab opens, and never a carrier of a heavy dependency.
      name: 'IssueEvidenceTab',
      pattern: /^IssueEvidenceTab-[\w-]+\.js$/,
      maxBytes: 16 * KB,
      forbid: ['xterm-helper-textarea', 'react-flow__'],
    },
    {
      // guardrails.lanes: the Changes tab loads React Flow only when its
      // Lanes view opens (the LanesDiagram chunk), never with the tab.
      name: 'IssueChangesTab',
      pattern: /^IssueChangesTab-[\w-]+\.js$/,
      maxBytes: 120 * KB,
      forbid: ['react-flow__', '@xyflow'],
    },
    {
      // Plan & review companion: the Plan view (issue detail's Plan tab and
      // the companion) loads React Flow only with a flow (PlanFlow chunk).
      name: 'PlanView',
      pattern: /^PlanView-[\w-]+\.js$/,
      maxBytes: 24 * KB,
      forbid: ['react-flow__', '@xyflow'],
    },
    {
      // The companion page itself: lazy, never a carrier of React Flow.
      name: 'Companion',
      pattern: /^Companion-[\w-]+\.js$/,
      maxBytes: 32 * KB,
      forbid: ['react-flow__', '@xyflow'],
    },
    {
      // guardrails.lanes: the Lanes diagram itself; React Flow is shared
      // with the Deps graph in its own chunk, so this one stays small.
      name: 'LanesDiagram',
      pattern: /^LanesDiagram-[\w-]+\.js$/,
      maxBytes: 40 * KB,
      forbid: [],
    },
    {
      // #278 phase 2: the desktop app's terminal window page is a thin
      // shell; the renderer stays in the TmuxTerminal chunk it loads.
      name: 'TerminalWindow',
      pattern: /^TerminalWindow-[\w-]+\.js$/,
      maxBytes: 12 * KB,
      forbid: ['xterm-helper-textarea'],
    },
    {
      // #298: the entry and page chunks never carry the terminal renderer.
      name: 'index',
      pattern: /^index-[\w-]+\.js$/,
      maxBytes: 410 * KB,
      forbid: ['xterm-helper-textarea'],
    },
    {
      // Repo Analysis → Outcomes (cost and outcome visibility): its own lazy
      // chunk, ~3.6 KiB at introduction; it must stay small and lazy.
      name: 'OutcomesSection',
      pattern: /^OutcomesSection-[\w-]+\.js$/,
      maxBytes: 8 * KB,
      forbid: [],
    },
    {
      // The entry chunk never carries the outcomes tables.
      name: 'index (outcomes)',
      pattern: /^index-[\w-]+\.js$/,
      maxBytes: 410 * KB,
      forbid: ['Outcomes by '],
    },
    {
      // Before #211: 295,055 bytes of antd + react-js-cron. The light cron
      // input lives in the Automations chunk now; a CronWidget chunk, if one
      // ever comes back, must stay small.
      name: 'CronWidget',
      pattern: /^CronWidget-[\w-]+\.js$/,
      maxBytes: 30 * KB,
      forbid: [],
    },
  ],
  /** Markers no chunk may contain: antd (css-in-js runtime) and react-js-cron. */
  forbidEverywhere: ['react-js-cron', 'ant-cssinjs'],
};

/**
 * @param {{ name: string, size: number, content: string }[]} chunks  JS files in assets/
 * @param {string} indexHtml
 * @param {typeof BUDGET} budget
 * @returns {{ violations: string[], totalJs: number, initialJs: number }}
 */
export function checkBundleBudget(chunks, indexHtml, budget = BUDGET) {
  const violations = [];
  const byName = new Map(chunks.map((c) => [c.name, c]));
  const totalJs = chunks.reduce((sum, c) => sum + c.size, 0);
  const initialNames = [...indexHtml.matchAll(/(?:src|href)="\/?assets\/([^"]+\.js)"/g)].map(
    (m) => m[1],
  );
  let initialJs = 0;
  for (const name of new Set(initialNames)) {
    const chunk = byName.get(name);
    if (!chunk) violations.push(`index.html references missing chunk ${name}`);
    else initialJs += chunk.size;
  }
  if (initialNames.length === 0) violations.push('index.html has no entry script');

  if (totalJs > budget.totalJsBytes) {
    violations.push(`total JS ${fmt(totalJs)} exceeds ${fmt(budget.totalJsBytes)}`);
  }
  if (initialJs > budget.initialJsBytes) {
    violations.push(`initial JS ${fmt(initialJs)} exceeds ${fmt(budget.initialJsBytes)}`);
  }
  for (const c of chunks) {
    if (c.size > budget.maxChunkBytes) {
      violations.push(
        `${c.name} is ${fmt(c.size)}, over the per-chunk cap ${fmt(budget.maxChunkBytes)}`,
      );
    }
    for (const marker of budget.forbidEverywhere) {
      if (c.content.includes(marker)) violations.push(`${c.name} contains forbidden "${marker}"`);
    }
    for (const rule of budget.chunks) {
      if (!rule.pattern.test(c.name)) continue;
      if (c.size > rule.maxBytes) {
        violations.push(
          `${rule.name} chunk ${c.name} is ${fmt(c.size)}, over ${fmt(rule.maxBytes)}`,
        );
      }
      for (const marker of rule.forbid) {
        if (c.content.includes(marker)) {
          violations.push(`${rule.name} chunk ${c.name} contains forbidden "${marker}"`);
        }
      }
    }
  }
  return { violations, totalJs, initialJs };
}

function fmt(bytes) {
  return `${(bytes / KB).toFixed(1)} KiB`;
}

/** @param {string} distDir */
export function readDist(distDir) {
  const assets = join(distDir, 'assets');
  const indexPath = join(distDir, 'index.html');
  if (!existsSync(indexPath) || !existsSync(assets)) {
    throw new Error(`no build output in ${distDir} — run \`pnpm build\` first`);
  }
  const chunks = readdirSync(assets)
    .filter((name) => name.endsWith('.js'))
    .map((name) => {
      const path = join(assets, name);
      return { name, size: statSync(path).size, content: readFileSync(path, 'utf8') };
    });
  return { chunks, indexHtml: readFileSync(indexPath, 'utf8') };
}

const isMain = process.argv[1] && import.meta.url === new URL(`file://${process.argv[1]}`).href;
if (isMain) {
  const distDir = process.argv[2] ?? join('..', 'internal', 'server', 'web', 'dist');
  let result;
  try {
    const { chunks, indexHtml } = readDist(distDir);
    result = checkBundleBudget(chunks, indexHtml);
    const largest = [...chunks].sort((a, b) => b.size - a.size).slice(0, 5);
    console.log(
      `bundle-budget: total JS ${fmt(result.totalJs)} / ${fmt(BUDGET.totalJsBytes)}, ` +
        `initial JS ${fmt(result.initialJs)} / ${fmt(BUDGET.initialJsBytes)}`,
    );
    for (const c of largest) console.log(`  ${c.name.padEnd(40)} ${fmt(c.size)}`);
  } catch (err) {
    console.error(`bundle-budget: ${err.message}`);
    process.exit(1);
  }
  if (result.violations.length > 0) {
    for (const v of result.violations) console.error(`bundle-budget: ${v}`);
    process.exit(1);
  }
  console.log('bundle-budget: within budget');
}
