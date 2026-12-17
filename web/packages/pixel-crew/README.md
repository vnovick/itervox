# @itervox/pixel-crew

Pixel people for agent dashboards, and the office they work in.

- **A face per profile.** The same profile name always gives the same person
  (hair, skin, shirt, beard). An unnamed profile (`default` or empty) lets the
  work item pick the face, so a board of unnamed issues is not one face.
- **A visor per backend.** Claude, Codex, OpenCode, Cursor and omp each have a
  visor colour (`VISOR`); anything else gets a default.
- **A pose and bubble per state** (`CREW_STATES`). What a working agent is
  doing: `searching` (reading), `editing`, `command` (running one),
  `delegating` (to sub-agents) and `thinking` between tool calls, with
  `running` for work whose activity is not known. Then `reviewing`,
  `planning`, `input`, `approval`, `plan`, `queued`, `retrying`, `paused`,
  `failed`, `done` and `idle`. A bubble shows what the host says the agent
  is doing and never cycles through others; only `thinking` blinks.
- **Sub-agents as holograms.** Give a seated agent `helpers` (up to 3) and
  that many small holograms of it stand at its desk (`helperSprite`,
  `drawHelper`).
- **The Floor.** A night office with rooms, desks, doors, a hallway and an
  elevator. People walk through the doors when their state changes, and
  wait, pace and fetch drinks while they wait. Landscape on wide screens,
  portrait (rooms stacked, a hallway down the side) on phones.

No image files and no runtime dependencies: everything is drawn in code on
canvas. React bindings are optional (`@itervox/pixel-crew/react`).

## Use it

```tsx
import { PixelAgent, Floor } from '@itervox/pixel-crew/react';

<PixelAgent profile="reviewer" backend="codex" state="reviewing" identifier="ENG-42" />

<Floor
  input={{
    slots: 4,
    local: [
      { identifier: 'ENG-42', profile: 'reviewer', backend: 'codex', state: 'reviewing' },
      { identifier: 'ENG-43', profile: 'lead', backend: 'claude', state: 'delegating', helpers: 2 },
    ],
    remote: [{ host: 'gpu-1', agents: [] }],
    help: [{ identifier: 'ENG-7', profile: 'default', backend: 'claude', state: 'input' }],
    lobby: [{ identifier: 'ENG-9', profile: 'default', backend: 'claude', state: 'retrying' }],
  }}
  onSelect={(id) => open(id)}
/>
```

Without React, animate any canvas:

```ts
import { animateAgent, crewIdentity } from '@itervox/pixel-crew';

const handle = animateAgent(canvas, {
  identity: crewIdentity('reviewer', 'codex'),
  state: 'reviewing',
  bubble: true,
});
// later: handle.update({...}); handle.dispose();
```

`computeFloorLayout`, the motion functions (`newMotion`, `retarget`,
`step`) and `drawBackground` / `drawForeground` / `drawScene` are exported
for hosts that run their own canvas loop.

## Fast by design

| Technique | Where |
| --- | --- |
| **Sprite atlas.** Each (look, state, frame) becomes a 30×24 bitmap once, then is only copied with `drawImage` and scaled by nearest neighbour. Frames with identical pixels share one bitmap; the cache is bounded. | `atlas.ts` |
| **One clock.** Every avatar and floor on the page shares one timer: a 400 ms interval while only avatars listen (no per-frame wake-ups), `requestAnimationFrame` capped at 30 fps while a floor is on screen. It stops when nobody listens, while the page is hidden, and under `prefers-reduced-motion`. | `clock.ts` |
| **No React render per tick.** `PixelAgent` registers its canvas with the animator, which redraws it directly: only while it is on screen (one shared `IntersectionObserver`), only if its state moves at all, and only when its bitmap changes. A still person is drawn once. | `animator.ts`, `visible.ts` |
| **Layered floor.** The static floor, furniture and skyline live on a background canvas redrawn only when rooms change (and the sky band when the windows switch, every 2.5 s). The foreground canvas holds only what moves. Fog, scanlines and the vignette are CSS, composited by the browser. | `floor/layers.ts`, `floor/scene.ts`, `react/Floor.tsx` |
| **No blur per frame.** Neon glow is blurred once into cached bitmaps and faded with `globalAlpha`; moving lights use layered translucent rectangles instead of `shadowBlur`. Labels are cached text bitmaps. | `floor/layers.ts`, `floor/paint.ts` |
| **Sharp at any size.** Canvases are sized in device pixels at a whole number of device pixels per sprite pixel, so a floor can fill its container at fractional CSS scales without blurring. | `react/Floor.tsx`, `react/PixelAgent.tsx` |

Measured in headless Chromium (1280×800, the dashboard's demo data with 10
running agents on a 1200 px wide floor), against the code this package
replaced:

| | Before | After |
| --- | --- | --- |
| One Floor frame | 12.6–14.9 ms | 0.67–0.76 ms |
| 200 running avatars, one animation tick | 15–24 ms (plus a React render each) | 2.2–2.8 ms (no React render) |

Still or off-screen avatars cost nothing per tick.

## In this repository

The dashboard uses the package from source (a path alias in
`web/vite.config.ts`, `web/vitest.config.ts` and `web/tsconfig.app.json`);
its tests run with the dashboard's (`pnpm test`). It knows nothing about
itervox's API: the dashboard maps its snapshot to `FloorInput` in
`web/src/components/itervox/pixel/floorInput.ts`, and each run's activity
(`GET /api/v1/run-activity`) to a state in `crewActivity.ts`. To publish it on npm, add
a build step (e.g. `tsc` to `dist/`) and point `exports` at the output.
