import { useState } from 'react';
import type { Plan } from '../../../types/schemas';
import { useScopeAllows } from '../../../hooks/useCallerScope';
import { useDiscardPlan, useDraftPlan } from '../../../queries/plan';
import { plainButtonClass } from '../../ui/button/buttonRecipe';
import { ConfirmButton } from '../../ui/button/ConfirmButton';
import { Composer } from '../composer/Composer';
import { useAttachmentDrafts } from '../composer/useAttachmentDrafts';

const SECONDARY = plainButtonClass('secondary', 'sm', { pill: true });
const PRIMARY = plainButtonClass('primary', 'sm', { pill: true });
/** The daemon's cap on the operator's guidance note (issueplan.MaxNoteBytes). */
const NOTE_MAX = 16 * 1024;

/**
 * The plan's actions: Draft plan / Redraft (a fresh conversation, with an
 * optional guidance note and files for the planner), Approve & dispatch, Split into sub-issues (one tracker
 * issue per step; Continue split after a partial one) and Discard. Approve
 * is enabled only for a draft and an operator token; viewers see it
 * disabled and nothing else. A split plan is not redrafted or approved.
 * Above Approve, one line says how many steps touch failure hotspots: it
 * informs and never blocks approval.
 */
export function PlanActions({
  identifier,
  plan,
  approving,
  onApprove,
  splitting = false,
  onSplit,
}: {
  identifier: string;
  plan: Plan | null;
  approving: boolean;
  onApprove: () => void;
  splitting?: boolean;
  onSplit?: () => void;
}) {
  const operator = useScopeAllows('operator');
  const draft = useDraftPlan(identifier);
  const discard = useDiscardPlan(identifier);
  const [noteOpen, setNoteOpen] = useState(false);
  const [note, setNote] = useState('');
  const files = useAttachmentDrafts();
  const noteTooLong = new TextEncoder().encode(note).length > NOTE_MAX;
  const status = plan?.status;
  const drafting = status === 'drafting';
  const split = status === 'split';
  const canApprove = operator && status === 'draft' && !approving && !splitting;
  const steps = plan?.steps.length ?? 0;
  const canSplit = operator && onSplit && status === 'draft' && steps >= 2 && !approving;
  const canResume = operator && onSplit && split && Boolean(plan?.error);
  const showApprove = plan !== null && status !== 'approved' && !split;
  const hotspotSteps = plan?.steps.filter((s) => s.hotspots.length > 0).length ?? 0;

  const startDraft = () => {
    if (files.busy || noteTooLong) return;
    draft.mutate(
      { note, attachments: files.ids },
      {
        onSuccess: () => {
          setNote('');
          files.clear();
          setNoteOpen(false);
        },
      },
    );
  };

  return (
    <div className="space-y-2" data-testid="plan-actions">
      {showApprove && hotspotSteps > 0 && (
        <p className="text-theme-warning-text text-xs" data-testid="plan-hotspots-line">
          {hotspotSteps === 1 ? '1 step touches' : `${String(hotspotSteps)} steps touch`} files
          where earlier agent runs went wrong.
        </p>
      )}
      <div className="flex flex-wrap items-center gap-2">
        {operator && !drafting && !split && (
          <>
            <button
              type="button"
              className={SECONDARY}
              disabled={draft.isPending || files.busy || noteTooLong}
              title={
                plan && plan.rounds.length > 0
                  ? 'Start the conversation over with a fresh draft'
                  : undefined
              }
              onClick={startDraft}
            >
              {draft.isPending ? 'Starting…' : plan ? 'Redraft' : 'Draft plan'}
            </button>
            <button
              type="button"
              className={SECONDARY}
              aria-expanded={noteOpen}
              onClick={() => {
                setNoteOpen((v) => !v);
              }}
            >
              {noteOpen ? 'Hide guidance' : 'Add guidance'}
            </button>
          </>
        )}
        {showApprove && (
          <button
            type="button"
            className={PRIMARY}
            disabled={!canApprove}
            title={
              !operator
                ? 'Approving needs an operator token'
                : status !== 'draft'
                  ? 'Only a draft plan can be approved'
                  : undefined
            }
            onClick={onApprove}
          >
            {approving ? 'Approving…' : 'Approve & dispatch'}
          </button>
        )}
        {(canSplit || canResume) && (
          <ConfirmButton
            label={canResume ? 'Continue split' : `Split into ${String(steps)} sub-issues`}
            confirmLabel={canResume ? 'Yes, continue' : `Yes, create ${String(steps)} issues`}
            pendingLabel="Splitting…"
            isPending={splitting}
            onConfirm={onSplit}
          />
        )}
        {operator && plan && (
          <ConfirmButton
            label={drafting ? 'Cancel draft' : 'Discard'}
            confirmLabel="Yes, discard"
            pendingLabel="Discarding…"
            isPending={discard.isPending}
            onConfirm={() => {
              discard.mutate();
            }}
          />
        )}
      </div>
      {operator && noteOpen && !drafting && (
        <div className="space-y-1">
          <label htmlFor={`plan-note-${identifier}`} className="field-label">
            Guidance for the planner (optional)
          </label>
          <Composer
            id={`plan-note-${identifier}`}
            value={note}
            rows={3}
            drafts={files}
            invalid={noteTooLong}
            onChange={setNote}
            onSubmit={startDraft}
            placeholder="e.g. keep the change inside the Jira client"
          />
        </div>
      )}
    </div>
  );
}
