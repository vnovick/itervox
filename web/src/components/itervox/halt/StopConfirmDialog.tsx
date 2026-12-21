import { useId, useState } from 'react';
import { Modal, ModalFooter } from '../../ui/modal';
import { FIELD_CLASS } from '../../ui/Input/fieldClass';
import { plainButtonClass } from '../../ui/button/buttonRecipe';
import { STOP_REASON_MAX_BYTES, reasonBytes } from '../../../lib/haltModel';

const CANCEL = plainButtonClass('secondary', 'lg');
const CONFIRM = plainButtonClass('destructive', 'lg', { extra: 'font-semibold' });

/**
 * #375 — the confirm step of a stop: the daemon halt (HaltDialog, the
 * phone's project Halt) and a person's pause of one issue. It says what
 * happens, takes an optional reason (the daemon keeps at most
 * STOP_REASON_MAX_BYTES, checked here before sending), and stays open while
 * the request runs; the caller closes it on success, so a refused stop can be
 * sent again at once.
 */
export function StopConfirmDialog({
  title,
  context,
  lines,
  confirmLabel,
  pendingLabel,
  pending,
  onConfirm,
  onClose,
}: {
  title: string;
  /** Where it was opened from, shown above the title. */
  context?: string;
  /** What the stop does, one short sentence each. */
  lines: readonly string[];
  confirmLabel: string;
  pendingLabel: string;
  pending: boolean;
  /** Called with the reason as typed ('' when none). */
  onConfirm: (reason: string) => void;
  onClose: () => void;
}) {
  const titleId = useId();
  const reasonId = useId();
  const errorId = useId();
  const [reason, setReason] = useState('');
  const tooLong = reasonBytes(reason) > STOP_REASON_MAX_BYTES;

  return (
    <Modal
      isOpen
      onClose={onClose}
      showCloseButton={false}
      padded
      className="max-w-md"
      ariaLabelledBy={titleId}
    >
      <form
        data-testid="stop-confirm"
        onSubmit={(e) => {
          e.preventDefault();
          if (tooLong || pending) return;
          onConfirm(reason);
        }}
      >
        {context && <p className="eyebrow text-theme-text-secondary mb-1.5">{context}</p>}
        <p id={titleId} className="text-theme-text text-[17px] font-semibold tracking-[-0.01em]">
          {title}
        </p>
        <ul className="text-theme-text-secondary mt-2.5 list-disc space-y-1 pl-5 text-sm leading-normal">
          {lines.map((line) => (
            <li key={line}>{line}</li>
          ))}
        </ul>
        <label htmlFor={reasonId} className="field-label mt-4">
          Reason (optional)
        </label>
        <input
          id={reasonId}
          type="text"
          value={reason}
          onChange={(e) => {
            setReason(e.target.value);
          }}
          placeholder="e.g. agents are pushing broken builds"
          aria-invalid={tooLong || undefined}
          aria-describedby={tooLong ? errorId : undefined}
          className={`${FIELD_CLASS} h-9`}
        />
        {tooLong && (
          <p id={errorId} role="alert" className="text-theme-danger-text mt-1 text-xs">
            The reason is too long: {STOP_REASON_MAX_BYTES} bytes at most.
          </p>
        )}
        <ModalFooter>
          <button type="button" onClick={onClose} className={CANCEL}>
            Cancel
          </button>
          <button type="submit" disabled={tooLong || pending} className={CONFIRM}>
            {pending ? pendingLabel : confirmLabel}
          </button>
        </ModalFooter>
      </form>
    </Modal>
  );
}
