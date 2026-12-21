import { useState } from 'react';
import { useCancelIssue } from '../../../queries/issues';
import { useItervoxStore } from '../../../store/itervoxStore';
import { plainButtonClass } from '../../ui/button/buttonRecipe';
import { ISSUE_PAUSE_LINES } from '../../../lib/haltModel';
import { StopConfirmDialog } from '../halt/StopConfirmDialog';
import { RequireScope } from '../RequireScope';

const PAUSE_CLASS = plainButtonClass('secondary', 'lg', { pill: true, extra: 'font-semibold' });

/**
 * #375 — pause this issue from the phone: its agent stops now and the issue
 * stays paused (workspace and branch kept) until someone resumes it. The
 * optional reason is recorded on the paused issue with who asked
 * (POST .../issues/{identifier}/cancel {"reason"}, through the hub proxy).
 * Operator scope; shown while the issue runs.
 */
export function MobileIssuePause({ identifier }: { identifier: string }) {
  const running = useItervoxStore(
    (s) => s.snapshot?.running.some((r) => r.identifier === identifier) ?? false,
  );
  const [open, setOpen] = useState(false);
  const pause = useCancelIssue();
  if (!running) return null;
  return (
    <RequireScope scope="operator">
      <section aria-label="Pause this issue" className="grid">
        <button
          type="button"
          className={PAUSE_CLASS}
          onClick={() => {
            setOpen(true);
          }}
        >
          ⏸ Pause this issue
        </button>
      </section>
      {open && (
        <StopConfirmDialog
          title={`Pause ${identifier}?`}
          lines={ISSUE_PAUSE_LINES}
          confirmLabel="Pause"
          pendingLabel="Pausing…"
          pending={pause.isPending}
          onConfirm={(reason) => {
            // The pause is optimistic (the run leaves `running` at once), so
            // the confirm closes now; a refusal rolls it back and says why.
            setOpen(false);
            pause.mutate({ identifier, reason });
          }}
          onClose={() => {
            setOpen(false);
          }}
        />
      )}
    </RequireScope>
  );
}
