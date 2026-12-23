// Attachments: an upload sends the file as the raw body with its type and
// returns the daemon's record; a staged upload is removed by id; an issue's
// files are listed; a file opens from a blob read with the token.
import { beforeEach, describe, expect, it, vi } from 'vitest';
import { renderHook, waitFor } from '@testing-library/react';
import type { ReactNode } from 'react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import {
  attachmentPath,
  discardAttachment,
  humanSize,
  openAttachment,
  uploadAttachment,
  useIssueAttachments,
} from '../attachments';

vi.mock('../../auth/authedFetch', () => ({ authedFetch: vi.fn() }));
import { authedFetch } from '../../auth/authedFetch';
const mockFetch = vi.mocked(authedFetch);

function json(body: unknown, status = 200): Promise<Response> {
  return Promise.resolve(
    new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } }),
  );
}

function wrapper({ children }: { children: ReactNode }) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return <QueryClientProvider client={client}>{children}</QueryClientProvider>;
}

beforeEach(() => {
  mockFetch.mockReset();
});

describe('attachments queries', () => {
  it('uploads the raw file with its type and parses the record', async () => {
    mockFetch.mockImplementation(() =>
      json({ id: '0123456789abcdef', name: 'shot one.png', type: 'image/png', size: 4 }, 201),
    );
    const file = new Blob([new Uint8Array([1, 2, 3, 4])], { type: 'image/png' });
    const a = await uploadAttachment(file, 'shot one.png');
    expect(a.id).toBe('0123456789abcdef');
    const [url, init] = mockFetch.mock.calls[0];
    expect(url).toBe('/api/v1/attachments?name=shot%20one.png');
    expect(init?.method).toBe('POST');
    expect(init?.body).toBe(file);
    expect(new Headers(init?.headers).get('Content-Type')).toBe('image/png');
  });

  it('surfaces a refusal with the daemon\u2019s message', async () => {
    mockFetch.mockImplementation(() =>
      json(
        {
          error: {
            code: 'attachment_type',
            message: 'only images, PDFs and UTF-8 text can be attached',
          },
        },
        415,
      ),
    );
    await expect(uploadAttachment(new Blob(['\u0000']), 'x.bin')).rejects.toThrow(
      'only images, PDFs and UTF-8 text',
    );
  });

  it('removes a staged upload and lists an issue\u2019s files', async () => {
    mockFetch.mockImplementation((input: RequestInfo | URL) =>
      (input as string).endsWith('/attachments')
        ? json({
            attachments: [
              { id: 'a', name: 'log.txt', file: 'log.txt', type: 'text/plain', size: 10 },
            ],
          })
        : Promise.resolve(new Response(null, { status: 204 })),
    );
    await discardAttachment('0123456789abcdef');
    expect(mockFetch.mock.calls[0][0]).toBe('/api/v1/attachments/0123456789abcdef');
    expect(mockFetch.mock.calls[0][1]?.method).toBe('DELETE');
    const { result } = renderHook(() => useIssueAttachments('ENG-1'), { wrapper });
    await waitFor(() => {
      expect(result.current.data).toHaveLength(1);
    });
    expect(attachmentPath('#12', 'a')).toBe('/api/v1/issues/%2312/attachments/a');
  });

  it('opens a file in a new tab from a blob read with the token', async () => {
    mockFetch.mockImplementation(() => Promise.resolve(new Response('hello', { status: 200 })));
    const create = vi.fn(() => 'blob:file');
    vi.stubGlobal('URL', Object.assign(URL, { createObjectURL: create, revokeObjectURL: vi.fn() }));
    const open = vi.spyOn(window, 'open').mockImplementation(() => null);
    await openAttachment('ENG-1', 'a');
    expect(create).toHaveBeenCalled();
    expect(open).toHaveBeenCalledWith('blob:file', '_blank', 'noopener');
    mockFetch.mockImplementation(() => Promise.resolve(new Response('', { status: 404 })));
    await expect(openAttachment('ENG-1', 'b')).rejects.toThrow('404');
  });

  it('sizes like the daemon', () => {
    expect(humanSize(512)).toBe('512 bytes');
    expect(humanSize(340 * 1024)).toBe('340 KB');
    expect(humanSize(2.5 * 1024 * 1024)).toBe('2.5 MB');
  });
});
