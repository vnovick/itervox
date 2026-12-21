import { useHalt } from '../../../queries/dispatch';
import { useItervoxStore } from '../../../store/itervoxStore';
import { haltLines } from '../../../lib/haltModel';
import { StopConfirmDialog } from './StopConfirmDialog';

/**
 * #375 — the daemon halt's confirm step: what happens (every running agent
 * stops now, nothing starts until a resume, workspaces and branches are
 * kept) and an optional reason, then POST /api/v1/halt. It stays open when
 * the daemon refuses, so the halt can be sent again at once (the hook toasts
 * why). Opened from the LiveOps strip, the phone view and the command
 * palette through HaltDialogHost.
 */
export default function HaltDialog({
  context,
  onClose,
}: {
  /** Where it was opened from, shown above the title. */
  context?: string;
  onClose: () => void;
}) {
  const halt = useHalt();
  const running = useItervoxStore((s) => s.snapshot?.running.length ?? 0);
  return (
    <StopConfirmDialog
      title="Halt all agents?"
      context={context}
      lines={haltLines(running)}
      confirmLabel="Halt all agents"
      pendingLabel="Halting…"
      pending={halt.isPending}
      onConfirm={(reason) => {
        halt.mutate({ reason }, { onSuccess: onClose });
      }}
      onClose={onClose}
    />
  );
}
