import { companionHref, type CompanionMode } from '../pages/Companion/companionPath';

/** The desktop app's feature flag for its companion window. */
export const COMPANION_WINDOW_FEATURE = 'companion_window';
/** The same-origin path the desktop app intercepts (and cancels) to open the window. */
export const DESKTOP_OPEN_COMPANION_PATH = '/__itervox/open-companion';

type DesktopWindow = Window & { __ITERVOX_DESKTOP_FEATURES__?: string[] };

/**
 * Opens the issue's plan & review companion in its own window. Inside the
 * desktop app (it advertises `companion_window` in
 * `window.__ITERVOX_DESKTOP_FEATURES__`) this is a full navigation to
 * `/__itervox/open-companion?id=…` from the origin root, even under a hub
 * basename: the app cancels it and opens or focuses its companion window.
 * Anywhere else the companion page opens in a new browser tab.
 */
export function openCompanionWindow(
  identifier: string,
  mode?: CompanionMode,
  win: Window = window,
): void {
  const features = (win as DesktopWindow).__ITERVOX_DESKTOP_FEATURES__;
  if (Array.isArray(features) && features.includes(COMPANION_WINDOW_FEATURE)) {
    const m = mode ? `&mode=${mode}` : '';
    win.location.assign(`${DESKTOP_OPEN_COMPANION_PATH}?id=${encodeURIComponent(identifier)}${m}`);
    return;
  }
  win.open(companionHref(identifier, mode), '_blank', 'noopener');
}
