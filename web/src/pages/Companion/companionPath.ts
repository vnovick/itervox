import { getApiContext, routerBasename } from '../../auth/apiBase';

/**
 * Plan & review companion — the full-window page `/companion/{identifier}`
 * (optional `?mode=plan|run|review`). App renders it before the main
 * router, like the terminal window: no sidebar, no issue slide. The desktop
 * app opens one window per (daemon, identifier) on this path; a browser
 * opens it in a tab. Through the hub it is `/hub/p/{project}/companion/…`.
 */
export const COMPANION_PATH_PREFIX = '/companion/';

export type CompanionMode = 'plan' | 'run' | 'review';
export const COMPANION_MODES: readonly CompanionMode[] = ['plan', 'run', 'review'];

/** The path below the router basename, or null when the page is not under it. */
function appPath(pathname: string): string | null {
  const ctx = getApiContext();
  if (ctx.mode === 'hub') return null;
  if (ctx.mode === 'hubProject') {
    if (!pathname.startsWith(`${ctx.basename}/`)) return null;
    return pathname.slice(ctx.basename.length);
  }
  return pathname;
}

/** The issue the page shows, or '' when `pathname` is not the companion's. */
export function companionIdentifier(pathname: string = window.location.pathname): string {
  const path = appPath(pathname);
  if (path === null || !path.startsWith(COMPANION_PATH_PREFIX)) return '';
  const rest = path.slice(COMPANION_PATH_PREFIX.length).replace(/\/+$/, '');
  if (rest === '' || rest.includes('/')) return '';
  try {
    return decodeURIComponent(rest).trim();
  } catch {
    return '';
  }
}

/** Whether `pathname` is the companion page. */
export function isCompanionPath(pathname: string = window.location.pathname): boolean {
  return companionIdentifier(pathname) !== '';
}

/** The mode `?mode=` asks for, or null. */
export function companionModeParam(search: string = window.location.search): CompanionMode | null {
  const m = new URLSearchParams(search).get('mode');
  return COMPANION_MODES.includes(m as CompanionMode) ? (m as CompanionMode) : null;
}

/** The companion page's URL path for an issue (under the router basename). */
export function companionHref(identifier: string, mode?: CompanionMode): string {
  const q = mode ? `?mode=${mode}` : '';
  return `${routerBasename()}${COMPANION_PATH_PREFIX}${encodeURIComponent(identifier)}${q}`;
}
