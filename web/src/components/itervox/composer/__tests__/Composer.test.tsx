// The composer: a long paste becomes an attached text file (and can go
// back inline), pasted / dropped / picked files are uploaded at once and
// shown as chips, links stay as typed, Cmd+Enter sends.
import { beforeEach, describe, expect, it, vi } from 'vitest';
import { act, fireEvent, screen, waitFor } from '@testing-library/react';
import { useState } from 'react';
import { render } from '../../../../test/render';
import { Composer } from '../Composer';
import { useAttachmentDrafts } from '../useAttachmentDrafts';
import { LARGE_PASTE_CHARS } from '../composerModel';

vi.mock('../../../../auth/authedFetch', () => ({ authedFetch: vi.fn() }));
import { authedFetch } from '../../../../auth/authedFetch';
const mockFetch = vi.mocked(authedFetch);

interface Call {
  url: string;
  method: string;
  body: unknown;
}
let calls: Call[] = [];
let uploadFails = false;
let sent = 0;

function Harness() {
  const [value, setValue] = useState('');
  const d = useAttachmentDrafts();
  return (
    <>
      <Composer
        id="c"
        aria-label="Message"
        value={value}
        onChange={setValue}
        drafts={d}
        onSubmit={() => {
          sent += 1;
        }}
      />
      <output data-testid="ids">{d.ids.join(',')}</output>
      <output data-testid="value">{value}</output>
      <button type="button" onClick={d.clear}>
        Clear files
      </button>
    </>
  );
}

beforeEach(() => {
  calls = [];
  uploadFails = false;
  sent = 0;
  let n = 0;
  mockFetch.mockReset();
  mockFetch.mockImplementation((input: RequestInfo | URL, init?: RequestInit) => {
    const url = input as string;
    calls.push({ url, method: init?.method ?? 'GET', body: init?.body });
    if (url.startsWith('/api/v1/attachments?')) {
      if (uploadFails) {
        return Promise.resolve(
          new Response(
            JSON.stringify({
              error: { code: 'attachment_type', message: 'only images, PDFs and text' },
            }),
            {
              status: 415,
              headers: { 'Content-Type': 'application/json' },
            },
          ),
        );
      }
      n += 1;
      const name = decodeURIComponent(url.split('name=')[1] ?? '');
      return Promise.resolve(
        new Response(
          JSON.stringify({ id: `00000000000000a${String(n)}`, name, type: 'text/plain', size: 10 }),
          {
            status: 201,
            headers: { 'Content-Type': 'application/json' },
          },
        ),
      );
    }
    return Promise.resolve(new Response(null, { status: 204 }));
  });
  vi.stubGlobal(
    'URL',
    Object.assign(URL, { createObjectURL: vi.fn(() => 'blob:x'), revokeObjectURL: vi.fn() }),
  );
});

function paste(el: HTMLElement, data: { text?: string; files?: File[] }) {
  const event = new Event('paste', { bubbles: true, cancelable: true });
  Object.assign(event, {
    clipboardData: {
      files: data.files ?? [],
      getData: (t: string) => (t === 'text/plain' ? (data.text ?? '') : ''),
    },
  });
  act(() => {
    el.dispatchEvent(event);
  });
  return event;
}

describe('Composer', () => {
  it('attaches a long paste as a text file, and can put it back inline', async () => {
    render(<Harness />);
    const box = screen.getByRole('textbox', { name: 'Message' });
    const long = 'stack trace line\n'.repeat(Math.ceil(LARGE_PASTE_CHARS / 10));
    const ev = paste(box, { text: long });
    expect(ev.defaultPrevented).toBe(true);
    await waitFor(() => {
      expect(screen.getByTestId('ids').textContent).toBe('00000000000000a1');
    });
    const upload = calls.find((c) => c.url.startsWith('/api/v1/attachments?'));
    expect(upload?.url).toBe('/api/v1/attachments?name=pasted-text-1.txt');
    expect(upload?.method).toBe('POST');
    expect(screen.getByText(/\d+ lines/)).toBeInTheDocument();
    expect(screen.getByTestId('value').textContent).toBe('');

    fireEvent.click(screen.getByRole('button', { name: 'Insert as text' }));
    expect(screen.getByTestId('value').textContent).toBe(long);
    expect(screen.queryByTestId('attachment-chip')).not.toBeInTheDocument();
    await waitFor(() => {
      expect(
        calls.some(
          (c) => c.method === 'DELETE' && c.url === '/api/v1/attachments/00000000000000a1',
        ),
      ).toBe(true);
    });
  });

  it('leaves a short paste and links to the text box', () => {
    render(<Harness />);
    const ev = paste(screen.getByRole('textbox', { name: 'Message' }), {
      text: 'see https://example.com/spec',
    });
    expect(ev.defaultPrevented).toBe(false);
    expect(calls).toHaveLength(0);
  });

  it('uploads pasted screenshots and picked files, and shows a failure on the chip', async () => {
    render(<Harness />);
    const shot = new File([new Uint8Array([137, 80, 78, 71])], 'image.png', { type: 'image/png' });
    paste(screen.getByRole('textbox', { name: 'Message' }), { files: [shot] });
    await waitFor(() => {
      expect(screen.getByTestId('ids').textContent).not.toBe('');
    });
    expect(calls[0].url).toMatch(/name=pasted-image-\d{8}-\d{6}\.png$/);
    expect(calls[0].body).toBe(shot);
    expect(document.querySelector('[data-testid="attachment-chip"] img')).not.toBeNull();

    uploadFails = true;
    const log = new File(['boom'], 'build.log', { type: 'text/plain' });
    fireEvent.change(screen.getByTestId('composer-file-input'), { target: { files: [log] } });
    await waitFor(() => {
      expect(screen.getByText('only images, PDFs and text')).toBeInTheDocument();
    });
    const chips = screen.getAllByTestId('attachment-chip');
    expect(chips[1]).toHaveAttribute('data-status', 'error');
    fireEvent.click(screen.getByRole('button', { name: 'Remove build.log' }));
    expect(screen.getAllByTestId('attachment-chip')).toHaveLength(1);
  });

  it('takes dropped files, refuses one over 10 MB, and sends on Cmd+Enter', async () => {
    render(<Harness />);
    const big = new File(['x'], 'huge.txt', { type: 'text/plain' });
    Object.defineProperty(big, 'size', { value: 11 * 1024 * 1024 });
    const small = new File(['ok'], 'notes.md', { type: 'text/markdown' });
    fireEvent.drop(screen.getByTestId('composer'), {
      dataTransfer: { files: [big, small], types: ['Files'] },
    });
    await waitFor(() => {
      expect(screen.getByTestId('ids').textContent).toBe('00000000000000a1');
    });
    expect(screen.getByText('larger than 10 MB')).toBeInTheDocument();
    expect(calls.filter((c) => c.url.startsWith('/api/v1/attachments?'))).toHaveLength(1);

    fireEvent.keyDown(screen.getByRole('textbox', { name: 'Message' }), {
      key: 'Enter',
      metaKey: true,
    });
    expect(sent).toBe(1);
    fireEvent.click(screen.getByRole('button', { name: 'Clear files' }));
    expect(screen.queryByTestId('attachment-chip')).not.toBeInTheDocument();
  });
});
