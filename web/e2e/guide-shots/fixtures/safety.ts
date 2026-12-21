// Safety overview guide: a diagram, not a dashboard view. It is drawn with
// the dashboard's own design tokens and surface classes (@itervox/ui), on
// the dashboard's page background, so it matches the other captures in both
// themes. The app is booted as usual (that loads the tokens and sets the
// theme); `drawLayers` then hides it and lays the diagram over the page.
//
// What it shows: where each safety layer acts on a run, from the agent's
// sandbox to the remote, and which layers are on by default. Keep it in
// step with site/src/content/docs/guides/safety.mdx.

import type { Page } from '@playwright/test';
import type { Scenario } from '../../fixtures/scenarios';
import { makeSnapshot } from '../../../src/test/fixtures/snapshots';

export const scenario: Scenario = { snapshot: makeSnapshot(), issues: [], logs: {} };

/** Window for the diagram: the page's glow lights sit behind it. */
export const VIEWPORT = { width: 740, height: 1240 };

type Tone = 'ok' | 'neutral' | 'warn' | 'danger';

const pill = (tone: Tone, text: string) => `<span class="pill pill-${tone}">${text}</span>`;

const arrow = (label: string) => `
  <div class="sd-arrow">
    <svg width="16" height="30" viewBox="0 0 16 30" aria-hidden="true">
      <path d="M8 1 V27 M2 21 L8 28 L14 21" />
    </svg>
    <span>${label}</span>
  </div>`;

const layer = (name: string, tone: Tone, badge: string, body: string, extra = '') => `
  <div class="glass-card sd-layer ${extra}">
    <div class="sd-head"><strong>${name}</strong>${pill(tone, badge)}</div>
    <p>${body}</p>
  </div>`;

const CSS = `
  #root { visibility: hidden !important; }
  .sd-host { position: absolute; top: 40px; left: 40px; width: 640px; z-index: 10;
    font-family: var(--font-sans, 'Inter', sans-serif); color: var(--text); }
  .sd-panel { padding: 22px 22px 20px; }
  .sd-eyebrow { margin: 0 0 14px; font-size: 13px; font-weight: 650; letter-spacing: .08em;
    text-transform: uppercase; color: var(--text-secondary); }
  .sd-sandbox { border: 1.5px dashed var(--line-strong, var(--hairline)); border-radius: 22px;
    padding: 12px 14px 12px; }
  .sd-sandbox > .sd-head { margin: 0 2px 10px; }
  .sd-sandbox > p { margin: 10px 4px 0; font-size: 15px; line-height: 21px; color: var(--text-secondary); }
  .sd-head { display: flex; align-items: center; gap: 10px; }
  .sd-head strong { font-size: 17.5px; font-weight: 650; }
  .sd-layer { padding: 12px 16px; }
  .sd-layer p { margin: 4px 0 0; font-size: 15px; line-height: 21px; color: var(--text-secondary); }
  .sd-agent { display: flex; align-items: center; justify-content: space-between; gap: 12px; }
  .sd-agent p { margin: 4px 0 0; }
  .sd-remote { border-color: var(--warning); }
  .sd-arrow { display: flex; align-items: center; gap: 10px; height: 34px; padding-left: 30px;
    font-size: 14.5px; color: var(--text-secondary); }
  .sd-arrow svg { flex: none; }
  .sd-arrow svg path { stroke: var(--muted); stroke-width: 1.6; fill: none;
    stroke-linecap: round; stroke-linejoin: round; }
  .sd-arrow code, .sd-you code { font-family: var(--font-mono, monospace); font-size: 13.5px;
    color: var(--text); background: var(--subtle); border-radius: 6px; padding: 1px 6px; }
  .sd-you { margin-top: 16px; padding-top: 14px; border-top: 1px solid var(--hairline); }
  .sd-you .sd-eyebrow { margin-bottom: 10px; }
  .sd-chips { display: grid; grid-template-columns: repeat(3, 1fr); gap: 8px; }
  .sd-chip { display: flex; flex-direction: column; gap: 2px; padding: 9px 14px;
    border-radius: 16px; font-size: 14.5px; }
  .sd-chip em { font-style: normal; color: var(--text-secondary); }
`;

const HTML = `
  <figure class="sd-host" data-testid="safety-layers" aria-label="Where each safety layer acts on a run">
    <div class="glass-panel sd-panel">
      <p class="sd-eyebrow">Where each layer acts on a run</p>
      <div class="sd-sandbox">
        <div class="sd-head"><strong>Process isolation</strong>${pill('neutral', 'opt-in')}</div>
        <div class="glass-card sd-layer sd-agent">
          <div>
            <div class="sd-head"><strong>The agent, in its worktree</strong></div>
            <p>Permission mode: what the agent CLI does without asking</p>
          </div>
          ${pill('warn', 'bypass by default')}
        </div>
        <p>The sandbox: writes only to the worktree, hides your credentials and, with an allowlist, reaches only the hosts you name.</p>
      </div>
      ${arrow('runs <code>git push</code> <code>gh pr merge</code> <code>vercel --prod</code>')}
      ${layer(
        'Guardrails',
        'ok',
        'on by default',
        'Pushes go to the issue branch only. No force push, tag push or self-merge. The commands you list wait for your approval.',
      )}
      ${arrow('pushes a change to <code>.github/workflows/ci.yml</code>')}
      ${layer(
        'Lanes',
        'ok',
        'on by default',
        'A change to CI or test config waits for you, and no agent merges it.',
      )}
      ${arrow('says the work is done')}
      ${layer(
        'Signed checks',
        'neutral',
        'opt-in',
        'Itervox runs your checks itself, on the tree the agent left, and signs what it saw.',
      )}
      ${arrow('opens the pull request')}
      ${layer(
        'Your remote',
        'warn',
        'outside Itervox',
        'Branch protection and required CI: the control that still holds if an agent gets around the others.',
        'sd-remote',
      )}
      <div class="sd-you">
        <p class="sd-eyebrow">Where you decide, throughout</p>
        <div class="sd-chips">
          <span class="glass-chip sd-chip"><strong>Approvals</strong><em>one request, once</em></span>
          <span class="glass-chip sd-chip"><strong>Evidence report</strong><em>per issue</em></span>
          <span class="glass-chip sd-chip"><strong>Access tokens</strong><em>who may act</em></span>
        </div>
      </div>
    </div>
  </figure>`;

/** Hide the app and draw the diagram over the page background. */
export async function drawLayers(page: Page): Promise<void> {
  await page.addStyleTag({ content: CSS });
  await page.evaluate((html) => {
    document.body.insertAdjacentHTML('beforeend', html);
  }, HTML);
}
