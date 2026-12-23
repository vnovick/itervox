import { afterEach, describe, expect, it, vi } from 'vitest';
import { configureApiContext } from '../../auth/apiBase';
import { openLiveTerminalWindow } from '../liveTerminalWindow';

afterEach(() => {
  configureApiContext('/');
});

describe('openLiveTerminalWindow', () => {
  function fakeWindow(features?: unknown) {
    return {
      __ITERVOX_DESKTOP_FEATURES__: features,
      location: { assign: vi.fn() },
      open: vi.fn(),
    } as unknown as Window & {
      location: { assign: ReturnType<typeof vi.fn> };
      open: ReturnType<typeof vi.fn>;
    };
  }

  it('asks the desktop app through its intercepted navigation, from the origin root', () => {
    configureApiContext('/hub/p/web/');
    const win = fakeWindow(['companion_window', 'live_terminal_window']);
    expect(openLiveTerminalWindow('itervox-abc123', win)).toBe(true);
    expect(win.location.assign).toHaveBeenCalledWith(
      '/__itervox/open-live-terminal?id=itervox-abc123',
    );
    expect(win.open).not.toHaveBeenCalled();
    // The id is encoded, never spliced in raw.
    openLiveTerminalWindow('a&b=c', win);
    expect(win.location.assign).toHaveBeenLastCalledWith(
      '/__itervox/open-live-terminal?id=a%26b%3Dc',
    );
  });

  it('does nothing in a browser or an app without the feature', () => {
    for (const features of [undefined, [], ['companion_window'], 'live_terminal_window']) {
      const win = fakeWindow(features);
      expect(openLiveTerminalWindow('itervox-abc123', win)).toBe(false);
      expect(win.location.assign).not.toHaveBeenCalled();
      expect(win.open).not.toHaveBeenCalled();
    }
  });

  it('does nothing without a session id', () => {
    const win = fakeWindow(['live_terminal_window']);
    expect(openLiveTerminalWindow('', win)).toBe(false);
    expect(win.location.assign).not.toHaveBeenCalled();
  });
});
