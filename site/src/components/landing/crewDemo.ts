// The landing page's live Floor: sample data, played in a loop once the
// section scrolls into view. A worker finishes and hands its page to the
// reviewer coming in (the baton), the review is stamped and the pull
// request merges (fireworks), and a new run takes the free desk. The cues
// are the ones the dashboard plays for the same events. Generic data only.

import { mountFloor, type FloorAgent, type FloorCue, type FloorInput } from '@itervox/pixel-crew';

/** One round of the loop (ms): walks from the elevator to a desk take a few seconds. */
const LOOP_MS = 21_000;

const agent = (
  identifier: string,
  profile: string,
  backend: string,
  state: FloorAgent['state'],
  extra: Partial<FloorAgent> = {},
): FloorAgent => ({ identifier, profile, backend, state, ...extra });

/** The floor while `issue`'s worker (`kind`) is at the first desk, or nobody is. */
function floor(issue: string, kind: 'worker' | 'reviewer' | null): FloorInput {
  const first =
    kind === 'worker'
      ? agent(issue, 'default', 'claude', 'editing', { key: `${issue}:worker` })
      : kind === 'reviewer'
        ? agent(issue, 'reviewer', 'codex', 'reviewing', { key: `${issue}:reviewer` })
        : null;
  return {
    slots: 4,
    local: [
      first,
      agent('DEMO-42', 'lead', 'claude', 'delegating', { helpers: 2 }),
      agent('DEMO-43', 'default', 'opencode', 'command'),
      agent('DEMO-44', 'default', 'cursor', 'searching'),
    ],
    remote: [{ host: 'build-1', agents: [agent('DEMO-38', 'default', 'codex', 'thinking')] }],
    help: [agent('DEMO-45', 'default', 'claude', 'input')],
    lobby: [
      agent('DEMO-46', 'default', 'claude', 'queued'),
      agent('DEMO-47', 'default', 'codex', 'retrying', { carry: 'partial' }),
    ],
  };
}

const reducedMotion = () =>
  typeof matchMedia === 'function' && matchMedia('(prefers-reduced-motion: reduce)').matches;

/** Mounts the Floor in `host` and plays the loop while `host` is on screen. */
export function startCrewDemo(host: HTMLElement): void {
  let n = 41;
  let issue = `DEMO-${String(n)}`;
  const view = mountFloor(host, floor(issue, 'worker'), {
    label: 'The Floor: agents at their desks, one at the help desk, two waiting in the lobby.',
  });
  // Under reduced motion, one still frame.
  if (reducedMotion()) return;

  let cueId = 0;
  const cue = (who: string | null, steps: FloorCue['steps']): FloorCue => ({ id: ++cueId, who, steps });
  let timers: ReturnType<typeof setTimeout>[] = [];
  const at = (ms: number, fn: () => void) => timers.push(setTimeout(fn, ms));

  const loop = () => {
    timers = [];
    // The worker is done and its reviewer starts: the baton.
    at(1500, () => {
      view.update(floor(issue, 'reviewer'));
      view.play([
        cue(`${issue}:worker`, [
          { do: 'carry', item: 'page' },
          { do: 'walk', to: { person: `${issue}:reviewer`, follow: true } },
          { do: 'give', to: `${issue}:reviewer` },
          { do: 'burst', kind: 'handoff' },
          { do: 'wait', ms: 400 },
        ]),
      ]);
    });
    // The review passes: a stamp on the page.
    at(10_000, () => {
      view.play([
        cue(`${issue}:reviewer`, [
          { do: 'carry', item: 'page' },
          { do: 'burst', kind: 'stamp-ok' },
          { do: 'wait', ms: 700 },
        ]),
      ]);
    });
    // The pull request merges: fireworks, and the reviewer leaves.
    at(11_400, () => {
      view.play([cue(null, [{ do: 'burst', kind: 'fireworks', at: { place: 'sky' } }])]);
      view.update(floor(issue, null));
    });
    // The next issue's worker takes the free desk.
    at(14_000, () => {
      n = n === 41 ? 48 : n + 1;
      issue = `DEMO-${String(n)}`;
      view.update(floor(issue, 'worker'));
    });
    at(LOOP_MS, loop);
  };

  // Only while on screen: off screen the Floor skips cues, so the loop waits too.
  let running = false;
  new IntersectionObserver((entries) => {
    const on = entries.some((e) => e.isIntersecting);
    if (on && !running) {
      running = true;
      loop();
    } else if (!on && running) {
      running = false;
      for (const t of timers) clearTimeout(t);
      timers = [];
      view.update(floor(issue, 'worker'));
    }
  }).observe(host);
}
