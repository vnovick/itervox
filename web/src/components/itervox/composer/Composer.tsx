import { useRef, useState, type ClipboardEvent, type DragEvent, type KeyboardEvent } from 'react';
import { Textarea } from '../../ui/Textarea';
import { AttachmentChips } from './AttachmentChips';
import { isLargePaste } from './composerModel';
import type { AttachmentDrafts } from './useAttachmentDrafts';

/** What the file picker offers: what the daemon keeps. */
const ACCEPT =
  'image/png,image/jpeg,image/gif,image/webp,application/pdf,text/*,.md,.txt,.log,.json,.csv,.yaml,.yml,.xml,.html,.diff,.patch';

export interface ComposerProps {
  id: string;
  value: string;
  onChange: (value: string) => void;
  drafts: AttachmentDrafts;
  placeholder?: string;
  rows?: number;
  invalid?: boolean;
  disabled?: boolean;
  /** Cmd/Ctrl+Enter. */
  onSubmit?: () => void;
  'aria-label'?: string;
  'aria-describedby'?: string;
}

/**
 * A text box that takes what people paste: a long paste becomes an attached
 * text file (it can go back inline), pasted or dropped screenshots and
 * files are uploaded and shown as chips, and links stay as they are. The
 * uploads' ids ride with the text when it is sent (drafts.ids).
 */
export function Composer({
  id,
  value,
  onChange,
  drafts,
  placeholder,
  rows = 4,
  invalid,
  disabled,
  onSubmit,
  ...aria
}: ComposerProps) {
  const picker = useRef<HTMLInputElement>(null);
  const box = useRef<HTMLTextAreaElement>(null);
  const [over, setOver] = useState(false);

  const onPaste = (e: ClipboardEvent<HTMLTextAreaElement>) => {
    const files = Array.from(e.clipboardData.files);
    if (files.length > 0) {
      e.preventDefault();
      drafts.addFiles(files);
      return;
    }
    const text = e.clipboardData.getData('text/plain');
    if (isLargePaste(text)) {
      e.preventDefault();
      drafts.addPastedText(text);
    }
  };
  const onDrop = (e: DragEvent<HTMLDivElement>) => {
    setOver(false);
    if (e.dataTransfer.files.length === 0) return;
    e.preventDefault();
    drafts.addFiles(Array.from(e.dataTransfer.files));
  };
  const onKeyDown = (e: KeyboardEvent<HTMLTextAreaElement>) => {
    if (onSubmit && e.key === 'Enter' && (e.metaKey || e.ctrlKey)) {
      e.preventDefault();
      onSubmit();
    }
  };
  const inline = (key: string) => {
    const text = drafts.takeBack(key);
    const el = box.current;
    const at = el ? el.selectionStart : value.length;
    onChange(value.slice(0, at) + text + value.slice(at));
  };

  return (
    <div
      data-testid="composer"
      className={`space-y-1.5 rounded-xl ${over ? 'ring-theme-accent ring-2' : ''}`}
      onDragOver={(e) => {
        if (e.dataTransfer.types.includes('Files')) {
          e.preventDefault();
          setOver(true);
        }
      }}
      onDragLeave={() => {
        setOver(false);
      }}
      onDrop={onDrop}
    >
      <Textarea
        id={id}
        ref={box}
        rows={rows}
        value={value}
        invalid={invalid}
        disabled={disabled}
        placeholder={placeholder}
        onPaste={onPaste}
        onKeyDown={onKeyDown}
        onChange={(e) => {
          onChange(e.target.value);
        }}
        {...aria}
      />
      <AttachmentChips files={drafts.files} onRemove={drafts.remove} onInline={inline} />
      <div className="flex flex-wrap items-center gap-2 text-[11px]">
        <button
          type="button"
          disabled={disabled}
          className="text-theme-accent hover:underline disabled:opacity-50"
          onClick={() => picker.current?.click()}
        >
          📎 Attach files
        </button>
        <span className="text-theme-muted">
          Paste or drop screenshots, logs and long text; links stay as they are.
        </span>
        <input
          ref={picker}
          type="file"
          multiple
          accept={ACCEPT}
          className="hidden"
          data-testid="composer-file-input"
          onChange={(e) => {
            if (e.target.files) drafts.addFiles(Array.from(e.target.files));
            e.target.value = '';
          }}
        />
      </div>
    </div>
  );
}
