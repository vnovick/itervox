// Crew mode's roster on the Agents page: who each profile is, from what the
// operator already wrote and what the daemon measured. Nothing is invented:
// the name is the profile's own (or the first heading of its SOUL.md), the
// bio is SOUL.md's first paragraph, and the record is the outcomes ledger.

import { VISOR, type CrewState } from '@itervox/pixel-crew';
import type { ProfileDef, StateSnapshot } from '../../../types/schemas';
import { activityFor, type ActivityMap } from '../../../components/itervox/pixel/crewActivity';
import { recordFor, trackRecord, type OutcomeRow, type RecordFact } from '../trackRecord';

/** Profiles whose issues each get their own face: no one fixed person. */
export const UNNAMED_PROFILES = new Set(['', 'default']);

const BIO_MAX = 260;

/** Plain text from a line of Markdown: no emphasis, code ticks or link URLs. */
function plain(md: string): string {
  return md
    .replace(/!\[[^\]]*\]\([^)]*\)/g, '')
    .replace(/\[([^\]]+)\]\([^)]*\)/g, '$1')
    .replace(/[*_`~]+/g, '')
    .replace(/\s+/g, ' ')
    .trim();
}

function clip(text: string, max: number): string {
  if (text.length <= max) return text;
  const cut = text.slice(0, max);
  const at = cut.lastIndexOf(' ');
  return `${(at > max * 0.6 ? cut.slice(0, at) : cut).replace(/[,;:.\s]+$/, '')}…`;
}

// A heading that names a section, not someone: "# SOUL", "# Who you are",
// and the "# <profile> SOUL" that `itervox init` writes for every profile.
const GENERIC_HEADINGS = /^(soul|identity|who you are|about|persona|profile)\b|\bsoul$/i;

/**
 * The display name and bio a profile's SOUL.md gives it. A first heading
 * like "# Ada — reviewer" names it Ada; a generic heading ("# SOUL", "# Who
 * you are", the scaffold's "# reviewer SOUL") names nothing. The bio is the first paragraph that is not a
 * heading, list or quote, shortened at a word.
 */
export function soulPersona(soul: string | undefined): { name: string | null; bio: string | null } {
  if (!soul) return { name: null, bio: null };
  const lines = soul.replace(/\r\n/g, '\n').split('\n');
  let name: string | null = null;
  const h1 = lines.find((l) => /^#\s+\S/.test(l));
  if (h1) {
    const head = plain(h1.replace(/^#\s+/, ''))
      .split(/\s+[—–-]\s+|:\s+/)[0]
      .trim();
    if (head && head.length <= 32 && !GENERIC_HEADINGS.test(head)) name = head;
  }
  const paras: string[] = [];
  let cur: string[] = [];
  let fence = false;
  for (const l of lines) {
    if (/^\s*(```|~~~)/.test(l)) {
      fence = !fence;
      continue;
    }
    if (fence) continue;
    const skip = /^\s*(#|[-*+]\s|\d+\.\s|>|\|)/.test(l) || l.trim() === '';
    if (skip) {
      if (cur.length) paras.push(cur.join(' '));
      cur = [];
    } else cur.push(l);
  }
  if (cur.length) paras.push(cur.join(' '));
  const first = paras.map(plain).find((p) => p.length > 0);
  return { name, bio: first ? clip(first, BIO_MAX) : null };
}

/** The backend a profile runs on: its own setting, else read off its command. */
export function profileBackend(def: Pick<ProfileDef, 'backend' | 'command'>): string {
  // Trust only a backend crew mode knows (it picks the visor colour).
  if (def.backend && def.backend in VISOR) return def.backend;
  const cmd = def.command.toLowerCase();
  for (const b of ['codex', 'opencode', 'cursor', 'omp', 'gemini']) if (cmd.includes(b)) return b;
  return 'claude';
}

type Snap = Pick<StateSnapshot, 'running' | 'inputRequired'>;

/** What a profile's person is doing now, and on which issue. */
export function rosterNow(
  name: string,
  snap: Snap | null,
  activity?: ActivityMap,
): { state: CrewState; identifier?: string; busy: number } {
  const mine = (p: string | undefined) => (p ?? 'default') === name;
  const runs = (snap?.running ?? []).filter((r) => mine(r.profile));
  const asks = (snap?.inputRequired ?? []).filter((e) => mine(e.profile));
  const busy = runs.length + asks.length;
  if (asks.length > 0) {
    const a = asks[0];
    return { state: a.guardrailApproval ? 'approval' : 'input', identifier: a.identifier, busy };
  }
  if (runs.length > 0) {
    const r = runs[0];
    const state: CrewState =
      r.kind === 'reviewer' ? 'reviewing' : (activityFor(activity?.get(r.identifier)) ?? 'running');
    return { state, identifier: r.identifier, busy };
  }
  return { state: 'idle', busy };
}

export interface CrewMember {
  /** The profile's key in agent.profiles ("default" for the temps). */
  profile: string;
  /** What the card is headed with: SOUL.md's name, else the profile key. */
  name: string;
  backend: string;
  bio: string | null;
  actions: readonly string[];
  enabled: boolean;
  now: { state: CrewState; identifier?: string; busy: number };
  record: RecordFact[];
  temps?: boolean;
}

export function buildRoster(
  profileDefs: Record<string, ProfileDef>,
  snap: Pick<StateSnapshot, 'running' | 'inputRequired'> | null,
  outcomes: readonly OutcomeRow[],
  activity?: ActivityMap,
): CrewMember[] {
  const rowFor = (name: string) => recordFor(name, outcomes);
  const named: CrewMember[] = Object.entries(profileDefs)
    .filter(([name]) => !UNNAMED_PROFILES.has(name))
    .map(([profile, def]) => {
      const persona = soulPersona(def.soul);
      return {
        profile,
        name: persona.name ?? profile,
        backend: profileBackend(def),
        bio: persona.bio,
        actions: def.allowedActions ?? [],
        enabled: def.enabled !== false,
        now: rosterNow(profile, snap, activity),
        record: trackRecord(rowFor(profile)),
      };
    })
    .sort((a, b) => b.now.busy - a.now.busy || a.name.localeCompare(b.name));
  const def = profileDefs.default as ProfileDef | undefined;
  const temps: CrewMember = {
    profile: 'default',
    name: 'The temps',
    backend: def ? profileBackend(def) : 'claude',
    bio: 'Issues with no profile. Each gets its own face and none has a fixed name: they come in for one issue and leave when it is done.',
    actions: def?.allowedActions ?? [],
    enabled: true,
    now: rosterNow('default', snap, activity),
    record: trackRecord(rowFor('default')),
    temps: true,
  };
  return [...named, temps];
}
