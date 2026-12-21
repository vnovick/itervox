import { afterEach, describe, expect, it, vi } from 'vitest';
import { configureApiContext } from '../../auth/apiBase';
import { openCompanionWindow } from '../companionWindow';

afterEach(() => {
  configureApiContext('/');
});

describe('openCompanionWindow', () => {
  function fakeWindow(features?: string[]) {
    return {
      __ITERVOX_DESKTOP_FEATURES__: features,
      location: { assign: vi.fn() },
      open: vi.fn(),
    } as unknown as Window & {
      location: { assign: ReturnType<typeof vi.fn> };
      open: ReturnType<typeof vi.fn>;
    };
  }

  it('asks the desktop app through its intercepted navigation', () => {
    configureApiContext('/hub/p/web/');
    const win = fakeWindow(['companion_window']);
    openCompanionWindow('#12', 'plan', win);
    expect(win.location.assign).toHaveBeenCalledWith(
      '/__itervox/open-companion?id=%2312&mode=plan',
    );
    expect(win.open).not.toHaveBeenCalled();
    openCompanionWindow('ENG-1', undefined, win);
    expect(win.location.assign).toHaveBeenLastCalledWith('/__itervox/open-companion?id=ENG-1');
  });

  it('opens a browser tab without the desktop feature', () => {
    configureApiContext('/hub/p/web/');
    const win = fakeWindow(['something_else']);
    openCompanionWindow('#12', 'review', win);
    expect(win.open).toHaveBeenCalledWith(
      '/hub/p/web/companion/%2312?mode=review',
      '_blank',
      'noopener',
    );
    expect(win.location.assign).not.toHaveBeenCalled();
    const plain = fakeWindow();
    configureApiContext('/');
    openCompanionWindow('ENG-1', undefined, plain);
    expect(plain.open).toHaveBeenCalledWith('/companion/ENG-1', '_blank', 'noopener');
  });
});
