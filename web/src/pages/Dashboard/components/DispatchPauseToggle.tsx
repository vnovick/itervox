import { useState } from 'react';
import { useItervoxStore } from '../../../store/itervoxStore';
import { useUIStore } from '../../../store/uiStore';
import { ConfirmModal } from '../../../components/ui/modal/ConfirmModal';
import { useSetDispatchPause } from '../../../queries/dispatch';
import { OpsChip } from './OpsChip';
import { HaltedBanner } from './HaltedBanner';
import {
  DISPATCH_PAUSE_CAPABILITY,
  HALT_CAPABILITY,
  dispatchPausedLabel,
} from './dispatchPauseModel';
import { useScopeAllows } from '../../../hooks/useCallerScope';
import { plainButtonClass } from '../../../components/ui/button/buttonRecipe';

// #213 — the daemon-wide dispatch pause on the LiveOps strip: a "Pause
// dispatch" button while dispatch runs, a danger chip plus "Resume" while it
// is paused. Both ask for confirmation first. Hidden on daemons that do not
// advertise the dispatch_pause capability.
// #375 — beside it, "Halt all agents" for operators: every running agent
// stops now and nothing starts until a resume (HaltDialog confirms). While
// halted, the halted banner takes the place of the chip and the toggle.

const BUTTON_CLASS = plainButtonClass('secondary', 'md', {
  pill: true,
  extra: 'min-h-9 flex-shrink-0 text-[13px]',
});
const HALT_BUTTON_CLASS = plainButtonClass('glass-danger', 'md', {
  pill: true,
  extra: 'min-h-9 flex-shrink-0 text-[13px] font-semibold',
});

export function DispatchPauseToggle({ context }: { context?: string } = {}) {
  const supported = useItervoxStore(
    (s) => s.snapshot?.capabilities?.includes(DISPATCH_PAUSE_CAPABILITY) ?? false,
  );
  const haltable = useItervoxStore(
    (s) => s.snapshot?.capabilities?.includes(HALT_CAPABILITY) ?? false,
  );
  const halt = useItervoxStore((s) =>
    s.snapshot?.dispatchPaused?.halt ? s.snapshot.dispatchPaused : null,
  );
  // #214 — pause/resume and the halt are operator scope; a viewer sees only
  // the state.
  const canOperate = useScopeAllows('operator');
  if (!supported) return null;
  if (halt) return <HaltedBanner halt={halt} canOperate={canOperate} context={context} />;
  if (!canOperate) return <DispatchPausedChip />;
  return (
    <>
      <DispatchPauseControl context={context} />
      {haltable && <HaltButton context={context} />}
    </>
  );
}

/** Opens the halt confirm (HaltDialogHost). */
function HaltButton({ context }: { context?: string }) {
  const setHaltDialog = useUIStore((s) => s.setHaltDialog);
  return (
    <button
      type="button"
      className={HALT_BUTTON_CLASS}
      data-testid="halt-button"
      title="Stop every running agent now. Nothing starts until you resume."
      onClick={() => {
        setHaltDialog({ context });
      }}
    >
      Halt all agents
    </button>
  );
}

function DispatchPausedChip() {
  const paused = useItervoxStore((s) => s.snapshot?.dispatchPaused ?? null);
  return paused ? (
    <OpsChip
      danger
      testId="dispatch-paused-chip"
      label={dispatchPausedLabel(paused)}
      title="All dispatch is paused: running agents continue, nothing new starts."
    />
  ) : null;
}

function DispatchPauseControl({ context }: { context?: string }) {
  const paused = useItervoxStore((s) => s.snapshot?.dispatchPaused ?? null);
  const [confirming, setConfirming] = useState(false);
  const mutation = useSetDispatchPause();

  const pausing = paused === null;
  const confirm = () => {
    mutation.mutate(
      { paused: pausing },
      {
        onSettled: () => {
          setConfirming(false);
        },
      },
    );
  };

  return (
    <>
      {paused && (
        <OpsChip
          danger
          testId="dispatch-paused-chip"
          label={dispatchPausedLabel(paused)}
          title="All dispatch is paused: running agents continue, nothing new starts."
        />
      )}
      <button
        type="button"
        className={BUTTON_CLASS}
        data-testid="dispatch-pause-toggle"
        aria-pressed={!pausing}
        disabled={mutation.isPending}
        onClick={() => {
          setConfirming(true);
        }}
      >
        {pausing ? 'Pause dispatch' : 'Resume dispatch'}
      </button>
      <ConfirmModal
        isOpen={confirming}
        onClose={() => {
          setConfirming(false);
        }}
        onConfirm={confirm}
        context={context}
        title={pausing ? 'Pause all dispatch?' : 'Resume dispatch?'}
        description={
          pausing
            ? 'Running agents continue. Nothing new starts — no dispatch, retries, reviewers, automations or input resumes — until you resume.'
            : 'Waiting issues, retries, reviews and automations start again as slots allow.'
        }
        confirmLabel={pausing ? 'Pause dispatch' : 'Resume dispatch'}
        variant={pausing ? 'danger' : 'primary'}
        isPending={mutation.isPending}
        pendingLabel={pausing ? 'Pausing…' : 'Resuming…'}
      />
    </>
  );
}
