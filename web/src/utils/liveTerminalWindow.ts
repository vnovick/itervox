/**
 * The desktop app's feature flag for opening a new session's live terminal
 * window (desktop/src-tauri/src/terminal_window.rs `FEATURE`).
 */
export const LIVE_TERMINAL_WINDOW_FEATURE = 'live_terminal_window';
/**
 * The same-origin path the desktop app intercepts (and cancels) to open the
 * window (terminal_window.rs `OPEN_LIVE_TERMINAL_PATH`).
 */
export const DESKTOP_OPEN_LIVE_TERMINAL_PATH = '/__itervox/open-live-terminal';

type DesktopWindow = Window & { __ITERVOX_DESKTOP_FEATURES__?: string[] };

/**
 * #278 — asks the desktop app to open the live terminal window of session
 * `id`, one the page has just started with New session. Inside an app that
 * advertises `live_terminal_window` in `window.__ITERVOX_DESKTOP_FEATURES__`
 * this is a full navigation to `/__itervox/open-live-terminal?id=…` from the
 * origin root, even under a hub basename: the app cancels it and opens or
 * focuses the session's window. Returns whether it asked; anywhere else (a
 * browser tab, an older app) it does nothing and returns false, and the
 * session stays in the dashboard as before.
 */
export function openLiveTerminalWindow(id: string, win: Window = window): boolean {
  const features = (win as DesktopWindow).__ITERVOX_DESKTOP_FEATURES__;
  if (!id || !Array.isArray(features) || !features.includes(LIVE_TERMINAL_WINDOW_FEATURE)) {
    return false;
  }
  win.location.assign(`${DESKTOP_OPEN_LIVE_TERMINAL_PATH}?id=${encodeURIComponent(id)}`);
  return true;
}
