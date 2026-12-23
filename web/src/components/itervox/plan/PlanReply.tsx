import { useState } from 'react';
import { useContinuePlan } from '../../../queries/plan';
import type { Plan } from '../../../types/schemas';
import { plainButtonClass } from '../../ui/button/buttonRecipe';
import { Composer } from '../composer/Composer';
import { useAttachmentDrafts } from '../composer/useAttachmentDrafts';

const PRIMARY = plainButtonClass('primary', 'sm', { pill: true });
/** The daemon's cap on one message (issueplan.MaxNoteBytes). */
const MESSAGE_MAX = 16 * 1024;

/**
 * The operator's reply to the planner: a message (with pasted or dropped
 * screenshots, logs and long text as files) that goes with the answers to
 * the questions above. Continue planning asks for the next version; the
 * conversation goes on until the plan is approved.
 */
export function PlanReply({
  identifier,
  plan,
  answers,
  onSent,
}: {
  identifier: string;
  plan: Plan;
  /** The answer each current question gets: a pick, words, or the planner's pick. */
  answers: Record<string, string>;
  onSent: () => void;
}) {
  const cont = useContinuePlan(identifier);
  const drafts = useAttachmentDrafts();
  const [message, setMessage] = useState('');
  const tooLong = new TextEncoder().encode(message).length > MESSAGE_MAX;
  const disabled = cont.isPending || drafts.busy || tooLong;
  const id = `plan-reply-${identifier}`;
  const send = () => {
    if (disabled) return;
    cont.mutate(
      { answers, message, attachments: drafts.ids },
      {
        onSuccess: () => {
          setMessage('');
          drafts.clear();
          onSent();
        },
      },
    );
  };
  return (
    <section
      aria-label="Reply to the planner"
      className="border-theme-line space-y-2 border-t pt-3"
    >
      <label htmlFor={id} className="field-label block">
        Reply to the planner
      </label>
      <Composer
        id={id}
        rows={3}
        value={message}
        onChange={setMessage}
        drafts={drafts}
        invalid={tooLong}
        onSubmit={send}
        placeholder={
          plan.questions.length > 0
            ? 'Anything to add to your answers: ideas, constraints, what you want instead.'
            : 'Ask for changes, think out loud, push back on a step.'
        }
      />
      <div className="flex flex-wrap items-center gap-2">
        <button type="button" className={PRIMARY} disabled={disabled} onClick={send}>
          {cont.isPending ? 'Sending…' : 'Continue planning'}
        </button>
        <span className="text-theme-muted text-[11px]">
          {tooLong
            ? 'The message is longer than 16 KB: attach it as a file.'
            : 'Your answers and this message go to the planner, which drafts the next version. Approve when the plan is right.'}
        </span>
      </div>
    </section>
  );
}
