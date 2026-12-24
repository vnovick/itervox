// Files attached to a task or to a plan's conversation (internal/server/
// attachments.go). An upload is staged and named by id in the request that
// claims it (New task, Draft plan, Continue planning). Every request goes
// through apiRequest → authedFetch; a file is read back as a blob (the
// bearer token cannot ride on an <img src>).
//
// POST   /api/v1/attachments?name=…                 operator
// DELETE /api/v1/attachments/{id}                   operator
// GET    /api/v1/issues/{identifier}/attachments     operator
// GET    /api/v1/issues/{identifier}/attachments/{id} operator

import { useQuery } from '@tanstack/react-query';
import { apiRequest } from '../auth/apiRequest';
import { authedFetch } from '../auth/authedFetch';
import { AttachmentSchema, AttachmentsResponseSchema, type Attachment } from '../types/schemas';

/** Matches internal/attachments MaxBytes. */
export const MAX_ATTACHMENT_BYTES = 10 * 1024 * 1024;
/** Matches issueplan.MaxAttachmentsPerRound / attachments.MaxPerRequest. */
export const MAX_ATTACHMENTS_PER_REQUEST = 20;

const enc = encodeURIComponent;

export const ISSUE_ATTACHMENTS_KEY = (identifier: string) =>
  ['issueAttachments', identifier] as const;

/** Uploads one file; the daemon keeps it until a request claims it. */
export async function uploadAttachment(file: Blob, name: string): Promise<Attachment> {
  const { data } = await apiRequest(`/api/v1/attachments?name=${enc(name)}`, {
    op: 'upload',
    method: 'POST',
    body: file,
    contentType: file.type || 'application/octet-stream',
    retryOnBusy: false,
  });
  return AttachmentSchema.parse(data);
}

/** Removes an upload no request claimed (a chip removed before sending). */
export async function discardAttachment(id: string): Promise<void> {
  await apiRequest(`/api/v1/attachments/${enc(id)}`, {
    op: 'remove upload',
    method: 'DELETE',
    retryOnBusy: false,
  });
}

/** The files claimed into an issue. */
export function useIssueAttachments(identifier: string, enabled = true) {
  return useQuery({
    queryKey: ISSUE_ATTACHMENTS_KEY(identifier),
    enabled: enabled && identifier !== '',
    queryFn: async (): Promise<Attachment[]> => {
      const { data } = await apiRequest(`/api/v1/issues/${enc(identifier)}/attachments`, {
        op: 'attachments fetch',
      });
      return AttachmentsResponseSchema.parse(data).attachments;
    },
    staleTime: 30_000,
  });
}

/** The path of one of an issue's files. */
export function attachmentPath(identifier: string, id: string): string {
  return `/api/v1/issues/${enc(identifier)}/attachments/${enc(id)}`;
}

/** Reads one of an issue's files as a blob. */
export async function fetchAttachmentBlob(identifier: string, id: string): Promise<Blob> {
  const res = await authedFetch(attachmentPath(identifier, id));
  if (!res.ok) throw new Error(`attachment fetch failed: ${String(res.status)}`);
  return res.blob();
}

/** An object URL of one of an issue's images, for a thumbnail. */
export function useAttachmentImage(identifier: string, id: string, enabled: boolean) {
  return useQuery({
    queryKey: ['attachmentImage', identifier, id] as const,
    enabled: enabled && identifier !== '' && id !== '',
    queryFn: async (): Promise<string> =>
      URL.createObjectURL(await fetchAttachmentBlob(identifier, id)),
    staleTime: Infinity,
    gcTime: 5 * 60_000,
  });
}

/** Opens one of an issue's files in a new tab, read with the token. */
export async function openAttachment(identifier: string, id: string): Promise<void> {
  const url = URL.createObjectURL(await fetchAttachmentBlob(identifier, id));
  window.open(url, '_blank', 'noopener');
  // The new tab has its own reference by then.
  setTimeout(() => {
    URL.revokeObjectURL(url);
  }, 60_000);
}

/** "340 KB", "2.1 MB" (matches attachments.HumanSize). */
export function humanSize(n: number): string {
  if (n >= 1024 * 1024) return `${(n / (1024 * 1024)).toFixed(1)} MB`;
  if (n >= 1024) return `${String(Math.round(n / 1024))} KB`;
  return `${String(n)} bytes`;
}
