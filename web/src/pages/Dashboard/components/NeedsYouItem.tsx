import type {
  useAnswerNeedsPerson,
  useDismissInput,
  useDismissNeedsPerson,
  useProvideInput,
} from '../../../queries/issues';
import { InputReplyBox } from '../../../components/itervox/InputReplyBox';
import { PipelineChangeNotice } from '../../../components/itervox/PipelineChangeNotice';
import { RequireScope } from '../../../components/itervox/RequireScope';
import { SuggestedAnswer } from '../../../components/itervox/SuggestedAnswer';
import { plainButtonClass } from '../../../components/ui/button/buttonRecipe';
import { FIELD_CLASS } from '../../../components/ui/Input/fieldClass';
import { NEEDS_YOU_KIND_LABEL, isDecision } from '../../../lib/needsYou';
import type { NeedsYouRow } from '../../../types/schemas';

// NEEDS_PERSON_ANSWER_MAX_BYTES mirrors the daemon's needsPersonAnswerMaxBytes.
const NEEDS_PERSON_ANSWER_MAX_BYTES = 8000;
const encoder = new TextEncoder();
function utf8Bytes(s: string): number {
  return encoder.encode(s).length;
}

const ACTION_BUTTON = plainButtonClass('secondary', 'md', { pill: true });
const PRIMARY_ACTION_BUTTON = plainButtonClass('primary', 'md', { pill: true });

const KIND_PILL: Record<NeedsYouRow['kind'], string> = {
  question: 'pill pill-accent',
  approval: 'pill pill-warn',
  'pipeline-change': 'pill pill-danger',
  'needs-person': 'pill pill-warn',
};

export interface NeedsYouItemProps {
  row: NeedsYouRow;
  /** How long it has waited ("2h 14m"); undefined when unknown. */
  wait: string | undefined;
  inlineInput: boolean;
  replyOpen: boolean;
  onToggleReply: () => void;
  onOpen: () => void;
  /** Open an issue a drafted answer names as a source. */
  onOpenSource: (identifier: string) => void;
  draft: string;
  onDraftChange: (draft: string) => void;
  provideInput: ReturnType<typeof useProvideInput>;
  dismissInput: ReturnType<typeof useDismissInput>;
  /** Dismisses a needs-person row (#389). */
  dismissNeedsPerson: ReturnType<typeof useDismissNeedsPerson>;
  /** Answers a needs-person row (#387). */
  answerNeedsPerson: ReturnType<typeof useAnswerNeedsPerson>;
  sending: boolean;
  dismissing: boolean;
}

// One row of the "Needs you" lane: the wait, the issue, the kind, the one
// line it is stuck on, and the existing answer paths — a question opens the
// shared InputReplyBox; an approval (or a held pipeline push) is decided
// with the same "approve" / "reject" provide-input answer the phone and
// `itervox approve` send. A question with a drafted answer (suggest_input)
// offers Send, Edit and Write your own; all three end in the same
// provide-input reply. A needs-person row (#389, #387) waits on no run: a
// person reads it and answers it (the daemon posts the answer on the issue)
// or dismisses it. Operator scope; the daemon enforces it.
export function NeedsYouItem({
  row,
  wait,
  inlineInput,
  replyOpen,
  onToggleReply,
  onOpen,
  onOpenSource,
  draft,
  onDraftChange,
  provideInput,
  dismissInput,
  dismissNeedsPerson,
  answerNeedsPerson,
  sending,
  dismissing,
}: NeedsYouItemProps) {
  const id = row.identifier;
  const decision = isDecision(row.kind);
  const needsPerson = row.kind === 'needs-person';
  // The daemon caps an answer at 8000 UTF-8 bytes of its trimmed text, not
  // characters (#387).
  const answerBytes = needsPerson ? utf8Bytes(draft.trim()) : 0;
  const answerTooLong = answerBytes > NEEDS_PERSON_ANSWER_MAX_BYTES;
  const replyId = needsPerson ? `needs-you-reply-${id}-${row.key ?? ''}` : `needs-you-reply-${id}`;
  const suggestion = decision || needsPerson ? undefined : row.suggestion;
  // Edit keeps anything already typed; Write your own clears an untouched draft.
  const editSuggestion = () => {
    if (suggestion && draft.trim() === '') onDraftChange(suggestion.text);
    if (!replyOpen) onToggleReply();
  };
  const writeOwn = () => {
    if (suggestion && draft === suggestion.text) onDraftChange('');
    onToggleReply();
  };
  return (
    <li data-testid={`needs-you-item-${id}`} className="glass-card px-3 py-2.5">
      <div className="flex flex-wrap items-center gap-x-2.5 gap-y-1.5">
        <span
          data-testid="needs-you-wait"
          className="text-theme-warning-text w-[4.5rem] shrink-0 font-mono text-xs font-semibold tabular-nums"
          title={row.waitingSince ? `Waiting since ${row.waitingSince}` : undefined}
        >
          {wait ?? '—'}
        </span>
        <span className="text-theme-text font-mono text-xs font-medium">{id}</span>
        <span className={KIND_PILL[row.kind]}>
          {NEEDS_YOU_KIND_LABEL[row.kind]}
          {needsPerson && row.personKind ? ` · ${row.personKind}` : ''}
        </span>
        <div className="min-w-0 flex-1">
          {row.title && <span className="text-theme-text-secondary mr-2 text-xs">{row.title}</span>}
          <span className="text-theme-text text-sm break-words">{row.summary}</span>
        </div>
        <div className="flex flex-shrink-0 flex-wrap items-center gap-1.5">
          <RequireScope scope="operator">
            {needsPerson ? (
              <>
                <button
                  type="button"
                  className={PRIMARY_ACTION_BUTTON}
                  aria-label={`Answer the item on ${id}`}
                  aria-expanded={replyOpen}
                  aria-controls={replyId}
                  disabled={!row.key || row.answerPending}
                  onClick={() => {
                    // #387: a failed answer is kept by the daemon; offer it again.
                    if (!replyOpen && draft === '' && row.answer) onDraftChange(row.answer);
                    onToggleReply();
                  }}
                >
                  Answer
                </button>
                <button
                  type="button"
                  className={ACTION_BUTTON}
                  aria-label={`Dismiss ${id}`}
                  disabled={dismissing || !row.key}
                  onClick={() => {
                    if (row.key) dismissNeedsPerson.mutate({ identifier: id, key: row.key });
                  }}
                >
                  Dismiss
                </button>
              </>
            ) : decision ? (
              <>
                <button
                  type="button"
                  className={PRIMARY_ACTION_BUTTON}
                  aria-label={`Approve ${id}`}
                  disabled={sending}
                  onClick={() => {
                    provideInput.mutate({ identifier: id, message: 'approve' });
                  }}
                >
                  Approve
                </button>
                <button
                  type="button"
                  className={ACTION_BUTTON}
                  aria-label={`Reject ${id}`}
                  disabled={sending}
                  onClick={() => {
                    provideInput.mutate({ identifier: id, message: 'reject' });
                  }}
                >
                  Reject
                </button>
              </>
            ) : (
              <button
                type="button"
                className={PRIMARY_ACTION_BUTTON}
                aria-label={suggestion ? `Write your own answer to ${id}` : `Answer ${id}`}
                aria-expanded={replyOpen}
                aria-controls={replyId}
                onClick={suggestion ? writeOwn : onToggleReply}
              >
                {suggestion ? 'Write your own' : 'Answer'}
              </button>
            )}
          </RequireScope>
          <button
            type="button"
            className={ACTION_BUTTON}
            aria-label={`Open ${id}`}
            onClick={onOpen}
          >
            Open
          </button>
        </div>
      </div>
      {row.kind === 'pipeline-change' && (
        <div className="mt-2">
          <PipelineChangeNotice identifier={id} />
        </div>
      )}
      {suggestion && (
        <RequireScope scope="operator">
          <div className="mt-2">
            <SuggestedAnswer
              identifier={id}
              suggestion={suggestion}
              inlineInput={inlineInput}
              sending={sending}
              onSend={() => {
                provideInput.mutate({ identifier: id, message: suggestion.text });
              }}
              onEdit={editSuggestion}
              onOpenSource={onOpenSource}
            />
          </div>
        </RequireScope>
      )}
      {needsPerson && row.answerPending && (
        <p className="text-theme-text-secondary mt-2 text-xs">Posting your answer on the issue…</p>
      )}
      {needsPerson && row.answerError && !row.answerPending && (
        <p role="alert" className="text-theme-danger-text mt-2 text-xs">
          {row.answerError}
        </p>
      )}
      {replyOpen && needsPerson && row.key && (
        <RequireScope scope="operator">
          <form
            id={replyId}
            className="mt-2 space-y-2"
            onSubmit={(e) => {
              e.preventDefault();
              const message = draft.trim();
              if (message && row.key)
                answerNeedsPerson.mutate({ identifier: id, key: row.key, message });
            }}
          >
            <textarea
              aria-label={`Your answer to the item on ${id}`}
              placeholder="Type your answer… (posted as a comment on the issue)"
              className={`${FIELD_CLASS} rounded-[14px] py-2.5`}
              rows={3}
              value={draft}
              onChange={(e) => {
                onDraftChange(e.target.value);
              }}
            />
            <p className="text-theme-text-secondary text-xs">
              The issue keeps running; its next run reads the answer.
            </p>
            {answerTooLong && (
              <p role="alert" className="text-theme-danger-text text-xs">
                The answer is {answerBytes.toLocaleString()} bytes; the most is{' '}
                {NEEDS_PERSON_ANSWER_MAX_BYTES.toLocaleString()}.
              </p>
            )}
            <button
              type="submit"
              className={PRIMARY_ACTION_BUTTON}
              disabled={sending || draft.trim() === '' || answerTooLong}
            >
              Send answer
            </button>
          </form>
        </RequireScope>
      )}
      {replyOpen && !decision && !needsPerson && (
        <div id={replyId} className="mt-2 space-y-2">
          <RequireScope scope="operator">
            <InputReplyBox
              identifier={id}
              inlineInput={inlineInput}
              draft={draft}
              onDraftChange={onDraftChange}
              provideInputMutation={provideInput}
              dismissInputMutation={dismissInput}
              sending={sending}
              dismissing={dismissing}
              nameWithIdentifier
            />
          </RequireScope>
        </div>
      )}
    </li>
  );
}
