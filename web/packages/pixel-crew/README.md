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
  wait, pace and fetch drinks while they wait. Everyone keeps their desk
  when someone else leaves. Landscape on wide screens, portrait (rooms
  stacked, a hallway down the side) on phones.
- **Animations for what happened.** Short cues (walk to someone and hand
  over a page, say something, set off a burst) and an effects layer:
  sparks, fireworks, stamps, a barrier, a light bulb. The host decides
  what each event looks like; the Floor plays it and always ends where the
  input says.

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

Without React, mount the Floor in any element (`update`, `play` and
`destroy` do what the React props do):

```ts
import { mountFloor } from '@itervox/pixel-crew';

const floor = mountFloor(document.querySelector('#floor')!, input, {
  onSelect: (id) => open(id),
});
floor.update(nextInput); // people walk to their new places
floor.play([cue]); // see "Animations" below
floor.destroy();
```

Or animate one agent on any canvas:

```ts
import { animateAgent, crewIdentity } from '@itervox/pixel-crew';

const handle = animateAgent(canvas, {
  identity: crewIdentity('reviewer', 'codex'),
  state: 'reviewing',
  bubble: true,
});
// later: handle.update({...}); handle.dispose();
```

`computeFloorLayout`, `keepDesks`, the motion functions (`newMotion`,
`retarget`, `step`, `playCue`, `collapse`) and `drawBackground` /
`drawForeground` / `drawScene` are exported for hosts that run their own
canvas loop.

## Animations: cues and effects

A cue is a short animation for one person, played once. Pass them to the
Floor as they happen; each `id` plays once, in id order (a feed sequence
number works), and the ones already there when the Floor mounts do not.

```tsx
<Floor
  input={input}
  cues={[
    // A run failed: sparks from its screen, a "!" bubble, a moment at the desk.
    {
      id: 41,
      who: 'ENG-42',
      steps: [
        { do: 'burst', kind: 'sparks' },
        { do: 'say', icon: 'bang' },
        { do: 'wait', ms: 1200 },
      ],
    },
    // A worker meets its reviewer coming in and hands over the page.
    {
      id: 42,
      who: 'ENG-43:worker',
      steps: [
        { do: 'carry', item: 'page' },
        { do: 'walk', to: { person: 'ENG-43:reviewer', follow: true } },
        { do: 'give', to: 'ENG-43:reviewer' },
        { do: 'burst', kind: 'handoff' },
      ],
    },
    // No one person: fireworks over the city.
    { id: 43, who: null, steps: [{ do: 'burst', kind: 'fireworks', at: { place: 'sky' } }] },
  ]}
/>
```

| Step | What it does |
| --- | --- |
| `walk` | To a spot `{x, y}`, a person's place `{person}`, the person themself as they move `{person, follow: true}` (it ends `FOLLOW_GAP` px from them), or a named place: `help`, `elevator`, `hall`, `sky`, `door`. |
| `carry` | Something in hand: `page`, `partial` (a striped page), `envelope`, `ticket`, or `null`. |
| `give` | Hands what they carry to another person, who holds it until they reach their own spot. |
| `say` | A bubble: an icon, a short text (cut to `SAY_TEXT_MAX`, 40 characters), or both. |
| `burst` | An effect where they stand (or `at`): `sparks`, `fireworks`, `stamp-ok`, `stamp-no`, `barrier`, `bulb`, `reply`, `open`, `handoff`. |
| `wait` | Stands still for `ms`. |

People are named by `FloorAgent.key` (default: the identifier), so a work
item's worker and its reviewer can be two people. The rules:

- **The input always wins.** A cue can delay a walk, never change where
  someone ends up, and lasts at most `CUE_MAX_MS` (4 s); then the person
  goes where the input puts them. Someone the input removed finishes their
  cue, then leaves by the elevator.
- **Backlogs collapse.** At most `CUE_QUEUE_MAX` (3) cues wait per person.
  After a gap between frames (a hidden tab), every cue and burst is dropped
  and everyone is shown where they belong.
- **Only while seen.** Cues are skipped while the Floor is off screen and
  under `prefers-reduced-motion`, which shows still end states.
- **Bounded effects.** At most `MAX_BURSTS` (32) bursts live at once and
  `MAX_PARTICLES` (256) particles are drawn per frame. A particle is a
  closed-form function of the time and a seed: the same time and seed draw
  the same pixels, and nothing ticks forward while hidden.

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

Still or off-screen avatars cost nothing per tick. With the animations
(`pnpm bench:floor`: 10 agents at 3 device pixels per pixel, a burst every
three seconds and a page handed over every four), a frame takes 0.34–0.39 ms
on average, 0.9–1.0 ms at the 95th percentile.

## In this repository

The dashboard uses the package from source (a path alias in
`web/vite.config.ts`, `web/vitest.config.ts` and `web/tsconfig.app.json`);
its tests run with the dashboard's (`pnpm test`). It knows nothing about
itervox's API: the dashboard maps its snapshot to `FloorInput` in
`web/src/components/itervox/pixel/floorInput.ts`, each run's activity
(`GET /api/v1/run-activity`) to a state in `crewActivity.ts`, and the event
feed (`GET /api/v1/feed`) to cues in `choreographer.ts`. To publish it on
npm, add a build step (e.g. `tsc` to `dist/`) and point `exports` at the
output.

`pnpm bench:floor` (in `web/`) times Floor frames in headless Chromium with
cues and bursts playing: `AGENTS`, `FRAMES`, `SCALE` and `MAX_MS` set the
run, and it fails when the mean frame takes `MAX_MS` or more.
