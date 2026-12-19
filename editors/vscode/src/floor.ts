// What the panel hands <itervox-floor>: the shapes of @itervox/pixel-crew's
// FloorInput and FloorCue (web/packages/pixel-crew/src/floor/layout.ts and
// motion.ts), narrowed to what this extension sends. The extension host
// builds them and the webview passes them on as they are.
// contract/floor-contract.ts fails the build when they stop matching the
// package's types.

/** The states this extension shows (a subset of the package's CrewState). */
export type CrewState =
  | 'running'
  | 'reviewing'
  | 'input'
  | 'approval'
  | 'done'
  | 'retrying'
  | 'paused';

/** One person on the Floor. */
export interface FloorAgent {
  identifier: string;
  /** `identifier:kind`, so a worker and its reviewer are two people. */
  key: string;
  title: string;
  profile: string;
  backend: string;
  state: CrewState;
  /**
   * A striped page while it waits to retry, a ticket while an approval is
   * held, the page of finished work while it waits for your review.
   */
  carry?: 'partial' | 'ticket' | 'page';
}

/** Who is where. */
export interface FloorInput {
  slots: number;
  capacity: number;
  local: FloorAgent[];
  remote: { host: string; agents: FloorAgent[] }[];
  help: FloorAgent[];
  lobby: FloorAgent[];
}

/** A cue's steps. Bubbles are icons only: `say` has no text. */
export type CueStep =
  | { do: 'walk'; to: { person: string; follow?: boolean } | { place: 'hall' } }
  | { do: 'carry'; item: 'page' | 'ticket' }
  | { do: 'give'; to: string }
  | { do: 'say'; icon: 'q' | 'bang' | 'lock'; ms: number }
  | {
      do: 'burst';
      kind: 'sparks' | 'fireworks' | 'stamp-ok' | 'stamp-no' | 'handoff';
      at?: { place: 'sky' };
    }
  | { do: 'wait'; ms: number };

/** A short animation for one person (a FloorAgent key), or for the floor (null). */
export interface FloorCue {
  id: number;
  who: string | null;
  steps: CueStep[];
}
