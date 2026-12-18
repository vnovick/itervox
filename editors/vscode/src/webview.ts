// The panel's page. Everything it loads comes from the extension's media/
// folder; it fetches nothing (default-src 'none'): the host hands it the
// Floor's input, cues and status as messages. Scripts run only with the
// page's nonce. Styles also allow 'unsafe-inline' because <itervox-floor>
// styles its shadow root with a <style> element, which has no nonce.

import { randomBytes } from 'node:crypto';

export interface PageAssets {
  /** The webview's cspSource (where asWebviewUri URLs point). */
  cspSource: string;
  nonce: string;
  /** media/itervox-floor.js, media/main.js and media/main.css as webview URIs. */
  floorScript: string;
  mainScript: string;
  styles: string;
}

/** A fresh nonce for one page. */
export function newNonce(): string {
  return randomBytes(18).toString('base64');
}

const attr = (s: string): string =>
  s.replace(/&/g, '&amp;').replace(/"/g, '&quot;').replace(/</g, '&lt;').replace(/>/g, '&gt;');

/** The Content-Security-Policy of the page. */
export function pageCsp(a: Pick<PageAssets, 'cspSource' | 'nonce'>): string {
  return [
    "default-src 'none'",
    `script-src 'nonce-${a.nonce}'`,
    `style-src ${a.cspSource} 'unsafe-inline'`,
  ].join('; ');
}

export function renderHtml(a: PageAssets): string {
  const nonce = attr(a.nonce);
  return `<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="UTF-8">
<meta http-equiv="Content-Security-Policy" content="${attr(pageCsp(a))}">
<meta name="viewport" content="width=device-width, initial-scale=1">
<link rel="stylesheet" href="${attr(a.styles)}">
<title>Itervox Crew</title>
</head>
<body>
<header class="bar">
<span class="name">Itervox Crew</span>
<span class="where" id="where"></span>
<button type="button" class="secondary" id="open-dashboard" hidden>Open dashboard</button>
</header>
<div class="status" id="status" role="status" aria-live="polite">
<p class="text" id="status-text">Looking for the Itervox daemon…</p>
<p class="hint" id="status-hint" hidden></p>
<button type="button" id="set-token" hidden>Set access token</button>
</div>
<main id="floor" hidden></main>
<script type="module" nonce="${nonce}" src="${attr(a.floorScript)}"></script>
<script type="module" nonce="${nonce}" src="${attr(a.mainScript)}"></script>
</body>
</html>
`;
}
