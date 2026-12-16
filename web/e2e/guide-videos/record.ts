// Product videos for itervox.dev: the real dashboard on Vite's dev server,
// every /api/v1/* call route-mocked (e2e/fixtures), driven by a short script
// with a visible cursor. Frames come from Chrome's screencast (crisp text,
// no lossy intermediate recording) and ffmpeg assembles them, with their real
// timing, into site/public/videos/<slug>.webm (AV1) and <slug>.mp4 (H.264)
// plus a poster image.
// Run with `make guide-videos` (see README.md in this directory).

import { execFileSync } from 'node:child_process';
import { mkdirSync, mkdtempSync, realpathSync, rmSync, writeFileSync } from 'node:fs';
import { createRequire } from 'node:module';
import { tmpdir } from 'node:os';
import { dirname, join, resolve } from 'node:path';
import { fileURLToPath } from 'node:url';
import { expect, test, type Locator, type Page } from '@playwright/test';
import { bootApp } from '../fixtures/commands';
import type { MockApiHandle } from '../fixtures/mockApi';
import type { Scenario } from '../fixtures/scenarios';

const here = dirname(fileURLToPath(import.meta.url));
const SITE = resolve(here, '../../../site');
const OUT = process.env.GUIDE_VIDEOS_DIR ?? resolve(SITE, 'public/videos');
/**
 * Frames are 1920×1200. Chrome's screencast captures at CSS-pixel size
 * whatever the device scale, so the window is 1920×1200 and the page's body
 * is zoomed 1.5×: the app lays out as on a 1280×800 screen, rendered at full
 * resolution. The cursor hangs off <html>, outside the zoom, so its
 * coordinates are window pixels like Playwright's.
 */
const VIEWPORT = { width: 1920, height: 1200 };
const ZOOM = 1.5;
/** How long the last frame stays on screen. */
const HOLD_LAST_S = 2.0;

export interface GuideVideo {
  /** File name: site/public/videos/<slug>.mp4 and <slug>-poster.webp. */
  slug: string;
  scenario: Scenario;
  route?: string;
  mocks?: (api: MockApiHandle) => void | Promise<void>;
  /** Wait for the first state; recording starts after it. */
  ready: (page: Page) => Promise<void>;
  /** The scripted walk-through. */
  script: (page: Page, d: Director) => Promise<void>;
  theme?: 'dark' | 'light';
}

// A cursor the viewer can follow: an arrow that glides to its target and a
// ripple on each click. Injected before load; not part of the app.
const CURSOR = `
(() => {
  const install = () => {
    if (document.getElementById('__vc')) return;
    const c = document.createElement('div');
    c.id = '__vc';
    c.innerHTML = '<svg width="36" height="36" viewBox="0 0 24 24"><path d="M4 2.5 L4 19 L8.6 14.8 L11.6 21.4 L14.4 20.2 L11.4 13.7 L17.6 13.4 Z" fill="#fff" stroke="#111" stroke-width="1.4" stroke-linejoin="round"/></svg>';
    Object.assign(c.style, { position: 'fixed', left: '0', top: '0', zIndex: '2147483647', pointerEvents: 'none',
      transform: 'translate(960px, 600px)', transition: 'transform 650ms cubic-bezier(.45,.05,.25,1)', filter: 'drop-shadow(0 2px 3px rgba(0,0,0,.45))' });
    document.documentElement.appendChild(c);
    window.__vcMove = (x, y) => { c.style.transform = 'translate(' + (x - 4) + 'px,' + (y - 2) + 'px)'; };
    window.__vcRipple = (x, y) => {
      const r = document.createElement('div');
      Object.assign(r.style, { position: 'fixed', left: (x - 18) + 'px', top: (y - 18) + 'px', width: '36px', height: '36px',
        borderRadius: '50%', border: '2px solid rgba(96,165,250,.9)', zIndex: '2147483646', pointerEvents: 'none',
        transform: 'scale(.3)', opacity: '1', transition: 'transform 450ms ease-out, opacity 450ms ease-out' });
      document.documentElement.appendChild(r);
      requestAnimationFrame(() => { r.style.transform = 'scale(1.4)'; r.style.opacity = '0'; });
      setTimeout(() => r.remove(), 500);
    };
  };
  if (document.readyState === 'loading') document.addEventListener('DOMContentLoaded', install); else install();
})();
`;

// The mocked event stream ends after its one snapshot frame, and the app
// then shows "Reconnecting…". A live daemon keeps it open: pass the mocked
// frame through, leave the stream open and repeat the frame every few
// seconds, as a daemon's snapshots keep the dashboard's watchdog quiet.
const HOLD_SSE = `
(() => {
  const orig = window.fetch.bind(window);
  window.fetch = async (input, init) => {
    const url = typeof input === 'string' ? input : input.url;
    if (!url.includes('/api/v1/events')) return orig(input, init);
    const res = await orig(input, init);
    const body = await res.text();
    const bytes = new TextEncoder().encode(body);
    let timer;
    const stream = new ReadableStream({
      start(c) { c.enqueue(bytes); timer = setInterval(() => c.enqueue(bytes), 4000); },
      cancel() { clearInterval(timer); },
    });
    return new Response(stream, { status: res.status, headers: res.headers });
  };
})();
`;

declare global {
  interface Window {
    __vcMove?: (x: number, y: number) => void;
    __vcRipple?: (x: number, y: number) => void;
  }
}

/** The script's verbs: everything moves the cursor first and leaves time to read. */
export class Director {
  constructor(
    private readonly page: Page,
    private readonly markPoster: () => void,
  ) {}

  pause(ms: number) {
    return this.page.waitForTimeout(ms);
  }

  /** Glide the cursor (and the real mouse, for hover states) to the centre of `target`. */
  async point(target: Locator) {
    await target.scrollIntoViewIfNeeded();
    const box = await target.boundingBox();
    if (!box) throw new Error('guide-videos: target not visible');
    const x = box.x + box.width / 2;
    const y = box.y + box.height / 2;
    await this.page.evaluate(([px, py]) => window.__vcMove?.(px, py), [x, y]);
    await this.page.mouse.move(x, y, { steps: 12 });
    await this.page.waitForTimeout(700);
    return { x, y };
  }

  async click(target: Locator, after = 900) {
    const { x, y } = await this.point(target);
    await this.page.evaluate(([px, py]) => window.__vcRipple?.(px, py), [x, y]);
    await this.page.mouse.click(x, y);
    await this.page.waitForTimeout(after);
  }

  /** Click into a field and type at a readable speed. */
  async type(target: Locator, text: string, after = 700) {
    await this.click(target, 250);
    await this.page.keyboard.type(text, { delay: 38 });
    await this.page.waitForTimeout(after);
  }

  /** Smoothly bring `target` into view (its top near the top third). */
  async scrollTo(target: Locator, after = 1100) {
    await target.evaluate((el) => el.scrollIntoView({ behavior: 'smooth', block: 'start' }));
    await this.page.waitForTimeout(after);
  }

  /** Scroll the page (or the scroll container under the cursor) by `dy` CSS px. */
  async wheel(dy: number, after = 900) {
    const steps = 12;
    for (let i = 0; i < steps; i++) {
      await this.page.mouse.wheel(0, dy / steps);
      await this.page.waitForTimeout(28);
    }
    await this.page.waitForTimeout(after);
  }

  /** Use the frame on screen now as the video's poster. */
  poster() {
    this.markPoster();
  }
}

type Sharp = (input: Buffer) => {
  webp: (o: { quality: number }) => { toBuffer: () => Promise<Buffer> };
};
function loadSharp(): Sharp {
  const req = createRequire(realpathSync(resolve(SITE, 'node_modules/astro/package.json')));
  return req('sharp') as Sharp;
}

interface Frame {
  data: Buffer;
  t: number;
}

async function encode(slug: string, frames: Frame[], posterAt: number) {
  if (frames.length < 2) throw new Error('guide-videos: no frames recorded');
  const dir = mkdtempSync(join(tmpdir(), `guide-video-${slug}-`));
  try {
    const lines: string[] = [];
    frames.forEach((f, i) => {
      const name = `f${String(i).padStart(5, '0')}.jpg`;
      writeFileSync(join(dir, name), f.data);
      const next = frames[i + 1];
      const dur = next ? Math.max(0.001, next.t - f.t) : HOLD_LAST_S;
      lines.push(`file '${name}'`, `duration ${dur.toFixed(4)}`);
    });
    // The concat demuxer ignores the last entry's duration unless the file
    // is listed again.
    lines.push(`file 'f${String(frames.length - 1).padStart(5, '0')}.jpg'`);
    writeFileSync(join(dir, 'list.txt'), lines.join('\n') + '\n');
    mkdirSync(OUT, { recursive: true });
    execFileSync(
      'ffmpeg',
      [
        '-y',
        '-loglevel',
        'error',
        '-f',
        'concat',
        '-safe',
        '0',
        '-i',
        join(dir, 'list.txt'),
        '-vf',
        'fps=30,scale=trunc(iw/2)*2:trunc(ih/2)*2,format=yuv420p',
        '-c:v',
        'libx264',
        '-preset',
        'slow',
        '-crf',
        '24',
        '-tune',
        'animation',
        '-movflags',
        '+faststart',
        '-an',
        join(OUT, `${slug}.mp4`),
      ],
      { stdio: 'inherit' },
    );
    // AV1 in WebM first (Chrome, Firefox, Safari 17+, and Chromium builds
    // without H.264), the H.264 MP4 as the fallback.
    execFileSync(
      'ffmpeg',
      [
        '-y',
        '-loglevel',
        'error',
        '-f',
        'concat',
        '-safe',
        '0',
        '-i',
        join(dir, 'list.txt'),
        '-vf',
        'fps=30,scale=trunc(iw/2)*2:trunc(ih/2)*2,format=yuv420p',
        '-c:v',
        'libsvtav1',
        '-preset',
        '6',
        '-crf',
        '38',
        '-g',
        '240',
        '-an',
        join(OUT, `${slug}.webm`),
      ],
      { stdio: 'inherit' },
    );
    const poster = frames[Math.min(Math.max(posterAt, 0), frames.length - 1)];
    const webp = await loadSharp()(poster.data).webp({ quality: 80 }).toBuffer();
    writeFileSync(join(OUT, `${slug}-poster.webp`), webp);
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
}

/** One test that records `video`. */
export function defineGuideVideo(video: GuideVideo): void {
  const theme = video.theme ?? 'dark';
  test(video.slug, async ({ page }) => {
    test.setTimeout(180_000);
    const errors: string[] = [];
    page.on('pageerror', (e) => errors.push(e.message));
    await page.setViewportSize(VIEWPORT);
    await page.addInitScript((t) => window.localStorage.setItem('theme', t), theme);
    await page.addInitScript(CURSOR);
    await page.addInitScript(HOLD_SSE);
    await page.emulateMedia({ colorScheme: theme });
    await bootApp(page, {
      scenario: video.scenario,
      route: video.route ?? '/',
      beforeNavigate: video.mocks,
    });
    await expect(page.locator('html')).toHaveAttribute('data-theme', theme);
    await page.addStyleTag({
      content: `.tsqd-parent-container{display:none!important} body{zoom:${String(ZOOM)}}`,
    });
    await video.ready(page);
    await page.evaluate(() => document.fonts.ready);
    await page.waitForTimeout(400);

    const cdp = await page.context().newCDPSession(page);
    const frames: Frame[] = [];
    cdp.on('Page.screencastFrame', (f) => {
      frames.push({
        data: Buffer.from(f.data, 'base64'),
        t: f.metadata.timestamp ?? Date.now() / 1000,
      });
      void cdp.send('Page.screencastFrameAck', { sessionId: f.sessionId }).catch(() => undefined);
    });
    await cdp.send('Page.startScreencast', {
      format: 'jpeg',
      quality: 90,
      maxWidth: VIEWPORT.width,
      maxHeight: VIEWPORT.height,
      everyNthFrame: 1,
    });
    // A first frame even when nothing moves.
    await page.evaluate(() => window.__vcMove?.(960, 600));
    await page.waitForTimeout(600);
    let posterAt = -1;
    await video.script(page, new Director(page, () => (posterAt = frames.length - 1)));
    await page.waitForTimeout(300);
    await cdp.send('Page.stopScreencast');
    await encode(video.slug, frames, posterAt < 0 ? frames.length - 1 : posterAt);
    expect(errors).toEqual([]);
  });
}
