// What the panel says above the Floor: connected, or what is wrong and what
// to do about it. Text only; a `code` span is written between backticks.

import type { Found, FoundDaemon, TokenSource } from './discovery';
import type { FloorInput } from './floor';
import { headcount } from './floorInput';

export interface Status {
  level: 'ok' | 'info' | 'warn' | 'error';
  text: string;
  hint?: string;
  /** What would fix it: the panel shows "Set access token" as a button; the status bar runs either. */
  action?: 'setToken' | 'connectHub';
  /** The daemon's address, once it is known: "Open dashboard" opens it. */
  base?: string;
}

/** The CLI command that makes a token that can watch the crew (read only). */
export const VIEWER_TOKEN_COMMAND = 'itervox token create --name vscode --scope viewer';
/** The CLI command that makes a token that can also answer agents (reply, approve, reject). */
export const OPERATOR_TOKEN_COMMAND = 'itervox token create --name vscode --scope operator';

const TOKEN_HINT = `Create a viewer token with \`${VIEWER_TOKEN_COMMAND}\` in the project folder (\`--scope operator\` to answer agents from the editor), then run Itervox: Set access token.`;

const FROM: Record<TokenSource, string> = {
  stored: 'the token stored with Itervox: Set access token',
  env: 'ITERVOX_API_TOKEN from the editor environment',
  'env-file': 'ITERVOX_API_TOKEN from .itervox/.env',
  'token-file': 'the token it wrote to its logs folder',
  hub: 'the hub token',
  none: 'no token',
};

/** Where the token sent came from, for a tooltip (never the token). */
export const TOKEN_FROM_TEXT: Record<TokenSource, string> = {
  stored: 'the token stored with Itervox: Set access token',
  env: 'ITERVOX_API_TOKEN from the editor environment',
  'env-file': 'ITERVOX_API_TOKEN from the project’s .itervox/.env',
  'token-file': 'the token the daemon wrote to its logs folder',
  hub: 'the hub token, through the hub',
  none: 'none',
};

const UNREADABLE_TEXT: Record<'supervisor' | 'env', string> = {
  supervisor: 'none (the Itervox app keeps this daemon’s token)',
  env: 'none (the editor cannot see the ITERVOX_API_TOKEN the daemon was started with)',
};

/**
 * What a tooltip says about the daemon this window found: its project (or
 * address) and how it was found, whether the window is an issue's
 * worktree, and where the token sent came from. Never the token.
 */
export function connectionText(found: FoundDaemon, worktreeOf?: string): string {
  const where = found.project
    ? `${found.project.name}’s daemon (${found.project.dir}) at ${found.project.base}`
    : `the daemon at ${found.base}, from .itervox/dashboard_url`;
  const tree = found.worktree
    ? worktreeOf
      ? ` This window is ${worktreeOf}’s worktree.`
      : ' This window is in its workspace folder.'
    : '';
  const token = found.unreadable
    ? UNREADABLE_TEXT[found.unreadable]
    : found.tokenFrom === 'stored' && found.storedFor && found.storedFor !== found.folder.id
      ? `${TOKEN_FROM_TEXT.stored} for the folder this window was opened from`
      : TOKEN_FROM_TEXT[found.tokenFrom];
  return `Itervox: ${where}.${tree} Token: ${token}.`;
}

export const LOOKING: Status = { level: 'info', text: 'Looking for the Itervox daemon…' };

/** A problem as a view's message: what is wrong and what to do, as plain text. */
export function problemMessage(p: Status): string {
  return `${p.text} ${p.hint ?? ''}`.replace(/`/g, '').replace(/\s+/g, ' ').trim().slice(0, 400);
}

/**
 * What the side bar's views offer in their welcome text instead of their
 * message, while they have nothing to list: a token to set, the hub to
 * connect to, or how to start a daemon ("" for anything else, which the
 * message says).
 */
export function welcomeFor(st: {
  found: Found;
  problem?: Status;
}): 'setToken' | 'connectHub' | 'noDaemon' | '' {
  if (st.problem?.action) return st.problem.action;
  return st.found.kind === 'no-daemon' ? 'noDaemon' : '';
}

/** Why there is no daemon to talk to (discovery found none). */
export function statusForDiscovery(found: Exclude<Found, { kind: 'found' }>): Status {
  switch (found.kind) {
    case 'no-folder':
      return {
        level: 'warn',
        text: 'No folder is open.',
        hint: 'Open the folder that holds your project’s WORKFLOW.md.',
      };
    case 'no-daemon':
      return {
        level: 'warn',
        text: `No running Itervox daemon found for ${found.folders.join(', ')}.`,
        hint: 'Start `itervox` in the folder that holds WORKFLOW.md: Itervox Crew finds it on its own. The Projects view lists the daemons running on this machine.',
      };
    case 'bad-url':
      return {
        level: 'error',
        text: `${found.folder.name}/.itervox/dashboard_url does not hold an http address.`,
        hint: 'Restart `itervox`: it writes the file again.',
      };
  }
}

/** The daemon did not answer at all. */
export function statusUnreachable(base: string): Status {
  return {
    level: 'error',
    text: `The daemon at ${base} is not answering.`,
    hint: 'Is `itervox` still running? `itervox status` lists the daemons on this machine.',
    base,
  };
}

const HUB_HINT =
  'Run Itervox: Connect to the hub, which reaches it through the hub, or create a token with `' +
  OPERATOR_TOKEN_COMMAND +
  '` in the project folder and run Itervox: Set access token.';

/** The daemon answered GET /api/v1/state with an error. */
export function statusForHttp(
  base: string,
  code: number,
  err: ApiError,
  tokenFrom: TokenSource,
  unreadable?: 'supervisor' | 'env',
): Status {
  const said = err.message ? `: ${err.message}` : '';
  if (code === 401 && tokenFrom === 'none' && unreadable === 'supervisor') {
    return {
      level: 'error',
      text: 'The Itervox app started this daemon and keeps its access token.',
      hint: HUB_HINT,
      action: 'connectHub',
      base,
    };
  }
  if (code === 401 && tokenFrom === 'none' && unreadable === 'env') {
    return {
      level: 'error',
      text: 'The daemon needs the access token it was started with (ITERVOX_API_TOKEN), which the editor cannot see.',
      hint: `${TOKEN_HINT} Or run Itervox: Connect to the hub.`,
      action: 'setToken',
      base,
    };
  }
  if (code === 401 && tokenFrom === 'hub') {
    return {
      level: 'error',
      text: 'The hub refused the editor’s hub token.',
      hint: 'Run Itervox: Connect to the hub to make a new one.',
      action: 'connectHub',
      base,
    };
  }
  if (code === 401) {
    return {
      level: 'error',
      text:
        tokenFrom === 'none'
          ? 'The daemon needs an access token.'
          : `The daemon refused ${FROM[tokenFrom]}.`,
      hint: TOKEN_HINT,
      action: 'setToken',
      base,
    };
  }
  if (code === 403) {
    // insufficient_scope: a token that may not read the state. Anything
    // else (a host the daemon does not answer to) a token does not fix.
    const scope = err.code === 'insufficient_scope';
    return {
      level: 'error',
      text: `The daemon refused the request (403)${said}.`,
      ...(scope ? { hint: TOKEN_HINT, action: 'setToken' as const } : {}),
      base,
    };
  }
  return {
    level: 'error',
    text: `The daemon answered ${String(code)}${said}.`,
    hint: 'The panel asks again every 2 seconds.',
    base,
  };
}

/** The daemon answered with something that is not a state snapshot. */
export function statusNotASnapshot(base: string): Status {
  return {
    level: 'error',
    text: `${base} did not answer with an Itervox state snapshot.`,
    hint: 'Check that `.itervox/dashboard_url` names this project’s daemon.',
    base,
  };
}

/** The daemon answered GET /api/v1/summary with something that is not a summary. */
export function statusNotASummary(base: string): Status {
  return {
    level: 'error',
    text: `${base} did not answer with an Itervox summary.`,
    hint: 'Check that `.itervox/dashboard_url` names this project’s daemon.',
    base,
  };
}

/** Connected: who is where. */
export function statusConnected(base: string, input: FloorInput): Status {
  const n = headcount(input);
  const review = n.review > 0 ? ` · ${String(n.review)} to review` : '';
  return {
    level: 'ok',
    text: `${base} · ${String(n.working)} working · ${String(n.help)} waiting on you${review} · ${String(n.lobby)} in the lobby`,
    base,
  };
}

export interface ApiError {
  code: string;
  message: string;
}

/** The code and message of an API error body ({"error":{"code","message"}}), the message cut to 200 characters. */
export function apiError(body: string): ApiError {
  try {
    const parsed: unknown = JSON.parse(body);
    const err = (parsed as { error?: { code?: unknown; message?: unknown } } | null)?.error;
    return {
      code: typeof err?.code === 'string' ? err.code : '',
      message: typeof err?.message === 'string' ? err.message.trim().slice(0, 200) : '',
    };
  } catch {
    return { code: '', message: '' };
  }
}
