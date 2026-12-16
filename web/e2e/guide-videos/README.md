# Site videos

The product videos on itervox.dev (`site/public/videos/<slug>.webm` and `.mp4`, each
with `<slug>-poster.webp`) are recorded here: the real dashboard on Vite's
dev server, every `/api/v1/*` call route-mocked with the Lane-2 and
guide-shot fixtures, driven by a short script. Nothing talks to a daemon, a
tracker or an agent CLI.

```bash
cd web && pnpm install --frozen-lockfile
cd ../site && pnpm install --frozen-lockfile   # sharp, for the poster
cd .. && make guide-videos                      # every video (needs ffmpeg with libsvtav1 and libx264)
make guide-videos VIDEO=dashboard               # one video (a spec file filter)
```

`PW_CHROMIUM_PATH=/path/to/chrome` launches that Chromium instead of the
one Playwright's pinned version downloads. `GUIDE_VIDEOS_DIR` writes
elsewhere. These specs run only through `playwright.videos.config.ts`; no CI
lane picks them up.

## How a video is made

`record.ts` boots the app, waits for the spec's `ready`, then starts
Chrome's screencast and runs the spec's `script` with a `Director`:
`point`, `click`, `type`, `scrollTo`, `wheel`, `pause` and `poster` (use the
frame on screen as the poster). Every action glides a visible cursor to its
target first and leaves time to read. ffmpeg assembles the frames with their
real timing into a 30 fps AV1 WebM and an H.264 MP4 fallback (no audio;
the MP4 with `+faststart`). ffmpeg needs libsvtav1 and libx264.

- Frames are 1920×1200: the screencast captures at CSS-pixel size, so the
  window is 1920×1200 and the page's body is zoomed 1.5× (the app lays out
  as on a 1280×800 screen).
- The mocked event stream is held open and its snapshot repeated, so the
  dashboard stays **Live** instead of reconnecting.
- A page error fails the recording.

## Add a video

1. **Fixture**: reuse a guide's (`../guide-shots/fixtures/<guide>.ts`) or add
   `fixtures/<slug>.ts`. Keep data generic: `DEMO-n` issues, `example.com`.
   Mock every route the script triggers, POSTs included: an unmocked call
   goes to the dev server's proxy and hangs.
2. **Spec**: `<slug>.spec.ts`, one `defineGuideVideo({ slug, scenario,
mocks, route, ready, script })` call. Keep it under a minute.
3. **Record**: `make guide-videos VIDEO=<slug>`, then watch it.
4. **Use** it on the site with `<GuideVideo name="<slug>" … />`
   (`site/src/components/GuideVideo.astro`).
