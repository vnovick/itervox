import { useState } from 'react';
import type { Plan, PlanRound } from '../../../types/schemas';
import MarkdownPanel from '../MarkdownPanel';
import { PlanAttachmentList } from './PlanAttachmentList';

/** Rounds shown before "Show earlier rounds". */
const SHOWN_ROUNDS = 3;

function Who({ children }: { children: string }) {
  return <p className="eyebrow text-theme-muted mb-1">{children}</p>;
}

/** Who answered a round, and where when it was not the dashboard (#409). */
function answeredBy(via: string | undefined): string {
  if (via === 'slack') return 'You · in Slack';
  if (via === 'tracker') return 'You · in the tracker';
  return 'You';
}

function Round({ identifier, round, n }: { identifier: string; round: PlanRound; n: number }) {
  const answered = round.questions.filter((q) => (round.answers?.[q.id] ?? '').trim() !== '');
  return (
    <li className="space-y-2" data-testid={`plan-round-${String(n)}`}>
      <div className="border-theme-line rounded-xl border px-3 py-2">
        <Who>{`Planner · v${String(round.revision)}`}</Who>
        {round.reply && <MarkdownPanel>{round.reply}</MarkdownPanel>}
        {round.summary && !round.reply && (
          <p className="text-theme-text-secondary text-xs">{round.summary}</p>
        )}
        {round.questions.length > 0 && (
          <ul className="mt-1 space-y-1">
            {round.questions.map((q) => (
              <li key={q.id} className="text-xs">
                <span className="text-theme-text-secondary">{q.text}</span>{' '}
                <span className="text-theme-text font-medium whitespace-pre-line">
                  → {round.answers?.[q.id]?.trim() || 'no answer'}
                </span>
              </li>
            ))}
          </ul>
        )}
      </div>
      {(round.message || round.attachments.length > 0 || answered.length > 0) && (
        <div className="bg-theme-accent-soft ml-6 rounded-xl px-3 py-2">
          <Who>{answeredBy(round.via)}</Who>
          {round.message ? (
            <MarkdownPanel>{round.message}</MarkdownPanel>
          ) : (
            <p className="text-theme-muted text-xs">
              Answered {String(answered.length)} question(s).
            </p>
          )}
          <div className="mt-1.5">
            <PlanAttachmentList identifier={identifier} files={round.attachments} />
          </div>
        </div>
      )}
    </li>
  );
}

/**
 * The planning conversation so far: each round's planner turn (what it
 * said, what it asked, how it was answered) and the operator's reply
 * (message, files), oldest first, the latest few shown; then what the
 * planner said to the latest round.
 */
export function PlanConversation({ identifier, plan }: { identifier: string; plan: Plan }) {
  const [all, setAll] = useState(false);
  const rounds = plan.rounds;
  if (rounds.length === 0 && !plan.reply && !plan.note && plan.attachments.length === 0)
    return null;
  const hidden = all ? 0 : Math.max(0, rounds.length - SHOWN_ROUNDS);
  return (
    <section aria-label="Planning conversation" className="space-y-2">
      <h4 className="eyebrow text-theme-muted">
        {rounds.length > 0
          ? `Conversation · ${String(rounds.length)} round${rounds.length === 1 ? '' : 's'}`
          : 'Conversation'}
      </h4>
      {(plan.note || plan.attachments.length > 0) && (
        <div className="bg-theme-accent-soft ml-6 rounded-xl px-3 py-2">
          <Who>You (to start)</Who>
          {plan.note && <MarkdownPanel>{plan.note}</MarkdownPanel>}
          <PlanAttachmentList identifier={identifier} files={plan.attachments} />
        </div>
      )}
      {hidden > 0 && (
        <button
          type="button"
          className="text-theme-accent text-xs hover:underline"
          onClick={() => {
            setAll(true);
          }}
        >
          Show {String(hidden)} earlier round{hidden === 1 ? '' : 's'}
        </button>
      )}
      <ol className="space-y-3">
        {rounds.map((r, i) =>
          i < hidden ? null : (
            <Round
              key={`${String(r.revision)}-${String(i)}`}
              identifier={identifier}
              round={r}
              n={i + 1}
            />
          ),
        )}
      </ol>
      {plan.reply && plan.status !== 'drafting' && (
        <div className="border-theme-accent rounded-xl border px-3 py-2" data-testid="plan-reply">
          <Who>{`Planner · v${String(plan.revision ?? 1)}`}</Who>
          <MarkdownPanel>{plan.reply}</MarkdownPanel>
        </div>
      )}
    </section>
  );
}
