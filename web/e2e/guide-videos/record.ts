// Guide videos: one call per video spec turns a scripted flow into one test.
// The test boots the dashboard against the route-mocked API (e2e/fixtures,
// like guide-shots), in the dark theme at 1440×900 CSS px and device scale 2,
// records the page with the DevTools screencast (JPEG q92 frames, the
// technique of scripts/pipeline-guard-capture.mjs) while the script clicks
// and types at human pace, and encodes the frames with ffmpeg:
//
//   site/public/videos/<guide>/<slug>.mp4   H.264, yuv420p, faststart, 30 fps
//   site/public/videos/<guide>/<slug>.webp  poster (the frame `v.poster()` marks)
//   site/public/videos/<guide>/<slug>.gif   ≤ 900 px wide, for the README
//
// and updates the video's entry in site/public/videos/web.manifest.json.
// A video with `crew: true` is recorded a second time with crew mode on, as
// <slug>-crew.{mp4,webp} (no GIF), for the landing page's See it work.
// The caption bar, the pointer and the zoom are injected by this file into
// the page; the product's web code is not touched.
// Run with `make guide-videos` (see README.md in this directory).

import { spawnSync } from 'node:child_process';
import {
  existsSync,
  mkdirSync,
  readFileSync,
  realpathSync,
  rmSync,
  statSync,
  writeFileSync,
} from 'node:fs';
import { createRequire } from 'node:module';
import { dirname, relative, resolve } from 'node:path';
import { fileURLToPath } from 'node:url';
import { expect, test, type Locator, type Page } from '@playwright/test';
import { bootApp } from '../fixtures/commands';
import type { MockApiHandle } from '../fixtures/mockApi';
import type { Scenario } from '../fixtures/scenarios';

const here = dirname(fileURLToPath(import.meta.url));
const SITE = resolve(here, '../../../site');
const OUT = process.env.GUIDE_VIDEOS_DIR ?? resolve(SITE, 'public/videos');
const MANIFEST = resolve(OUT, 'web.manifest.json');
const FFMPEG = process.env.FFMPEG ?? 'ffmpeg';
const FFPROBE = process.env.FFPROBE ?? FFMPEG.replace(/ffmpeg$/, 'ffprobe');

/** Output limits (bytes). The encoder raises CRF / lowers the GIF rate to fit. */
const MP4_MAX = 6 * 1024 * 1024;
const GIF_MAX = 5 * 1024 * 1024;
const GIF_WIDTH = 900;
/** The mp4 is scaled from the 2880×1800 capture to this width. */
const MP4_WIDTH = 1920;

export interface GuideVideo {
  /** File name without extension, e.g. `create-an-automation`. */
  slug: string;
  /** Short title (manifest, GuideVideo title). */
  title: string;
  /** One-line caption (manifest). */
  caption: string;
  /** The docs page the video belongs to, e.g. `site/src/content/docs/guides/automations.mdx`. */
  targetGuide: string;
  /** The heading in that page the video sits under. */
  targetSection: string;
  /** Picked for the README (a GIF that links to the guide). */
  readme?: boolean;
  scenario: Scenario;
  /** App route, e.g. `/automations`. Default `/`. */
  route?: string;
  /** Extra route mocks, installed after the scenario's and before navigation. */
  mocks?: (api: MockApiHandle, page: Page) => void | Promise<void>;
  /** Wait for the first screen before recording starts. */
  ready?: (page: Page) => Promise<void>;
  /** The scripted flow. */
  play: (v: Director) => Promise<void>;
  /**
   * Window size in CSS px; default 1440×900. A phone (e.g. 390×844) is
   * encoded at its capture size (2×) rather than scaled up to 1920 wide,
   * and the caption bar wraps above the phone's bottom navigation.
   */
  viewport?: { width: number; height: number };
  /**
   * Also record the flow with crew mode on, as `<slug>-crew` (mp4 and
   * poster, no GIF): pixel people on the cards and rows, and the Floor in
   * place of the Running Sessions list, crew mode's default. The script
   * reads `v.crew` for its crew-only beats and finds a running issue with
   * `v.session(id)`, which works in either view.
   */
  crew?: boolean;
}

// --- the overlay -------------------------------------------------------------

// Lives on <html>, outside <body>, so the zoom (a transform on <body>) does
// not scale it.
const OVERLAY_CSS = `
#gv-caption, #gv-pointer, #gv-ripple { position: fixed; z-index: 2147483647; pointer-events: none; }
#gv-caption { left: 50%; bottom: 26px; transform: translateX(-50%); max-width: 1240px;
  padding: 12px 28px 14px; border-radius: 16px; background: rgba(6, 8, 13, 0.96);
  border: 1.5px solid rgba(255, 255, 255, 0.28); box-shadow: 0 14px 44px rgba(0, 0, 0, 0.6);
  color: #fff; text-align: center; font-family: Inter, ui-sans-serif, system-ui, sans-serif;
  transition: opacity 260ms ease, transform 260ms ease; white-space: nowrap; }
#gv-caption.gv-top { bottom: auto; top: 22px; }
#gv-caption.gv-hide { opacity: 0; transform: translateX(-50%) translateY(6px); }
#gv-caption .t { font-size: 30px; font-weight: 750; line-height: 1.22; letter-spacing: -0.005em; }
#gv-caption .s { margin-top: 3px; font-size: 19px; font-weight: 500; color: #dfe4ef; }
#gv-caption .s:empty { display: none; }
#gv-caption .n { display: inline-flex; align-items: center; justify-content: center;
  min-width: 34px; height: 34px; margin-right: 12px; padding: 0 8px; border-radius: 999px;
  background: #6d5dfc; color: #fff; font-size: 20px; font-weight: 800; vertical-align: 3px; }
#gv-caption .n:empty { display: none; }
#gv-pointer { left: 0; top: 0; width: 28px; height: 28px; margin: -3px 0 0 -5px;
  filter: drop-shadow(0 2px 3px rgba(0, 0, 0, 0.55)); will-change: transform; }
#gv-ripple { left: 0; top: 0; width: 44px; height: 44px; margin: -22px 0 0 -22px; border-radius: 999px;
  border: 3px solid rgba(140, 125, 255, 0.95); background: rgba(140, 125, 255, 0.25);
  opacity: 0; transform: scale(0.3); }
#gv-ripple.on { animation: gv-ripple 520ms ease-out; }
@keyframes gv-ripple { 0% { opacity: 1; transform: scale(0.3); } 100% { opacity: 0; transform: scale(1.5); } }
.gv-focus { outline: 3px solid rgba(140, 125, 255, 0.95) !important; outline-offset: 3px !important;
  border-radius: 10px; transition: outline-color 300ms; }
.tsqd-parent-container { display: none !important; }
@media (max-width: 600px) {
  #gv-caption { bottom: 104px; width: calc(100vw - 32px); max-width: none; padding: 8px 14px 10px;
    border-radius: 12px; white-space: normal; }
  #gv-caption .t { font-size: 19px; }
  #gv-caption .s { font-size: 13px; }
  #gv-caption .n { min-width: 24px; height: 24px; margin-right: 8px; padding: 0 6px; font-size: 14px;
    vertical-align: 2px; }
}
`;

const POINTER_SVG =
  '<svg viewBox="0 0 28 28" width="28" height="28" xmlns="http://www.w3.org/2000/svg">' +
  '<path d="M5 3 L5 22 L10 17.5 L13.5 25 L17 23.5 L13.6 16.2 L20 16.2 Z" fill="#fff" ' +
  'stroke="#0b0d14" stroke-width="1.6" stroke-linejoin="round"/></svg>';

async function ensureOverlay(page: Page): Promise<void> {
  await page.evaluate(
    ({ css, svg }) => {
      const root = document.documentElement;
      if (!document.getElementById('gv-style')) {
        const st = document.createElement('style');
        st.id = 'gv-style';
        st.textContent = css;
        document.head.appendChild(st);
      }
      if (!document.getElementById('gv-caption')) {
        const c = document.createElement('div');
        c.id = 'gv-caption';
        c.className = 'gv-hide';
        c.innerHTML =
          '<div class="t"><span class="n"></span><span class="tt"></span></div><div class="s"></div>';
        root.appendChild(c);
      }
      if (!document.getElementById('gv-pointer')) {
        const r = document.createElement('div');
        r.id = 'gv-ripple';
        root.appendChild(r);
        const p = document.createElement('div');
        p.id = 'gv-pointer';
        p.innerHTML = svg;
        p.style.transform = `translate(${String(innerWidth * 0.62)}px, ${String(innerHeight * 0.55)}px)`;
        p.dataset.x = String(innerWidth * 0.62);
        p.dataset.y = String(innerHeight * 0.55);
        root.appendChild(p);
      }
    },
    { css: OVERLAY_CSS, svg: POINTER_SVG },
  );
}

// --- a live event stream ----------------------------------------------------

// The shared SSE mock answers /api/v1/events with one snapshot and closes, so
// the dashboard shows "Reconnecting…" between reconnects. For a video the
// stream stays open: fetch() is wrapped in the page (test harness only) so
// /api/v1/events returns a stream that re-reads the mocked /api/v1/state
// every 700 ms and sends each changed snapshot, plus a keepalive. A video
// changes what the page shows by changing the mocked scenario.
export function liveEventStream(): void {
  const orig = window.fetch.bind(window);
  window.fetch = (input: RequestInfo | URL, init?: RequestInit) => {
    const url = typeof input === 'string' ? input : input instanceof URL ? input.href : input.url;
    if (!/\/api\/v1\/events(\?|$)/.test(url)) return orig(input, init);
    const stateUrl = url.replace(/\/events(\?.*)?$/, '/state');
    const signal = init?.signal;
    const enc = new TextEncoder();
    let last = '';
    let timer: number | undefined;
    const body = new ReadableStream<Uint8Array>({
      start(ctrl) {
        let ticks = 0;
        const push = async () => {
          try {
            const res = await orig(stateUrl, { headers: init?.headers });
            const text = await res.text();
            if (text !== last) {
              last = text;
              ctrl.enqueue(enc.encode(`event: snapshot\ndata: ${text}\n\n`));
            } else if (++ticks % 10 === 0) {
              ctrl.enqueue(enc.encode('event: keepalive\ndata: ok\n\n'));
            }
          } catch {
            // the page is going away
          }
        };
        void push();
        timer = window.setInterval(() => void push(), 700);
        signal?.addEventListener('abort', () => {
          window.clearInterval(timer);
          try {
            ctrl.close();
          } catch {
            // already closed
          }
        });
      },
      cancel() {
        window.clearInterval(timer);
      },
    });
    return Promise.resolve(
      new Response(body, { status: 200, headers: { 'Content-Type': 'text/event-stream' } }),
    );
  };
}

// --- the director ------------------------------------------------------------

export interface ClickOptions {
  /** Pause after the click (ms). Default 700. */
  after?: number;
  /** Where in the element to point: fractions of its box. Default centre. */
  at?: { x: number; y: number };
}

export class Director {
  private posterAt: number | null = null;
  private step = 0;
  constructor(
    readonly page: Page,
    readonly api: MockApiHandle,
    private readonly start: () => number,
    /** This recording has crew mode on (the `-crew` take of a `crew: true` video). */
    readonly crew = false,
  ) {}

  /**
   * A running issue in the live panel: its row in the Running Sessions
   * list or, in crew mode, its person on the Floor (the button under the
   * canvas, which opens the issue as the row's details button does).
   */
  session(identifier: string): Locator {
    if (!this.crew) return this.page.getByTestId(`running-row-${identifier}`);
    const id = identifier.replace(/[.*+?^${}()|[\]\\]/g, '\\$&');
    return this.page
      .getByRole('list', { name: 'On the floor' })
      .getByRole('button', { name: new RegExp(`^${id}\\b`) });
  }

  /** What opens a running issue's details from the live panel. */
  sessionOpener(identifier: string): Locator {
    return this.crew
      ? this.session(identifier)
      : this.page.getByRole('button', { name: `View details for ${identifier}` });
  }

  /** The live panel: the Running Sessions list, or in crew mode the Floor. */
  sessions(): Locator {
    return this.crew ? this.page.getByTestId('floor-view') : this.page.locator('#running-sessions');
  }

  /** Wait `ms` with the frame on screen. */
  async hold(ms: number): Promise<void> {
    await this.page.waitForTimeout(ms);
  }

  /**
   * Show a caption: `title` (numbered when `numbered`, the default) and an
   * optional second line. `top` moves the bar to the top of the frame, for
   * a beat whose subject sits at the bottom.
   */
  async say(
    title: string,
    sub = '',
    {
      numbered = true,
      top = false,
      hold = 0,
    }: { numbered?: boolean; top?: boolean; hold?: number } = {},
  ): Promise<void> {
    if (numbered) this.step += 1;
    const n = numbered ? String(this.step) : '';
    await ensureOverlay(this.page);
    await this.page.evaluate(() => document.getElementById('gv-caption')?.classList.add('gv-hide'));
    await this.page.waitForTimeout(240);
    await this.page.evaluate(
      ({ title, sub, n, top }) => {
        const c = document.getElementById('gv-caption');
        if (!c) return;
        c.querySelector('.n')!.textContent = n;
        c.querySelector('.tt')!.textContent = title;
        c.querySelector('.s')!.textContent = sub;
        c.classList.toggle('gv-top', top);
        c.classList.remove('gv-hide');
      },
      { title, sub, n, top },
    );
    await this.page.waitForTimeout(300 + hold);
  }

  /** Hide the caption bar. */
  async quiet(): Promise<void> {
    await this.page.evaluate(() => document.getElementById('gv-caption')?.classList.add('gv-hide'));
    await this.page.waitForTimeout(260);
  }

  /** Mark the current frame as the poster. */
  poster(): void {
    this.posterAt = this.start();
  }

  posterTime(): number | null {
    return this.posterAt;
  }

  /** Out of view (or under the caption bar): scroll `target` to the middle, smoothly. */
  async reveal(target: Locator): Promise<void> {
    await target.waitFor({ state: 'visible' });
    const moved = await target.evaluate((el) => {
      const r = el.getBoundingClientRect();
      if (r.top >= 70 && r.bottom <= innerHeight - 140) return false;
      el.scrollIntoView({ behavior: 'smooth', block: 'center' });
      return true;
    });
    if (moved) await this.page.waitForTimeout(900);
  }

  /** Glide the pointer onto `target` (scrolled into view first). */
  async point(target: Locator, at = { x: 0.5, y: 0.5 }): Promise<{ x: number; y: number }> {
    await ensureOverlay(this.page);
    await this.reveal(target);
    const box = await target.boundingBox();
    if (!box) throw new Error('guide-videos: the pointer target is not visible');
    const x = box.x + box.width * at.x;
    const y = box.y + box.height * at.y;
    const ms = await this.page.evaluate(
      ({ x, y }) => {
        const p = document.getElementById('gv-pointer');
        if (!p) return 0;
        const dx = x - Number(p.dataset.x);
        const dy = y - Number(p.dataset.y);
        const d = Math.hypot(dx, dy);
        const ms = Math.round(Math.min(1000, Math.max(380, 260 + d * 0.75)));
        p.style.transition = `transform ${String(ms)}ms cubic-bezier(0.45, 0, 0.2, 1)`;
        p.style.transform = `translate(${String(x)}px, ${String(y)}px)`;
        p.dataset.x = String(x);
        p.dataset.y = String(y);
        return ms;
      },
      { x, y },
    );
    await this.page.mouse.move(x, y, { steps: 4 });
    await this.page.waitForTimeout(ms + 120);
    return { x, y };
  }

  private async ripple(x: number, y: number): Promise<void> {
    await this.page.evaluate(
      ({ x, y }) => {
        const r = document.getElementById('gv-ripple');
        if (!r) return;
        r.style.left = `${String(x)}px`;
        r.style.top = `${String(y)}px`;
        r.classList.remove('on');
        void r.offsetWidth;
        r.classList.add('on');
      },
      { x, y },
    );
  }

  /** Point at `target` and click it. */
  async click(target: Locator, { after = 700, at }: ClickOptions = {}): Promise<void> {
    const { x, y } = await this.point(target, at);
    await this.ripple(x, y);
    await this.page.waitForTimeout(120);
    await target.click();
    await this.page.waitForTimeout(after);
  }

  /** Click `target` and type `text` at a human pace. */
  async type(
    target: Locator,
    text: string,
    {
      delay = 55,
      after = 500,
      click = true,
    }: { delay?: number; after?: number; click?: boolean } = {},
  ): Promise<void> {
    if (click) await this.click(target, { after: 250 });
    await target.pressSequentially(text, { delay });
    await this.page.waitForTimeout(after);
  }

  /** Point at a native <select> and pick an option (the OS menu is not drawn). */
  async select(target: Locator, label: string, { after = 700 } = {}): Promise<void> {
    const { x, y } = await this.point(target);
    await this.ripple(x, y);
    await this.page.waitForTimeout(200);
    await target.evaluate((el) => el.classList.add('gv-focus'));
    await this.page.waitForTimeout(350);
    await target.selectOption({ label });
    await this.page.waitForTimeout(450);
    await target.evaluate((el) => el.classList.remove('gv-focus'));
    await this.page.waitForTimeout(after);
  }

  /** Outline `target` for `ms`. */
  async highlight(target: Locator, ms = 1600): Promise<void> {
    await this.reveal(target);
    await target.evaluate((el) => el.classList.add('gv-focus'));
    await this.page.waitForTimeout(ms);
    await target.evaluate((el) => el.classList.remove('gv-focus'));
  }

  /** Scroll the nearest scrollable ancestor of `target` so it sits near the top. */
  async scrollTo(target: Locator, { block = 'start' as ScrollLogicalPosition, after = 600 } = {}) {
    await target.evaluate((el, block) => {
      el.scrollIntoView({ behavior: 'smooth', block });
    }, block);
    await this.page.waitForTimeout(after + 500);
  }

  /**
   * Not inside a React Flow diagram's panel: the scale makes it re-measure
   * itself without end.
   * Smoothly zoom the page so `target` fills about 70% of the frame,
   * clamped to [min, max]. Text is re-rasterised, so it stays sharp.
   */
  async zoom(target: Locator, { min = 1.25, max = 1.8, ms = 750 } = {}): Promise<void> {
    await this.reveal(target);
    await target.evaluate(
      (el, { min, max, ms }) => {
        // Inside an open dialog the dialog itself is scaled; elsewhere <body>.
        const host = (el.closest('[role="dialog"]') as HTMLElement | null) ?? document.body;
        const box = el.getBoundingClientRect();
        const er = host.getBoundingClientRect();
        const vw = innerWidth;
        const vh = innerHeight - 120; // keep the caption bar clear
        const s = Math.min(
          max,
          Math.max(min, Math.min((0.72 * vw) / box.width, (0.72 * vh) / box.height)),
        );
        const cx = box.x + box.width / 2;
        const cy = box.y + box.height / 2;
        // The point p moves to er.left + tx + s * (p - er.left).
        let tx = vw / 2 - er.left - s * (cx - er.left);
        let ty = vh / 2 - er.top - s * (cy - er.top);
        if (host === document.body) {
          tx = Math.min(0, Math.max(innerWidth - s * innerWidth, tx));
          ty = Math.min(0, Math.max(innerHeight - s * innerHeight, ty));
        }
        // The individual translate/scale properties compose with (and are not
        // overridden by) a transform the app animates on the same element.
        // <body> takes a transform. A dialog takes the individual translate
        // and scale properties, which compose with (and are not overridden
        // by) the slide-in animation the app runs on its transform.
        const ease = `${String(ms)}ms cubic-bezier(0.4, 0, 0.2, 1)`;
        host.dataset.gvZoomed = host === document.body ? 'transform' : 'scale';
        host.style.transformOrigin = '0 0';
        if (host === document.body) {
          host.style.transition = `transform ${ease}`;
          host.style.transform = `translate(${String(tx)}px, ${String(ty)}px) scale(${String(s)})`;
        } else {
          host.style.transition = `translate ${ease}, scale ${ease}`;
          host.style.translate = `${String(tx)}px ${String(ty)}px`;
          host.style.scale = String(s);
        }
        const p = document.getElementById('gv-pointer');
        if (p) p.style.opacity = '0';
      },
      { min, max, ms },
    );
    await this.page.waitForTimeout(ms + 100);
  }

  async unzoom({ ms = 650 } = {}): Promise<void> {
    await this.page.evaluate((ms) => {
      for (const el of document.querySelectorAll<HTMLElement>('[data-gv-zoomed]')) {
        const ease = `${String(ms)}ms cubic-bezier(0.4, 0, 0.2, 1)`;
        if (el.dataset.gvZoomed === 'transform') {
          el.style.transition = `transform ${ease}`;
          el.style.transform = 'translate(0px, 0px) scale(1)';
        } else {
          el.style.transition = `translate ${ease}, scale ${ease}`;
          el.style.translate = '0px 0px';
          el.style.scale = '1';
        }
      }
    }, ms);
    await this.page.waitForTimeout(ms + 80);
    await this.page.evaluate(() => {
      for (const el of document.querySelectorAll<HTMLElement>('[data-gv-zoomed]')) {
        el.style.translate = '';
        el.style.scale = '';
        el.style.transform = '';
        el.style.transition = '';
        el.style.transformOrigin = '';
        delete el.dataset.gvZoomed;
      }
      const p = document.getElementById('gv-pointer');
      if (p) p.style.opacity = '1';
    });
  }
}

// --- recording and encoding ----------------------------------------------------

interface Frame {
  file: string;
  t: number;
}

function ffmpeg(args: string[]): void {
  const r = spawnSync(FFMPEG, ['-y', '-loglevel', 'error', ...args], { stdio: 'inherit' });
  if (r.status !== 0) throw new Error(`guide-videos: ffmpeg failed (${args.join(' ')})`);
}

function probeDuration(file: string): number {
  const r = spawnSync(
    FFPROBE,
    ['-v', 'error', '-show_entries', 'format=duration', '-of', 'default=nw=1:nk=1', file],
    { encoding: 'utf8' },
  );
  return Math.round(Number(r.stdout.trim()) * 10) / 10;
}

function encodeMp4(
  dir: string,
  frames: Frame[],
  end: number,
  mp4: string,
  width = MP4_WIDTH,
): void {
  const lines = ['ffconcat version 1.0'];
  frames.forEach((f, i) => {
    const nextT = i + 1 < frames.length ? frames[i + 1].t : end;
    const d = Math.min(Math.max(nextT - f.t, 0.001), 30);
    lines.push(`file '${f.file}'`, `duration ${d.toFixed(4)}`);
  });
  lines.push(`file '${frames[frames.length - 1].file}'`);
  const list = resolve(dir, 'frames.ffconcat');
  writeFileSync(list, lines.join('\n') + '\n');
  for (const crf of [20, 23, 26, 29, 32]) {
    ffmpeg([
      '-f',
      'concat',
      '-safe',
      '0',
      '-i',
      list,
      '-vf',
      `scale=${String(width)}:-2:flags=lanczos:in_range=pc:out_range=tv,fps=30,format=yuv420p`,
      '-r',
      '30',
      '-pix_fmt',
      'yuv420p',
      '-color_range',
      'tv',
      '-c:v',
      'libx264',
      '-preset',
      'slow',
      '-crf',
      String(crf),
      '-tune',
      'stillimage',
      '-movflags',
      '+faststart',
      '-an',
      mp4,
    ]);
    if (statSync(mp4).size <= MP4_MAX) return;
  }
}

function encodeGif(mp4: string, gif: string): void {
  // Lower the frame rate, then the width, until the GIF fits.
  for (const [fps, width] of [
    [10, GIF_WIDTH],
    [8, GIF_WIDTH],
    [6, GIF_WIDTH],
    [6, 800],
    [5, 720],
  ] as const) {
    ffmpeg([
      '-i',
      mp4,
      '-vf',
      `fps=${String(fps)},scale=${String(width)}:-2:flags=lanczos,split[a][b];` +
        '[a]palettegen=max_colors=160:stats_mode=diff[p];' +
        '[b][p]paletteuse=dither=bayer:bayer_scale=4:diff_mode=rectangle',
      gif,
    ]);
    if (statSync(gif).size <= GIF_MAX) return;
  }
}

type Sharp = (input: Buffer) => {
  webp: (o: { quality: number }) => { toBuffer: () => Promise<Buffer> };
};
function loadSharp(): Sharp {
  try {
    const req = createRequire(realpathSync(resolve(SITE, 'node_modules/astro/package.json')));
    return req('sharp') as Sharp;
  } catch {
    throw new Error(
      'guide-videos: sharp not found; run `cd site && pnpm install --frozen-lockfile`',
    );
  }
}

interface ManifestEntry {
  slug: string;
  /** No GIF for a crew-mode take: the README links the plain one. */
  files: { mp4: string; poster: string; gif?: string };
  /** The crew-mode take of the video whose slug drops the `-crew`. */
  crew?: boolean;
  title: string;
  caption: string;
  targetGuide: string;
  targetSection: string;
  readme: boolean;
  durationSec: number;
}

function updateManifest(entry: ManifestEntry): void {
  const list: ManifestEntry[] = existsSync(MANIFEST)
    ? (JSON.parse(readFileSync(MANIFEST, 'utf8')) as ManifestEntry[])
    : [];
  const next = [...list.filter((e) => e.slug !== entry.slug), entry].sort((a, b) =>
    a.slug.localeCompare(b.slug),
  );
  writeFileSync(MANIFEST, JSON.stringify(next, null, 2) + '\n');
}

/**
 * One test that records `video` for `guide` (the guide's file name, e.g.
 * `automations`), and with `crew: true` a second test for its crew-mode take.
 */
export function defineGuideVideo(guide: string, video: GuideVideo): void {
  recordTake(guide, video, false);
  if (video.crew) recordTake(guide, video, true);
}

function recordTake(guide: string, video: GuideVideo, crew: boolean): void {
  const slug = crew ? `${video.slug}-crew` : video.slug;
  test(`${guide}/${slug}`, async ({ page }, testInfo) => {
    test.setTimeout(240_000);
    const errors: string[] = [];
    page.on('pageerror', (e) => errors.push(e.message));
    // A route the fixtures do not mock answers 599 (mockApi); name it, so the
    // video's fixture can add it.
    page.on('response', (r) => {
      if (r.status() === 599) console.warn(`guide-videos: unmocked ${new URL(r.url()).pathname}`);
    });
    if (video.viewport) await page.setViewportSize(video.viewport);
    await page.addInitScript(() => window.localStorage.setItem('theme', 'dark'));
    // Crew mode is a per-viewer preference kept in localStorage (uiStore);
    // its live panel then defaults to the Floor.
    if (crew) await page.addInitScript(() => window.localStorage.setItem('itervox.crewMode', '1'));
    await page.addInitScript(liveEventStream);
    // The dev server's TanStack Query devtools button, hidden on every page
    // load (a full navigation drops the overlay's own style until the next
    // caption).
    await page.addInitScript(() => {
      document.addEventListener('DOMContentLoaded', () => {
        const st = document.createElement('style');
        st.textContent = '.tsqd-parent-container{display:none!important}';
        document.head.appendChild(st);
      });
    });
    await page.emulateMedia({ colorScheme: 'dark' });
    const { api } = await bootApp(page, {
      scenario: video.scenario,
      route: video.route ?? '/',
      beforeNavigate: (api) => video.mocks?.(api, page),
    });
    await expect(page.locator('html')).toHaveAttribute('data-theme', 'dark');
    await video.ready?.(page);
    await page.evaluate(() => document.fonts.ready);
    await ensureOverlay(page);
    await page.waitForTimeout(500);

    // DevTools screencast: one JPEG per painted frame, with its timestamp.
    const dir = testInfo.outputPath('frames');
    mkdirSync(dir, { recursive: true });
    const frames: Frame[] = [];
    const cdp = await page.context().newCDPSession(page);
    cdp.on('Page.screencastFrame', (f) => {
      const file = resolve(dir, `f${String(frames.length).padStart(6, '0')}.jpg`);
      writeFileSync(file, Buffer.from(f.data, 'base64'));
      frames.push({ file, t: f.metadata.timestamp ?? Date.now() / 1000 });
      cdp.send('Page.screencastFrameAck', { sessionId: f.sessionId }).catch(() => undefined);
    });
    await cdp.send('Page.startScreencast', {
      format: 'jpeg',
      quality: 92,
      maxWidth: 2880,
      maxHeight: 1800,
      everyNthFrame: 1,
    });
    const director = new Director(page, api, () => Date.now() / 1000, crew);
    await page.waitForTimeout(400);
    await video.play(director);
    await page.waitForTimeout(600);
    const end = Date.now() / 1000;
    await cdp.send('Page.stopScreencast').catch(() => undefined);
    expect(errors).toEqual([]);
    expect(frames.length).toBeGreaterThan(10);

    const outDir = resolve(OUT, guide);
    mkdirSync(outDir, { recursive: true });
    const mp4 = resolve(outDir, `${slug}.mp4`);
    const gif = resolve(outDir, `${slug}.gif`);
    const webp = resolve(outDir, `${slug}.webp`);
    encodeMp4(dir, frames, end, mp4, Math.min(MP4_WIDTH, (video.viewport?.width ?? 1440) * 2));
    if (!crew) encodeGif(mp4, gif);
    // The poster is the mp4's frame at the time `v.poster()` marked (default: 1 s before the end).
    const marked = director.posterTime() ?? end - 1.5;
    const at = Math.max(0, marked - frames[0].t);
    const posterPng = resolve(dir, 'poster.png');
    ffmpeg(['-ss', at.toFixed(2), '-i', mp4, '-frames:v', '1', posterPng]);
    writeFileSync(
      webp,
      await loadSharp()(readFileSync(posterPng)).webp({ quality: 82 }).toBuffer(),
    );
    rmSync(dir, { recursive: true, force: true });

    const rel = (p: string) => '/' + relative(resolve(SITE, 'public'), p);
    updateManifest({
      slug: `${guide}/${slug}`,
      files: crew
        ? { mp4: rel(mp4), poster: rel(webp) }
        : { mp4: rel(mp4), poster: rel(webp), gif: rel(gif) },
      ...(crew ? { crew: true } : {}),
      title: video.title,
      caption: video.caption,
      targetGuide: video.targetGuide,
      targetSection: video.targetSection,
      readme: crew ? false : (video.readme ?? false),
      durationSec: probeDuration(mp4),
    });
  });
}
