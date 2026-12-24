import { useScopeAllows } from '../../../hooks/useCallerScope';
import { humanSize, openAttachment, useAttachmentImage } from '../../../queries/attachments';
import { useToastStore } from '../../../store/toastStore';
import type { PlanAttachmentRef } from '../../../types/schemas';

function Thumb({ identifier, file }: { identifier: string; file: PlanAttachmentRef }) {
  const { data: src } = useAttachmentImage(identifier, file.id, true);
  if (!src) return <span aria-hidden="true">🖼</span>;
  return <img src={src} alt="" className="h-8 w-8 rounded object-cover" />;
}

/**
 * Files attached in the planning conversation: a thumbnail for an image
 * and the name, size; an operator opens one in a new tab (read with the
 * token). A viewer sees the names only: a file holds whatever was pasted.
 */
export function PlanAttachmentList({
  identifier,
  files,
}: {
  identifier: string;
  files: readonly PlanAttachmentRef[];
}) {
  const operator = useScopeAllows('operator');
  if (files.length === 0) return null;
  return (
    <ul className="flex flex-wrap gap-1.5" aria-label="Attached files">
      {files.map((f) => {
        const label = (
          <>
            {operator && f.type.startsWith('image/') ? (
              <Thumb identifier={identifier} file={f} />
            ) : (
              <span aria-hidden="true">{f.type.startsWith('image/') ? '🖼' : '📄'}</span>
            )}
            <span className="max-w-[14rem] truncate">{f.name}</span>
            <span className="text-theme-muted">{humanSize(f.size)}</span>
          </>
        );
        return (
          <li key={f.id}>
            {operator ? (
              <button
                type="button"
                title={`Open ${f.name}`}
                className="border-theme-line text-theme-text-secondary hover:border-theme-line-strong flex items-center gap-1.5 rounded-lg border px-2 py-1 text-[11px]"
                onClick={() => {
                  openAttachment(identifier, f.id).catch(() => {
                    useToastStore.getState().addToast(`${f.name} could not be opened`, 'error');
                  });
                }}
              >
                {label}
              </button>
            ) : (
              <span className="border-theme-line text-theme-text-secondary flex items-center gap-1.5 rounded-lg border px-2 py-1 text-[11px]">
                {label}
              </span>
            )}
          </li>
        );
      })}
    </ul>
  );
}
