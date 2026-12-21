import { plainButtonClass } from '../ui/button/buttonRecipe';
import { sourceTarget } from '../../lib/suggestion';
import type { InputSuggestion } from '../../types/schemas';

const SEND_BUTTON = plainButtonClass('primary', 'md', { pill: true });
const EDIT_BUTTON = plainButtonClass('secondary', 'md', { pill: true });
const SOURCE_PILL = 'pill pill-neutral pill-sm max-w-full truncate';

export interface SuggestedAnswerProps {
  identifier: string;
  suggestion: InputSuggestion;
  /** Dashboard replies are off (agent.inline_input): show the draft only. */
  inlineInput: boolean;
  /** A reply for this issue is in flight. */
  sending: boolean;
  /** Send the draft as it is (the ordinary provide-input reply). */
  onSend: () => void;
  /** Put the draft in the reply box to change it first. */
  onEdit: () => void;
  /** Open an issue the draft names as a source; plain text without it. */
  onOpenSource?: (identifier: string) => void;
}

// A waiting question's drafted answer (suggest_input, docs/design/manager.md
// §4.4): the text, who drafted it and what it relied on, with Send (as it
// is) and Edit (in the reply box). A draft never answers anything itself:
// Send is the same provide-input reply a person types, so the run resumes
// only when someone presses it. Callers wrap it in operator scope.
export function SuggestedAnswer({
  identifier,
  suggestion,
  inlineInput,
  sending,
  onSend,
  onEdit,
  onOpenSource,
}: SuggestedAnswerProps) {
  // Keyed by text: the daemon sends each source once; a repeat is dropped here too.
  const sources = Array.from(new Set(suggestion.sources));
  return (
    <div
      data-testid="suggested-answer"
      className="border-theme-accent/30 bg-theme-accent-soft space-y-2 rounded-[14px] border p-3"
    >
      <div className="flex flex-wrap items-center gap-2 text-xs">
        <span className="pill pill-accent pill-sm">Suggested answer</span>
        {suggestion.draftedBy && (
          <span className="text-theme-text-secondary">drafted by {suggestion.draftedBy}</span>
        )}
      </div>
      <p className="text-theme-text text-sm break-words whitespace-pre-wrap">{suggestion.text}</p>
      {sources.length > 0 && (
        <ul
          aria-label={`Sources for the suggested answer on ${identifier}`}
          className="flex flex-wrap gap-1.5"
        >
          {sources.map((source) => {
            const target = sourceTarget(source);
            return (
              <li key={source} className="max-w-full">
                {target.kind === 'link' ? (
                  <a
                    href={target.href}
                    target="_blank"
                    rel="noopener noreferrer"
                    className={SOURCE_PILL}
                    title={target.href}
                  >
                    {target.label}
                  </a>
                ) : target.kind === 'issue' && onOpenSource ? (
                  <button
                    type="button"
                    className={SOURCE_PILL}
                    onClick={() => {
                      onOpenSource(target.identifier);
                    }}
                  >
                    {target.label}
                  </button>
                ) : (
                  <span className={SOURCE_PILL} title={source}>
                    {target.label}
                  </span>
                )}
              </li>
            );
          })}
        </ul>
      )}
      {inlineInput ? (
        <p
          data-testid="suggested-answer-inline-notice"
          className="text-theme-text-secondary text-xs"
        >
          Dashboard replies are off: post the answer as a comment on the issue in your tracker.
        </p>
      ) : (
        <div className="flex flex-wrap items-center gap-1.5">
          <button
            type="button"
            data-testid="suggested-answer-send"
            className={SEND_BUTTON}
            aria-label={`Send the suggested answer to ${identifier}`}
            disabled={sending}
            onClick={onSend}
          >
            Send
          </button>
          <button
            type="button"
            data-testid="suggested-answer-edit"
            className={EDIT_BUTTON}
            aria-label={`Edit the suggested answer for ${identifier}`}
            onClick={onEdit}
          >
            Edit
          </button>
        </div>
      )}
    </div>
  );
}
