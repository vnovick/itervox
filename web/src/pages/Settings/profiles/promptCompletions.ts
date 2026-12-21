// Suggestion logic for the prompt editor's autocomplete (#87): which
// completion context the caret is in, what to suggest, and how a choice is
// inserted. Pure functions; the CodeMirror editor (#122) only wires them to
// @codemirror/autocomplete (see promptEditor/promptAutocomplete.ts).

import type { SkillsInventory } from '../../../types/schemas';
import type { SupportedBackend } from '../profileCommands';
import { backendItems } from './backendInventory';

export type CompletionKind = 'skill' | 'subagent' | 'prompt' | 'variable' | 'filter';

export interface Completion {
  /** What is inserted, e.g. `tdd`, `issue.title`, `downcase`. */
  label: string;
  kind: CompletionKind;
  /** One-line description. */
  detail?: string;
  /** Where it comes from: project, user, plugin:<name>, or Liquid. */
  source?: string;
}

/** The completion the caret is in. `start` is where the typed query begins. */
export interface CompletionContext {
  kind: 'reference' | 'variable' | 'filter';
  query: string;
  start: number;
  /** The character that opened a reference (`/` or `@`). */
  trigger?: '/' | '@';
}

const v = (label: string, detail: string): Completion => ({
  label,
  kind: 'variable',
  detail,
  source: 'Liquid',
});

/** The Liquid variables every profile prompt (SOUL, INSTRUCTIONS) gets. */
export const PROFILE_VARIABLES: readonly Completion[] = [
  v('issue.identifier', 'Issue identifier, e.g. ENG-12 or #42'),
  v('issue.title', 'Issue title'),
  v('issue.description', 'Issue description (Markdown)'),
  v('issue.state', 'Current tracker state'),
  v('issue.priority', 'Priority number (empty when unset)'),
  v('issue.labels', 'Labels, lower case'),
  v('issue.url', 'Link to the issue'),
  v('issue.branch_name', "The tracker's branch name for the issue"),
  v('issue.blocked_by', 'Blockers: id, identifier, state'),
  v('issue.comments', 'Comments: body, author_name, created_at'),
  v('issue.created_at', 'Creation time'),
  v('issue.updated_at', 'Last update time'),
  v('issue.id', "The tracker's internal issue ID"),
  v('attempt', 'Retry attempt number (empty on the first run)'),
  v('run.timestamp', "This run's timestamp"),
  v('run.handoff_path', 'Where this run writes its handoff file'),
  v('run.evidence_path', 'Where this run records evidence (require_evidence)'),
  v('run.pr_base_branch', 'Branch a pull request from this run targets'),
  v('run.port', "The workspace's TCP port (ITERVOX_PORT)"),
  v('run.previous_backend', 'Backend before a switch (empty otherwise)'),
  v('run.previous_profile', 'Profile before a switch (empty otherwise)'),
  v('run.switch_reason', 'Why the backend was switched'),
  v('run.limit_resets_at', "When the previous backend's limit resets"),
  v('project.context', 'Project context block: goal chain + approved brief (knowledge.enabled)'),
  v('project.brief', "The project's approved brief (empty without one)"),
  v('project.goal_chain', 'Initiative → project → milestone → parent issues'),
  v('project.slug', "The issue's project slug"),
  v('related', 'Related work block: other issues that matter here (related.enabled)'),
  v('related.list', 'Related work: the item lines only'),
  v('related.ids', 'Related work: the identifiers listed'),
];

/** Extra variables for automation instructions. */
export const TRIGGER_VARIABLES: readonly Completion[] = [
  v('trigger.type', 'Trigger type, e.g. cron or issue_entered_state'),
  v('trigger.fired_at', 'When the trigger fired'),
  v('trigger.automation_id', 'The automation that fired'),
  v('trigger.current_state', 'Issue state when it fired'),
  v('trigger.previous_state', 'Issue state before the change'),
  v('trigger.input_context', 'The question for input_required triggers'),
  v('trigger.error_message', 'The failure for run_failed triggers'),
  v('trigger.comment.body', 'The comment for tracker_comment_added'),
  v('trigger.comment.author_name', "The comment's author"),
  v('trigger.pr_url', 'Pull request URL, when known'),
  v('trigger.pr_branch', "Pull request's branch"),
  v('trigger.pr_base_branch', "Pull request's base branch"),
  v('trigger.resolved_blockers', 'Blockers that just resolved (blockers_resolved)'),
  v('trigger.pr_number', 'Pull request number'),
  v('trigger.head_sha', 'PR head commit the event is about (PR-event triggers)'),
  v('trigger.check_name', 'Check run name or status context (pr_check_completed)'),
  v('trigger.check_conclusion', 'Check conclusion, e.g. failure (pr_check_completed)'),
  v('trigger.mergeable_state', "PR's mergeable_state, e.g. dirty"),
  v('trigger.previous_mergeable_state', 'mergeable_state before the change'),
  v('trigger.review_author', 'Review author login (pr_review_submitted)'),
  v('trigger.review_state', 'Review state, e.g. changes_requested'),
  v('trigger.events', 'Events a PR lane coalesced into this run'),
  v('trigger.round', "The PR lane's round on this PR, from 1"),
  v('trigger.rounds_by_kind', 'PR lane rounds so far per kind'),
  v('trigger.previous_runs_on_head', 'PR lane runs already on this head'),
];

const f = (label: string, detail: string): Completion => ({
  label,
  kind: 'filter',
  detail,
  source: 'Liquid',
});

/** Common Liquid filters, suggested after `|` inside `{{ … }}`. */
export const LIQUID_FILTERS: readonly Completion[] = [
  f('default', 'Fallback when empty: default: "none"'),
  f('downcase', 'Lower case'),
  f('upcase', 'Upper case'),
  f('replace', 'Replace text: replace: "#", ""'),
  f('remove', 'Remove text: remove: "#"'),
  f('strip', 'Trim whitespace'),
  f('truncate', 'Shorten: truncate: 200'),
  f('join', 'Join a list: join: ", "'),
  f('size', 'Length of a list or text'),
  f('first', 'First item of a list'),
  f('last', 'Last item of a list'),
  f('escape', 'HTML-escape'),
];

/** Characters a reference (skill or subagent name) may contain. */
const REFERENCE_RE = /(^|[\s(])([/@])([\w.:-]*)$/;

/** Returns the completion context at caret, or null when there is none. */
export function completionContext(text: string, caret: number): CompletionContext | null {
  const before = text.slice(0, caret);
  const open = before.lastIndexOf('{{');
  if (open >= 0 && !before.slice(open).includes('}}')) {
    const inner = before.slice(open + 2);
    if (inner.includes('\n')) return null;
    const pipe = inner.lastIndexOf('|');
    if (pipe >= 0) {
      const tail = inner.slice(pipe + 1);
      const query = tail.trimStart();
      if (/[^\w]/.test(query)) return null; // past the filter name (its arguments)
      return { kind: 'filter', query, start: caret - query.length };
    }
    const query = inner.trimStart();
    if (/[^\w.]/.test(query)) return null;
    return { kind: 'variable', query, start: caret - query.length };
  }
  const m = REFERENCE_RE.exec(before.slice(Math.max(0, caret - 80)));
  if (!m) return null;
  const query = m[3];
  return { kind: 'reference', query, start: caret - query.length, trigger: m[2] as '/' | '@' };
}

/**
 * Skills, subagents and Codex prompts from the inventory, deduplicated by
 * kind and name. With a backend, only what that backend can use (#123; see
 * backendInventory.ts); a Codex prompt is inserted as `prompts:<name>`.
 */
export function referenceCompletions(
  inv: SkillsInventory | null | undefined,
  backend?: SupportedBackend,
): Completion[] {
  return backendItems(inv, backend).map((item) => ({
    label: item.kind === 'prompt' ? `prompts:${item.name}` : item.name,
    kind: item.kind,
    detail: item.description,
    source: item.source,
  }));
}

/** The candidates for a context. */
export function candidatesFor(
  ctx: CompletionContext,
  references: readonly Completion[],
  variables: readonly Completion[],
): readonly Completion[] {
  switch (ctx.kind) {
    case 'reference':
      return references;
    case 'variable':
      return variables;
    case 'filter':
      return LIQUID_FILTERS;
  }
}

/** Matching candidates: prefix matches first, then substring matches. */
export function matchCompletions(
  items: readonly Completion[],
  query: string,
  limit = 8,
): Completion[] {
  const q = query.toLowerCase();
  const prefix: Completion[] = [];
  const contains: Completion[] = [];
  for (const item of items) {
    const label = item.label.toLowerCase();
    if (label.startsWith(q)) prefix.push(item);
    else if (q !== '' && label.includes(q)) contains.push(item);
  }
  return [...prefix, ...contains].slice(0, limit);
}

/** The rest of the word after the caret, per context. */
const WORD_AFTER: Record<CompletionContext['kind'], RegExp> = {
  reference: /^[\w.:-]*/,
  variable: /^[\w.]*/,
  filter: /^\w*/,
};

/** One edit: replace [from, to) with insert, then put the caret at caret. */
export interface CompletionEdit {
  from: number;
  to: number;
  insert: string;
  caret: number;
}

/**
 * The edit that inserts item for ctx: what replaces which range, and where
 * the caret lands. The editor applies it as one transaction.
 */
export function completionEdit(
  text: string,
  caret: number,
  ctx: CompletionContext,
  item: Completion,
  selectionEnd = caret,
): CompletionEdit {
  let insert = item.label;
  // Replace the selection and the rest of the word the caret is in, so a
  // caret inside `/td|d` or `{{ |issue.ti` never leaves the old text behind.
  // The word's characters depend on the context, so punctuation that
  // belongs to the template (a filter's `:`, a `-}}` closer) is kept.
  const end = Math.max(caret, selectionEnd);
  const word = WORD_AFTER[ctx.kind].exec(text.slice(end))?.[0] ?? '';
  const after = text.slice(end + word.length);
  if (ctx.kind === 'variable' || ctx.kind === 'filter') {
    const lead = text.slice(0, ctx.start);
    if (lead.endsWith('{{') || lead.endsWith('|')) insert = ' ' + insert;
    if (ctx.kind === 'variable' && !/^\s*(\||-?}})/.test(after)) insert += ' }}';
  } else if (!/^\s/.test(after)) {
    insert += ' ';
  }
  return { from: ctx.start, to: end + word.length, insert, caret: ctx.start + insert.length };
}

/** Inserts item for ctx, returning the new text and caret. */
export function applyCompletion(
  text: string,
  caret: number,
  ctx: CompletionContext,
  item: Completion,
  selectionEnd = caret,
): { text: string; caret: number } {
  const edit = completionEdit(text, caret, ctx, item, selectionEnd);
  return {
    text: text.slice(0, edit.from) + edit.insert + text.slice(edit.to),
    caret: edit.caret,
  };
}
