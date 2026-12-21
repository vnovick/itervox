import { useState } from 'react';
import { useItervoxStore } from '../../../store/itervoxStore';
import { ConfirmModal } from '../../../components/ui/modal/ConfirmModal';
import { useSetDispatchPause } from '../../../queries/dispatch';
import { plainButtonClass } from '../../../components/ui/button/buttonRecipe';
import { HALT_STOPPED_SHOWN, haltResumeLine } from '../../../lib/haltModel';
import { stopTimeLabel } from '../../../lib/pauseReasonLabel';
import type { DispatchPauseRow } from '../../../types/schemas';

const RESUME_CLASS = plainButtonClass('secondary', 'md', {
  pill: true,
  extra: 'min-h-9 flex-shrink-0 text-[13px]',
});
const ID_CLASS = 'font-mono font-semibold underline-offset-2 hover:underline';
const EMPTY_STOPPED: readonly string[] = [];

/**
 * #375 — the daemon is halted. Shown instead of the dispatch-paused chip on
 * the LiveOps strip (as its first, full-width row) and on the phone view: why,
 * who halted (operator and admin tokens only), since when, and the issues it
 * stopped, each opening its detail, where it is resumed. Operators get
 * Resume dispatch, which ends the halt; the stopped issues stay paused.
 */
export function HaltedBanner({
  halt,
  canOperate,
  context,
}: {
  halt: DispatchPauseRow;
  canOperate: boolean;
  context?: string;
}) {
  const select = useItervoxStore((s) => s.setSelectedIdentifier);
  const stopped = halt.stopped ?? EMPTY_STOPPED;
  const shown = stopped.slice(0, HALT_STOPPED_SHOWN);
  const more = stopped.length - shown.length;
  const since = stopTimeLabel(halt.pausedAt);
  return (
    <div
      role="alert"
      data-testid="dispatch-halted"
      className="banner-danger order-first flex basis-full flex-wrap items-center gap-x-3 gap-y-2"
    >
      <div className="min-w-0 flex-1 space-y-0.5">
        <p>
          <strong className="font-semibold">Halted.</strong> Every running agent was stopped and
          nothing starts until dispatch is resumed.
        </p>
        <p className="text-[13px] break-words" data-testid="dispatch-halted-meta">
          {halt.reason ? `“${halt.reason}”` : 'No reason given'}
          {halt.by && ` · by ${halt.by}`}
          {since && (
            <>
              {' · since '}
              <time dateTime={halt.pausedAt}>{since}</time>
            </>
          )}
        </p>
        {stopped.length > 0 && (
          <p className="text-[13px]" data-testid="dispatch-halted-stopped">
            {'Stopped: '}
            {shown.map((id, i) => (
              <span key={id}>
                {i > 0 && ', '}
                <button
                  type="button"
                  className={ID_CLASS}
                  aria-label={`Open ${id}`}
                  onClick={() => {
                    select(id);
                  }}
                >
                  {id}
                </button>
              </span>
            ))}
            {more > 0 && ` and ${String(more)} more`}. Each stays paused until it is resumed.
          </p>
        )}
      </div>
      {canOperate && <HaltResumeButton context={context} stopped={stopped.length} />}
    </div>
  );
}

/** Resume dispatch, which ends the halt, after a confirm. */
function HaltResumeButton({ context, stopped }: { context?: string; stopped: number }) {
  const [confirming, setConfirming] = useState(false);
  const mutation = useSetDispatchPause();
  return (
    <>
      <button
        type="button"
        className={RESUME_CLASS}
        data-testid="halt-resume"
        disabled={mutation.isPending}
        onClick={() => {
          setConfirming(true);
        }}
      >
        Resume dispatch
      </button>
      <ConfirmModal
        isOpen={confirming}
        onClose={() => {
          setConfirming(false);
        }}
        onConfirm={() => {
          mutation.mutate(
            { paused: false },
            {
              onSettled: () => {
                setConfirming(false);
              },
            },
          );
        }}
        context={context}
        title="End the halt?"
        description={haltResumeLine(stopped)}
        confirmLabel="Resume dispatch"
        variant="primary"
        isPending={mutation.isPending}
        pendingLabel="Resuming…"
      />
    </>
  );
}
