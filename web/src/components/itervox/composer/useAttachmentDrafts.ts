import { useCallback, useEffect, useRef, useState } from 'react';
import { UnauthorizedError } from '../../../auth/UnauthorizedError';
import {
  discardAttachment,
  MAX_ATTACHMENT_BYTES,
  MAX_ATTACHMENTS_PER_REQUEST,
  uploadAttachment,
} from '../../../queries/attachments';
import { attachmentName, pastedTextName } from './composerModel';

/** One file in a composer: uploading, ready (an id the request names) or failed. */
export interface DraftFile {
  key: string;
  name: string;
  type: string;
  size: number;
  status: 'uploading' | 'ready' | 'error';
  id?: string;
  error?: string;
  /** An object URL of a local image, for its thumbnail. */
  preview?: string;
  /** The text of a long paste, so it can go back into the text box. */
  pastedText?: string;
}

export interface AttachmentDrafts {
  files: readonly DraftFile[];
  /** Ids of the uploaded files, in order. */
  ids: string[];
  /** A file is still uploading. */
  busy: boolean;
  addFiles: (files: Iterable<File>) => void;
  addPastedText: (text: string) => void;
  /** Removes a file (and its upload). */
  remove: (key: string) => void;
  /** Removes a pasted text's file and returns its text. */
  takeBack: (key: string) => string;
  /** Forgets every file after a send claimed them. */
  clear: () => void;
}

let seq = 0;

/**
 * The files of one composer: each is uploaded as soon as it is added, so a
 * send only names ids. Removing a file discards its upload; a send that
 * claimed them calls clear().
 */
export function useAttachmentDrafts(): AttachmentDrafts {
  const [files, setFiles] = useState<DraftFile[]>([]);
  const pasted = useRef(0);
  const filesRef = useRef(files);
  useEffect(() => {
    filesRef.current = files;
  }, [files]);

  const patch = useCallback((key: string, p: Partial<DraftFile>) => {
    setFiles((list) => list.map((f) => (f.key === key ? { ...f, ...p } : f)));
  }, []);

  const add = useCallback(
    (blob: Blob, name: string, pastedText?: string) => {
      const key = `f${String(++seq)}`;
      const tooMany = filesRef.current.length >= MAX_ATTACHMENTS_PER_REQUEST;
      const tooBig = blob.size > MAX_ATTACHMENT_BYTES;
      const draft: DraftFile = {
        key,
        name,
        type: blob.type,
        size: blob.size,
        status: tooBig || tooMany ? 'error' : 'uploading',
        error: tooBig
          ? 'larger than 10 MB'
          : tooMany
            ? `at most ${String(MAX_ATTACHMENTS_PER_REQUEST)} files`
            : undefined,
        preview: blob.type.startsWith('image/') ? URL.createObjectURL(blob) : undefined,
        pastedText,
      };
      setFiles((list) => [...list, draft]);
      if (draft.status === 'error') return;
      uploadAttachment(blob, name).then(
        (a) => {
          patch(key, { status: 'ready', id: a.id, name: a.name, size: a.size });
        },
        (err: unknown) => {
          if (err instanceof UnauthorizedError) return;
          patch(key, {
            status: 'error',
            error: err instanceof Error ? err.message : 'upload failed',
          });
        },
      );
    },
    [patch],
  );

  const addFiles = useCallback(
    (list: Iterable<File>) => {
      for (const f of list) add(f, attachmentName(f.name, f.type));
    },
    [add],
  );

  const addPastedText = useCallback(
    (text: string) => {
      pasted.current += 1;
      add(new Blob([text], { type: 'text/plain' }), pastedTextName(pasted.current), text);
    },
    [add],
  );

  const drop = useCallback((f: DraftFile | undefined) => {
    if (!f) return;
    if (f.preview) URL.revokeObjectURL(f.preview);
    if (f.id) void discardAttachment(f.id).catch(() => undefined);
  }, []);

  const remove = useCallback(
    (key: string) => {
      drop(filesRef.current.find((f) => f.key === key));
      setFiles((list) => list.filter((f) => f.key !== key));
    },
    [drop],
  );

  const takeBack = useCallback(
    (key: string) => {
      const text = filesRef.current.find((f) => f.key === key)?.pastedText ?? '';
      remove(key);
      return text;
    },
    [remove],
  );

  const clear = useCallback(() => {
    for (const f of filesRef.current) if (f.preview) URL.revokeObjectURL(f.preview);
    setFiles([]);
  }, []);

  // Uploads no send claimed are left for the daemon's sweep; the
  // thumbnails go now.
  useEffect(
    () => () => {
      for (const f of filesRef.current) if (f.preview) URL.revokeObjectURL(f.preview);
    },
    [],
  );

  return {
    files,
    ids: files.flatMap((f) => (f.status === 'ready' && f.id ? [f.id] : [])),
    busy: files.some((f) => f.status === 'uploading'),
    addFiles,
    addPastedText,
    remove,
    takeBack,
    clear,
  };
}
