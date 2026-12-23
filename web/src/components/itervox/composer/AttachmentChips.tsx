import { humanSize } from '../../../queries/attachments';
import { lineCount } from './composerModel';
import type { DraftFile } from './useAttachmentDrafts';

/**
 * The files of a composer, as chips: a thumbnail for an image, the name,
 * size or line count, the upload's state, and remove; a long paste can go
 * back into the text box as text.
 */
export function AttachmentChips({
  files,
  onRemove,
  onInline,
}: {
  files: readonly DraftFile[];
  onRemove: (key: string) => void;
  /** Absent: pasted text cannot go back inline. */
  onInline?: (key: string) => void;
}) {
  if (files.length === 0) return null;
  return (
    <ul className="flex flex-wrap gap-1.5" aria-label="Attached files">
      {files.map((f) => (
        <li
          key={f.key}
          data-testid="attachment-chip"
          data-status={f.status}
          className={`flex max-w-full items-center gap-1.5 rounded-lg border px-2 py-1 text-[11px] ${
            f.status === 'error'
              ? 'border-theme-danger text-theme-danger-text'
              : 'border-theme-line text-theme-text-secondary'
          }`}
        >
          {f.preview ? (
            <img src={f.preview} alt="" className="h-6 w-6 rounded object-cover" />
          ) : (
            <span aria-hidden="true">{f.pastedText !== undefined ? '¶' : '📄'}</span>
          )}
          <span className="text-theme-text max-w-[14rem] truncate" title={f.name}>
            {f.name}
          </span>
          <span className="text-theme-muted whitespace-nowrap">
            {f.status === 'uploading'
              ? 'uploading…'
              : f.status === 'error'
                ? (f.error ?? 'failed')
                : f.pastedText !== undefined
                  ? lineCount(f.pastedText)
                  : humanSize(f.size)}
          </span>
          {onInline && f.pastedText !== undefined && (
            <button
              type="button"
              className="text-theme-accent hover:underline"
              onClick={() => {
                onInline(f.key);
              }}
            >
              Insert as text
            </button>
          )}
          <button
            type="button"
            aria-label={`Remove ${f.name}`}
            className="text-theme-muted hover:text-theme-text px-0.5"
            onClick={() => {
              onRemove(f.key);
            }}
          >
            ×
          </button>
        </li>
      ))}
    </ul>
  );
}
