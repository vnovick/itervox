// "How it works" as a story on the Floor: one issue, DEMO-7, from the
// backlog to a merged pull request, through every state a crew member can
// be in (CREW_STATES, idle aside). Each scene is a caption and a few beats;
// a beat changes who is where (the Floor walks people to their new places),
// plays cues (the dashboard's own animations) and names the state it shows.
// The claims follow the guides: plan-and-review, needs-you, guardrails,
// lanes, cross-review, pause-and-feed and crew-mode. Generic data only.

import {
  mountFloor,
  type CrewState,
  type CueStep,
  type FloorAgent,
  type FloorInput,
  type FloorView,
} from "@itervox/pixel-crew";

const WORKER = "DEMO-7:worker";
const PLANNER = "DEMO-7:planner";
const REVIEWER = "DEMO-7:reviewer";

const worker = (
  state: CrewState,
  extra: Partial<FloorAgent> = {},
): FloorAgent => ({
  identifier: "DEMO-7",
  title: "Add CSV export",
  profile: "implementer",
  backend: "claude",
  state,
  key: WORKER,
  ...extra,
});
const planner = (state: CrewState): FloorAgent => ({
  identifier: "DEMO-7",
  profile: "planner",
  backend: "omp",
  state,
  key: PLANNER,
});
const reviewer = (state: CrewState): FloorAgent => ({
  identifier: "DEMO-7",
  profile: "reviewer",
  backend: "codex",
  state,
  key: REVIEWER,
});

interface Place {
  /** The first desk: the worker's, then the reviewer's. */
  desk?: FloorAgent | null;
  /** The last desk: the planner's. */
  side?: FloorAgent | null;
  help?: FloorAgent[];
  lobby?: FloorAgent[];
  /** DEMO-8, the frontend agent at the second desk: paused, it waits in the lobby. */
  frontend?: CrewState;
}

/** The floor: DEMO-7's people where `p` puts them, and the rest of the crew at work. */
function floor(p: Place): FloorInput {
  const frontend: FloorAgent = {
    identifier: "DEMO-8",
    profile: "frontend",
    backend: "cursor",
    state: p.frontend ?? "editing",
  };
  const paused = frontend.state === "paused";
  return {
    slots: 4,
    local: [
      p.desk ?? null,
      paused ? null : frontend,
      {
        identifier: "DEMO-9",
        profile: "qa",
        backend: "opencode",
        state: "command",
      },
      p.side ?? null,
    ],
    remote: [
      {
        host: "build-1",
        agents: [
          {
            identifier: "DEMO-5",
            profile: "backend",
            backend: "codex",
            state: "thinking",
          },
        ],
      },
    ],
    help: p.help ?? [],
    lobby: [...(p.lobby ?? []), ...(paused ? [frontend] : [])],
  };
}

/** A cue for one person (null: the floor itself), without its id. */
export interface CueSpec {
  who: string | null;
  steps: CueStep[];
}
/** Something that happens `at` ms into a scene. */
export interface Beat {
  at: number;
  input?: FloorInput;
  cues?: CueSpec[];
  /** The state this beat shows (the story's state ribbon lights it). */
  shows?: CrewState;
}
export interface Scene {
  title: string;
  body: string;
  ms: number;
  beats: Beat[];
}

export const SCENES: Scene[] = [
  {
    title: "An issue lands in your backlog",
    body: "Itervox picks up DEMO-7, “Add CSV export”, from your tracker. It waits its turn in the lobby.",
    ms: 4400,
    beats: [
      {
        at: 0,
        input: floor({ lobby: [worker("queued", { carry: "ticket" })] }),
        shows: "queued",
      },
      {
        at: 1800,
        cues: [
          {
            who: WORKER,
            steps: [{ do: "say", text: "DEMO-7 · Add CSV export", ms: 2400 }],
          },
        ],
      },
    ],
  },
  {
    title: "It needs a plan first",
    body: "It carries the plan label, so no agent starts on it until a plan is approved.",
    ms: 3400,
    beats: [
      {
        at: 0,
        input: floor({ lobby: [worker("plan", { carry: "ticket" })] }),
        shows: "plan",
      },
    ],
  },
  {
    title: "A planner drafts one",
    body: "A planner agent reads the code and writes the steps, and the checks that will prove them.",
    ms: 4800,
    beats: [
      {
        at: 0,
        input: floor({
          side: planner("planning"),
          lobby: [worker("plan", { carry: "ticket" })],
        }),
        shows: "planning",
      },
    ],
  },
  {
    title: "You approve the plan",
    body: "You read it and approve it. The plan goes to the agent that will do the work.",
    ms: 4600,
    beats: [
      {
        at: 0,
        input: floor({
          side: planner("planning"),
          lobby: [worker("plan", { carry: "ticket" })],
        }),
        cues: [
          {
            who: PLANNER,
            steps: [
              { do: "carry", item: "page" },
              { do: "burst", kind: "stamp-ok" },
              { do: "wait", ms: 500 },
              { do: "walk", to: { person: WORKER, follow: true } },
              { do: "give", to: WORKER },
              { do: "burst", kind: "handoff" },
            ],
          },
        ],
      },
    ],
  },
  {
    title: "An agent picks it up",
    body: "Claude Code takes a free desk and starts work in its own git worktree.",
    ms: 4400,
    beats: [
      { at: 0, input: floor({ desk: worker("running") }), shows: "running" },
    ],
  },
  {
    title: "It does the work, step by step",
    body: "Reading, thinking, editing, running the tests: you see each step while it happens.",
    ms: 7800,
    beats: [
      {
        at: 0,
        input: floor({ desk: worker("searching") }),
        shows: "searching",
      },
      {
        at: 1950,
        input: floor({ desk: worker("thinking") }),
        shows: "thinking",
      },
      { at: 3900, input: floor({ desk: worker("editing") }), shows: "editing" },
      { at: 5850, input: floor({ desk: worker("command") }), shows: "command" },
    ],
  },
  {
    title: "It brings in helpers",
    body: "For the big parts it starts sub-agents. They work at its desk until they are done.",
    ms: 4000,
    beats: [
      {
        at: 0,
        input: floor({ desk: worker("delegating", { helpers: 2 }) }),
        shows: "delegating",
      },
    ],
  },
  {
    title: "It asks you when it is stuck",
    body: "A question walks it to the help desk, and reaches you in the dashboard, on your phone, in Slack or in your editor.",
    ms: 5000,
    beats: [
      { at: 0, input: floor({ help: [worker("input")] }), shows: "input" },
      {
        at: 2300,
        cues: [
          {
            who: WORKER,
            steps: [
              {
                do: "say",
                icon: "q",
                text: "Round totals to the cent?",
                ms: 2600,
              },
            ],
          },
        ],
      },
    ],
  },
  {
    title: "You answer from anywhere",
    body: "Your reply goes straight to the agent, and it gets back to work.",
    ms: 4000,
    beats: [
      {
        at: 0,
        cues: [
          {
            who: WORKER,
            steps: [
              { do: "burst", kind: "reply" },
              { do: "wait", ms: 700 },
            ],
          },
        ],
      },
      { at: 1000, input: floor({ desk: worker("editing") }), shows: "editing" },
    ],
  },
  {
    title: "Risky changes wait for you",
    body: "It wants to push a change to the CI workflow. That push is held until you approve it.",
    ms: 5000,
    beats: [
      {
        at: 0,
        input: floor({ desk: worker("approval") }),
        shows: "approval",
        cues: [{ who: WORKER, steps: [{ do: "burst", kind: "barrier" }] }],
      },
      {
        at: 3300,
        cues: [{ who: WORKER, steps: [{ do: "burst", kind: "stamp-ok" }] }],
      },
      { at: 3900, input: floor({ desk: worker("command") }), shows: "command" },
    ],
  },
  {
    title: "A run fails? Nothing is lost",
    body: "The tests fail and the run stops. What it wrote so far is kept for the next try.",
    ms: 3800,
    beats: [
      {
        at: 0,
        input: floor({ desk: worker("failed") }),
        shows: "failed",
        cues: [
          {
            who: WORKER,
            steps: [
              { do: "burst", kind: "sparks" },
              { do: "say", icon: "bang", ms: 1600 },
            ],
          },
        ],
      },
    ],
  },
  {
    title: "It tries again on its own",
    body: "It waits in the lobby with its half-done work, then picks up where it stopped.",
    ms: 4600,
    beats: [
      {
        at: 0,
        input: floor({ lobby: [worker("retrying", { carry: "partial" })] }),
        shows: "retrying",
      },
    ],
  },
  {
    title: "This time the tests pass",
    body: "Back at a desk, it fixes the failing test and pushes the branch.",
    ms: 4400,
    beats: [
      { at: 0, input: floor({ desk: worker("running") }), shows: "running" },
      { at: 2600, input: floor({ desk: worker("command") }), shows: "command" },
      {
        at: 3400,
        cues: [
          { who: WORKER, steps: [{ do: "say", icon: "check", ms: 1000 }] },
        ],
      },
    ],
  },
  {
    title: "Another agent reviews it",
    body: "A reviewer on a different model comes in, and the worker hands over the change.",
    ms: 5800,
    beats: [
      {
        at: 0,
        input: floor({ desk: reviewer("reviewing") }),
        shows: "reviewing",
        cues: [
          {
            who: WORKER,
            steps: [
              { do: "carry", item: "page" },
              { do: "walk", to: { person: REVIEWER, follow: true } },
              { do: "give", to: REVIEWER },
              { do: "burst", kind: "handoff" },
              { do: "wait", ms: 400 },
            ],
          },
        ],
      },
    ],
  },
  {
    title: "You stay in control",
    body: "Pause any run, or the whole crew, and pick it up again when you are ready.",
    ms: 4200,
    beats: [
      {
        at: 0,
        input: floor({ desk: reviewer("reviewing"), frontend: "paused" }),
        shows: "paused",
      },
    ],
  },
  {
    title: "Done: ready to merge",
    body: "The review passes and the pull request is ready. When it merges, the crew celebrates.",
    ms: 6400,
    beats: [
      {
        at: 0,
        input: floor({ desk: reviewer("done") }),
        shows: "done",
        cues: [
          {
            who: REVIEWER,
            steps: [
              { do: "carry", item: "page" },
              { do: "burst", kind: "stamp-ok" },
              { do: "wait", ms: 700 },
            ],
          },
        ],
      },
      {
        at: 1500,
        cues: [
          {
            who: null,
            steps: [{ do: "burst", kind: "fireworks", at: { place: "sky" } }],
          },
        ],
      },
      {
        at: 3000,
        cues: [
          {
            who: null,
            steps: [{ do: "burst", kind: "fireworks", at: { place: "sky" } }],
          },
        ],
      },
    ],
  },
];

/** Every state the story shows, in the order it first shows them. */
export const STORY_STATES: CrewState[] = (() => {
  const seen: CrewState[] = [];
  for (const s of SCENES)
    for (const b of s.beats)
      if (b.shows && !seen.includes(b.shows)) seen.push(b.shows);
  return seen;
})();

/** The story's length, one full loop (ms). */
export const STORY_MS = SCENES.reduce((t, s) => t + s.ms, 0);

export interface StoryUi {
  scene(index: number, scene: Scene): void;
  state(state: CrewState): void;
  playing(on: boolean): void;
}

export interface StoryController {
  play(): void;
  pause(): void;
  goTo(index: number): void;
  readonly isPlaying: boolean;
  readonly index: number;
}

const reducedMotion = () =>
  typeof matchMedia === "function" &&
  matchMedia("(prefers-reduced-motion: reduce)").matches;

/**
 * Mounts the Floor in `host` and plays the story: on its own once it is on
 * screen (never under reduced motion), paused while off screen. Stepping
 * (goTo) works either way; under reduced motion the Floor shows still end
 * states and skips cues.
 */
export function startStory(host: HTMLElement, ui: StoryUi): StoryController {
  const view: FloorView = mountFloor(
    host,
    SCENES[0].beats[0].input ?? floor({}),
    {
      label:
        "An animated story: one issue on its way from your backlog to a merged pull request.",
    },
  );
  let index = 0;
  let playing = false;
  let wantPlay = !reducedMotion();
  let onScreen = false;
  let cueId = 0;
  let timers: ReturnType<typeof setTimeout>[] = [];
  const clear = () => {
    for (const t of timers) clearTimeout(t);
    timers = [];
  };

  const beat = (b: Beat) => {
    if (b.input) view.update(b.input);
    if (b.cues?.length)
      view.play(
        b.cues.map((c) => ({ id: ++cueId, who: c.who, steps: c.steps })),
      );
    if (b.shows) ui.state(b.shows);
  };

  const run = (i: number) => {
    clear();
    index = (i + SCENES.length) % SCENES.length;
    const scene = SCENES[index];
    ui.scene(index, scene);
    for (const b of scene.beats) {
      if (b.at === 0) beat(b);
      else timers.push(setTimeout(() => beat(b), b.at));
    }
    if (playing) timers.push(setTimeout(() => run(index + 1), scene.ms));
  };

  const setPlaying = (on: boolean) => {
    playing = on;
    ui.playing(on);
  };

  // Only while on screen: off screen the Floor skips cues, so the story waits too.
  new IntersectionObserver((entries) => {
    const on = entries.some((e) => e.isIntersecting);
    if (on === onScreen) return;
    onScreen = on;
    if (on && wantPlay) {
      setPlaying(true);
      run(index);
    } else if (!on && playing) {
      clear();
      setPlaying(false);
    }
  }).observe(host);

  run(0);
  return {
    play() {
      wantPlay = true;
      setPlaying(true);
      run(index);
    },
    pause() {
      wantPlay = false;
      clear();
      setPlaying(false);
    },
    goTo(i: number) {
      run(i);
    },
    get isPlaying() {
      return playing;
    },
    get index() {
      return index;
    },
  };
}
