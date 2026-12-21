#!/usr/bin/env node
// Records the "how it works" story (src/components/landing/storyDemo.ts) as
// a video people can post: one full loop of /how-it-works/?capture at
// 1280x720, from the DevTools screencast, encoded with ffmpeg like the
// guide videos (web/e2e/guide-videos/record.ts):
//
//   public/videos/how-it-works.mp4   H.264, 30 fps (the site's "Download it as a video")
//   public/videos/how-it-works.webp  the poster, at the help desk question
//   public/videos/how-it-works.gif   2x speed, 640 px, under 5 MB: for READMEs and chats
//
// Usage, from the repository root:
//   pnpm -C site build && pnpm -C site preview &      # serves on :4321
//   node site/scripts/record-story.mjs [url]
// Needs ffmpeg (libx264), and Playwright from web/ (cd web && pnpm install);
// PW_CHROMIUM_PATH launches another Chromium. Nothing here talks to a
// tracker, an agent or the network beyond the local page.

import { createRequire } from "node:module";
import {
  mkdtempSync,
  realpathSync,
  rmSync,
  statSync,
  writeFileSync,
} from "node:fs";
import { tmpdir } from "node:os";
import { dirname, join, resolve } from "node:path";
import { fileURLToPath } from "node:url";
import { spawnSync } from "node:child_process";

const SITE = resolve(dirname(fileURLToPath(import.meta.url)), "..");
const ROOT = resolve(SITE, "..");
const OUT = join(SITE, "public", "videos");
const url = new URL(process.argv[2] ?? "http://127.0.0.1:4321/how-it-works/");
url.searchParams.set("capture", "1");
const FFMPEG = process.env.FFMPEG ?? "ffmpeg";
const W = 1280;
const H = 720;
const MP4_MAX = 12 * 1024 * 1024;
const GIF_MAX = 5 * 1024 * 1024;

const webRequire = createRequire(join(ROOT, "web", "package.json"));
const { chromium } = webRequire("@playwright/test");
// sharp comes with Astro (pnpm keeps it beside astro's real directory).
const sharp = createRequire(
  realpathSync(join(SITE, "node_modules", "astro", "package.json")),
)("sharp");

function ffmpeg(args) {
  const r = spawnSync(
    FFMPEG,
    ["-hide_banner", "-loglevel", "error", "-y", ...args],
    { stdio: "inherit" },
  );
  if (r.status !== 0)
    throw new Error(`record-story: ffmpeg failed (${args.join(" ")})`);
}

const dir = mkdtempSync(join(tmpdir(), "itervox-story-"));
const browser = await chromium.launch(
  process.env.PW_CHROMIUM_PATH
    ? { executablePath: process.env.PW_CHROMIUM_PATH }
    : {},
);
try {
  const page = await browser.newPage({
    viewport: { width: W, height: H },
    deviceScaleFactor: 1,
    colorScheme: "dark",
  });
  await page.addInitScript(() => {
    try {
      localStorage.setItem("starlight-theme", "dark");
    } catch {}
  });
  // Only the local page: fonts fall back to the system's (the page names them).
  await page.route(/^https?:\/\//, (r) =>
    r.request().url().startsWith(url.origin) ? r.continue() : r.abort(),
  );
  await page.goto(url.href, { waitUntil: "load" });
  await page.waitForFunction(() => Boolean(window.__story), null, {
    timeout: 15000,
  });
  const steps = await page.evaluate(
    () => document.querySelectorAll("[data-step]").length,
  );
  if (!steps) throw new Error("record-story: the page has no story steps");

  // Frames with their times, as the DevTools screencast delivers them.
  const cdp = await page.context().newCDPSession(page);
  const frames = [];
  let n = 0;
  cdp.on("Page.screencastFrame", async ({ data, metadata, sessionId }) => {
    const file = join(dir, `f${String(n++).padStart(5, "0")}.jpg`);
    writeFileSync(file, Buffer.from(data, "base64"));
    frames.push({ file, t: metadata.timestamp });
    await cdp.send("Page.screencastFrameAck", { sessionId }).catch(() => {});
  });
  await page.evaluate(() => window.__story.goTo(0));
  await page.evaluate(() => window.__story.play());
  await cdp.send("Page.startScreencast", {
    format: "jpeg",
    quality: 95,
    maxWidth: W,
    maxHeight: H,
    everyNthFrame: 1,
  });
  const total = await page.evaluate(() => window.__storyMs);
  await page.waitForTimeout(total + 600);
  await cdp.send("Page.stopScreencast");
  if (frames.length < 100)
    throw new Error(`record-story: only ${frames.length} frames`);
  const t0 = frames[0].t;
  const end = frames[frames.length - 1].t - t0 + 0.04;
  const fps = (frames.length / end).toFixed(1);
  console.log(
    `record-story: ${frames.length} frames over ${end.toFixed(1)} s (${fps} fps)`,
  );

  // MP4: the frames at their own times, resampled to 30 fps.
  const lines = ["ffconcat version 1.0"];
  frames.forEach((f, i) => {
    const next = i + 1 < frames.length ? frames[i + 1].t - t0 : end;
    lines.push(
      `file '${f.file}'`,
      `duration ${Math.max(next - (f.t - t0), 0.001).toFixed(4)}`,
    );
  });
  lines.push(`file '${frames[frames.length - 1].file}'`);
  const list = join(dir, "frames.ffconcat");
  writeFileSync(list, lines.join("\n") + "\n");
  const mp4 = join(OUT, "how-it-works.mp4");
  for (const crf of [20, 23, 26, 29]) {
    ffmpeg([
      "-f",
      "concat",
      "-safe",
      "0",
      "-i",
      list,
      "-vf",
      `scale=${W}:-2:flags=neighbor:in_range=pc:out_range=tv,fps=30,format=yuv420p`,
      "-r",
      "30",
      "-pix_fmt",
      "yuv420p",
      "-color_range",
      "tv",
      "-c:v",
      "libx264",
      "-preset",
      "slow",
      "-crf",
      String(crf),
      "-tune",
      "animation",
      "-movflags",
      "+faststart",
      "-an",
      mp4,
    ]);
    if (statSync(mp4).size <= MP4_MAX) break;
  }

  // Poster: the question at the help desk (step 8), as WebP.
  const at = await page.evaluate(() => window.__storyPosterAt);
  const posterPng = join(dir, "poster.png");
  ffmpeg(["-ss", String(at), "-i", mp4, "-frames:v", "1", posterPng]);
  await sharp(posterPng)
    .webp({ quality: 88 })
    .toFile(join(OUT, "how-it-works.webp"));

  // GIF: 2x speed; lower the frame rate, the colours, then the width, until
  // it fits (the city's twinkling sky changes every frame, which GIF stores badly).
  const gif = join(OUT, "how-it-works.gif");
  for (const [rate, width, colours] of [
    [6, 640, 64],
    [5, 640, 48],
    [5, 560, 48],
  ]) {
    ffmpeg([
      "-i",
      mp4,
      "-vf",
      `setpts=PTS/2,fps=${rate},scale=${width}:-2:flags=lanczos,split[a][b];` +
        `[a]palettegen=max_colors=${colours}:stats_mode=diff[p];` +
        "[b][p]paletteuse=dither=none:diff_mode=rectangle",
      "-loop",
      "0",
      gif,
    ]);
    if (statSync(gif).size <= GIF_MAX) break;
  }
  for (const f of [mp4, join(OUT, "how-it-works.webp"), gif]) {
    console.log(
      `record-story: ${f.replace(ROOT + "/", "")} ${(statSync(f).size / 1024 / 1024).toFixed(2)} MB`,
    );
  }
} finally {
  await browser.close();
  rmSync(dir, { recursive: true, force: true });
}
