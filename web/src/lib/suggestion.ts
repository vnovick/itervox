// A drafted answer's sources (suggest_input, docs/design/manager.md §4.4):
// what the manager relied on, as it passed them — an issue identifier, a
// research id (`<kind>:<key>`, e.g. `issue:DEMO-12`, `plan:DEMO-3`) or a
// link. The daemon bounds and redacts them; it does not check them, so only
// an http(s) URL becomes a link, and only an issue identifier opens an issue.

export type SourceTarget =
  | { kind: 'link'; href: string; label: string }
  | { kind: 'issue'; identifier: string; label: string }
  | { kind: 'text'; label: string };

// The research item kinds whose key starts with the issue they belong to.
const ISSUE_KINDS = new Set(['issue', 'plan', 'handoff']);
const RESEARCH_KINDS = new Set(['issue', 'plan', 'handoff', 'pr', 'memory', 'answer']);
const IDENTIFIER = /^[A-Za-z][A-Za-z0-9_]*-\d+$/;
const MAX_LABEL = 48;

function httpURL(value: string): URL | null {
  try {
    const url = new URL(value);
    return url.protocol === 'https:' || url.protocol === 'http:' ? url : null;
  } catch {
    return null;
  }
}

function shorten(label: string): string {
  return label.length > MAX_LABEL ? `${label.slice(0, MAX_LABEL - 1)}…` : label;
}

function linkLabel(url: URL): string {
  const path = url.pathname.replace(/\/+$/, '');
  return shorten(`${url.host}${path}`);
}

/** sourceTarget classifies one source for display. */
export function sourceTarget(source: string): SourceTarget {
  const value = source.trim();
  const direct = httpURL(value);
  if (direct) return { kind: 'link', href: direct.href, label: linkLabel(direct) };
  if (IDENTIFIER.test(value)) return { kind: 'issue', identifier: value, label: value };
  const colon = value.indexOf(':');
  if (colon > 0) {
    const kind = value.slice(0, colon).toLowerCase();
    const key = value.slice(colon + 1).trim();
    if (RESEARCH_KINDS.has(kind)) {
      const url = httpURL(key);
      if (url) return { kind: 'link', href: url.href, label: linkLabel(url) };
      const identifier = key.split(/[/#\s]/, 1)[0] ?? '';
      if (ISSUE_KINDS.has(kind) && IDENTIFIER.test(identifier)) {
        const label = kind === 'issue' ? identifier : `${kind} ${identifier}`;
        return { kind: 'issue', identifier, label };
      }
    }
  }
  return { kind: 'text', label: shorten(value) };
}
