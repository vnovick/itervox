# Guide videos

Short how-to videos for the docs guides and the README: the real dashboard on
Vite's dev server, every `/api/v1/*` call route-mocked (the Lane-2 fixtures in
`e2e/fixtures/`, like [guide-shots](../guide-shots/README.md)), played by a
script that clicks and types at a human pace, with a caption bar per step.
Nothing talks to a daemon, a tracker or an agent CLI.

```bash
cd web && pnpm install --frozen-lockfile
cd ../site && pnpm install --frozen-lockfile   # sharp, for the WebP poster
cd .. && make guide-videos                      # every video (~5 min)
make guide-videos VIDEO=automations             # one spec file
```

Needs `ffmpeg` with libx264 on `PATH` (`FFMPEG=/path/to/ffmpeg` otherwise).
`PW_CHROMIUM_PATH=/path/to/chrome-headless-shell` launches that Chromium
instead of the one Playwright's pinned version downloads. `GUIDE_VIDEOS_DIR`
writes elsewhere. These specs run only through
`playwright.guide-videos.config.ts` (one worker); no CI lane picks them up.

## Output

For each video, in `site/public/videos/<guide>/`:

| File          | What                                                                                                                                                           |
| ------------- | -------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `<slug>.mp4`  | H.264, yuv420p, faststart, 30 fps, 1920×1200 (scaled from the 2880×1800 capture), ≤ 6 MB (the CRF rises until it fits)                                         |
| `<slug>.webp` | The poster: the frame the script marks with `v.poster()` (default: the end)                                                                                    |
| `<slug>.gif`  | For the README, ≤ 900 px wide, ≤ 5 MB (palettegen; the frame rate drops until it fits). The README cannot play a repo mp4 inline, so link the GIF to the guide |

and the video's entry in `site/public/videos/web.manifest.json` (slug, files,
title, caption, target guide and section, `readme`, duration). Commit them
with the spec.

A video with `crew: true` is recorded twice: as above, and with crew mode on
as `<slug>-crew.mp4` and `<slug>-crew.webp` (no GIF; its manifest entry has
`"crew": true`). Crew mode shows the pixel people and puts the Floor where
the Running Sessions list was, so the script reads `v.crew` for its
crew-only beats and finds a running issue with `v.session(id)` (its row, or
its person's button under the Floor), `v.sessionOpener(id)` and
`v.sessions()`, which work in either take. Both takes run in one process,
so the spec's `mocks` must start the take over: `live.restart()` before
`live.install(api)`, and any variable the script changes set back. The
landing page's See it work shows the crew take first and the plain one
under its Dashboard switch.
`make guide-videos VIDEO=new-task` records both; add `-g 'crew$'` to the
`pnpm guide-videos` command line for the crew take alone.

## How a video is recorded

`record.ts` boots the app in the dark theme at 1440×900 CSS px, device scale
2, and records it with the DevTools screencast (one JPEG per painted frame,
quality 92), which ffmpeg encodes at a constant 30 fps from the frames' own
timestamps. The caption bar, the pointer, the click ripple, the outline and
the zoom are injected into the page by `record.ts` (on `<html>`, outside the
app); the product's web code is not touched. `/api/v1/events` is kept open
for the whole video (a `fetch` wrapper in the page re-reads the mocked
`/api/v1/state`), so the dashboard shows Live and picks up a change to the
scenario within a second.

## Add a video

1. **Fixture**: start from `fixtures/studio.ts` (the `acme/shop` project,
   DEMO-n issues, profiles, running sessions) and `fixtures/issue.ts` (the
   issue detail's run context, diff, lanes and evidence). Keep data generic:
   `DEMO-n` issues, `example.com` / `acme/shop`, no token-shaped strings, no
   real names, emails or home paths.
2. **Spec**: `<guide>.spec.ts`, one call:
   ```ts
   const live = new Live({ snapshot: studioSnapshot(), issues: ISSUES, logs: {} });
   defineGuideVideo('my-guide', {
     slug: 'do-the-thing', title: 'Do the thing', caption: 'One line.',
     targetGuide: 'site/src/content/docs/guides/my-guide.mdx', targetSection: 'Dashboard',
     readme: false, scenario: live.scenario, route: '/',
     mocks: (api) => live.install(api),          // + api.override(...) for mutations
     ready: (p) => expect(p.getByText('…')).toBeVisible(),
     play: async (v) => {
       await v.say('Step title', 'second line');  // numbered caption
       await v.click(p.getByRole('button', { name: 'Add' }));
       await v.type(locator, 'text');            // human-paced typing
       await v.select(selectLocator, 'Option');  // native <select>
       live.snapshot({ running: [...] });        // the daemon's next update
       await v.zoom(locator); v.poster(); await v.hold(3000); await v.unzoom();
     },
   });
   ```
   A mutation the app sends (PUT, POST) answers `{ok: true}` unless an
   override changes the scenario first. A page error fails the video; an
   unmocked GET is logged as `guide-videos: unmocked /api/v1/...`.
   Do not `zoom` while a React Flow diagram (the Lanes view, Deps) is on
   screen: scaling its panel makes it re-measure without end; use
   `highlight`.
3. **Record**: `make guide-videos VIDEO=my-guide`, then watch it, or pull a
   few frames: `ffmpeg -ss 12 -i site/public/videos/my-guide/do-the-thing.mp4 -frames:v 1 /tmp/f.png`.
4. **Use** in the guide's MDX:

   ```mdx
   import GuideVideo from '../../../components/GuideVideo.astro';

   <GuideVideo name="my-guide/do-the-thing" title="Do the thing" caption="…" />
   ```

   A missing mp4 or poster fails `pnpm build`. In the README, link the GIF:
   `[![Do the thing](site/public/videos/my-guide/do-the-thing.gif)](https://itervox.dev/guides/my-guide/)`.
