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
canvas. React bindings are optional (`@itervox/pixel-crew/react`), and
`<itervox-floor>` puts the Floor on any page.

## Use it

```bash
npm install @itervox/pixel-crew
```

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

### On any page: `<itervox-floor>`

One file, no framework: load it, then give the element its input.

```html
<script type="module" src="https://unpkg.com/@itervox/pixel-crew/dist/itervox-floor.js"></script>

<itervox-floor
  label="Our agents right now"
  input='{"slots":3,"local":[{"identifier":"ENG-42","profile":"default","backend":"claude","state":"editing"}],"remote":[],"help":[],"lobby":[]}'
></itervox-floor>

<script type="module">
  const floor = document.querySelector('itervox-floor');
  floor.input = nextInput; // people walk to their new places (an object, or its JSON)
  floor.play([cue]); // see "Animations" below
  floor.addEventListener('floor-select', (e) => open(e.detail.identifier));
</script>
```

The `input` property takes the JSON text as well, so frameworks that set a
custom element's properties rather than its attributes (React 19) work with
`input='{…}'` in markup; text that is not a floor's input changes nothing.
The element fits its width (portrait under 600 px unless
`orientation="landscape"` or `"portrait"`), draws only while on screen and
carries a small link to itervox.dev. It styles itself with a constructed
stylesheet, not a `<style>` element, so it works on a page whose
Content-Security-Policy allows no inline styles (a browser without
constructable stylesheets gets a `<style>` element instead). In a bundled
app, import `defineFloorElement` from `@itervox/pixel-crew/element` and call
it once (it takes another tag name if you need one).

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

## API

Everything below is exported; anything not listed is internal and may
change in any release.

**`@itervox/pixel-crew`**

| Group | Exports |
| --- | --- |
| Sprites | `crewIdentity(profile, backend, seed?)`, `crewSprite(identity, state, frame, withBubble, style?, icon?)` (a `Grid` of colours), `helperSprite`, `paintGrid(ctx, grid, width, scale, x?, y?)`, `bubbleFor(state, frame)`, `visorFor(backend)`, `CREW_STATES`, `WORKING_STATES`, `VISOR`, `VISOR_DEFAULT`, `NIGHT`, `SPRITE_W`, `SPRITE_H`, `PERSON_W`, `HELPER_W`, `HELPER_H`, `FRAME_PERIOD`; types `CrewState`, `CrewIdentity`, `IconKey`, `BubbleStyle`, `Pose`, `StateLook`, `Visor`, `Grid` |
| Atlas | `spriteAtlas`, `SpriteAtlas`, `drawSprite(ctx, spec, frame, x, y, scale)`, `drawHelper(ctx, identity, frame, x, y, scale)`, `animateAgent(canvas, spec)`; types `SpriteSpec`, `Surface`, `AgentHandle` |
| Clock | `onSpriteFrame(cb)`, `onSceneFrame(cb)`, `spriteFrame()`, `reducedMotion()`, `SPRITE_MS`, `SCENE_MS` |
| Floor | `mountFloor(host, input, options?)`, `computeFloorLayout(input, minWidth?, orientation?)`, `keepDesks(previous, local, slots)`, `roomAt(layout, point)`, `newMotion()`, `retarget(motion, layout)`, `step(motion, dt, options?)`, `moving(motion)`, `personKey(agent)`, `drawBackground`, `drawForeground`, `drawScene`, `newSceneCache()`, `DOOR_W`, `WINDOW_H`; types `FloorInput`, `FloorAgent`, `FloorLayout`, `FloorPerson`, `FloorRoom`, `FloorDesk`, `FloorDoor`, `RoomKind`, `FloorOrientation`, `FloorMotion`, `Placed`, `StepOptions`, `SceneCache`, `FloorView`, `FloorViewOptions` |
| Cues | `playCue(motion, cue, effects?, now?)`, `collapse(motion, effects?)`, `CUE_MAX_MS`, `CUE_QUEUE_MAX`, `SAY_MS`, `SAY_TEXT_MAX`, `FOLLOW_GAP`, `HELD_MS`, `HELD_AFTER_MS`; types `FloorCue`, `CueStep`, `CueTarget`, `CarryItem`, `Say` |
| Effects | `newEffects()`, `addBurst(effects, burst)`, `clearEffects(effects)`, `burstParticles(burst, t)`, `drawEffects(makePainter(ctx, scale), effects, t)`, `BURST_MS`, `MAX_BURSTS`, `MAX_PARTICLES`; types `Burst`, `BurstKind`, `Effects`, `Particle`, `Painter` |

**`@itervox/pixel-crew/react`**: `PixelAgent`, `Floor` (`input`, `cues`, `onSelect`, `onHover`, `focus`, `orientation`, `label`, `className`), `useCrewFrame`; types `PixelAgentProps`, `FloorProps`.

**`@itervox/pixel-crew/element`**: `defineFloorElement(tag?)`, `parseFloorInput(json)`, `FLOOR_ELEMENT_TAG`, `FLOOR_CREDIT_HREF`; type `FloorElement`. **`@itervox/pixel-crew/itervox-floor.js`** registers the element on load.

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

The dashboard and itervox.dev use the package from source (path aliases
in `web/vite.config.ts`, `web/vitest.config.ts`, `web/tsconfig.app.json`
and `site/astro.config.mjs`); its tests run with the dashboard's
(`pnpm test`). `pnpm build:pixel-crew` (in `web/`) builds `dist/` for npm:
ES modules and type definitions, and the single-file element. Releases go
out from CI on a `pixel-crew-v<version>` tag, with npm provenance
(`.github/workflows/pixel-crew-release.yml`). It knows nothing about
itervox's API: the dashboard maps its snapshot to `FloorInput` in
`web/src/components/itervox/pixel/floorInput.ts`, each run's activity
(`GET /api/v1/run-activity`) to a state in `crewActivity.ts`, and the event
feed (`GET /api/v1/feed`) to cues in `choreographer.ts`.

`pnpm bench:floor` (in `web/`) times Floor frames in headless Chromium with
cues and bursts playing: `AGENTS`, `FRAMES`, `SCALE` and `MAX_MS` set the
run, and it fails when the mean frame takes `MAX_MS` or more.
