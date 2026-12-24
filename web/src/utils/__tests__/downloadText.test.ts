import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { DOWNLOAD_URL_TTL_MS, downloadText } from '../downloadText';

describe('downloadText', () => {
  const create = vi.fn(() => 'blob:http://127.0.0.1:8090/x');
  const revoke = vi.fn();
  beforeEach(() => {
    vi.useFakeTimers();
    create.mockClear();
    revoke.mockClear();
    vi.stubGlobal('URL', { ...URL, createObjectURL: create, revokeObjectURL: revoke });
  });
  afterEach(() => {
    vi.useRealTimers();
    vi.unstubAllGlobals();
  });

  it('clicks a download link and keeps its URL alive past the click', () => {
    const click = vi.spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(() => {});
    downloadText('logs-ENG-1.txt', 'line 1\nline 2');
    expect(create).toHaveBeenCalledTimes(1);
    const a = click.mock.contexts[0] as HTMLAnchorElement;
    expect(a.download).toBe('logs-ENG-1.txt');
    expect(a.href).toBe('blob:http://127.0.0.1:8090/x');
    // WebKit fetches the blob after the click: not revoked yet.
    expect(revoke).not.toHaveBeenCalled();
    vi.advanceTimersByTime(DOWNLOAD_URL_TTL_MS);
    expect(revoke).toHaveBeenCalledWith('blob:http://127.0.0.1:8090/x');
    click.mockRestore();
  });
});
