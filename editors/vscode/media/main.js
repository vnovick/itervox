// The panel's page: puts <itervox-floor> (registered by itervox-floor.js,
// loaded just before this script) on the page, hands it what the extension
// host sends (the Floor's input, cues, the status) and tells the host what
// was clicked. It talks to nothing else: the page may not fetch.

/* global acquireVsCodeApi */

const vscode = acquireVsCodeApi();
const byId = (id) => /** @type {HTMLElement} */ (document.getElementById(id));
const floorBox = byId('floor');
const statusBox = byId('status');
const statusText = byId('status-text');
const statusHint = byId('status-hint');
const setToken = byId('set-token');
const openDashboard = byId('open-dashboard');
const where = byId('where');

/** @type {(HTMLElement & { input: unknown, play(cues: unknown[]): void }) | null} */
let floor = null;

/**
 * Shows `input`. The element is made with its first input, so the people
 * already at work are at their desks when the panel opens; after that,
 * people walk when the input changes.
 */
function showFloor(input) {
  if (floor) {
    floor.input = input;
    return;
  }
  const el = /** @type {any} */ (document.createElement('itervox-floor'));
  el.input = input;
  el.addEventListener('floor-select', (e) => {
    const id = /** @type {CustomEvent} */ (e).detail?.identifier;
    if (typeof id === 'string') vscode.postMessage({ type: 'select', identifier: id });
  });
  // Seen before it is added: the Floor fits the width it is given.
  floorBox.hidden = false;
  floorBox.append(el);
  floor = el;
}

setToken.addEventListener('click', () => vscode.postMessage({ type: 'setToken' }));
openDashboard.addEventListener('click', () => vscode.postMessage({ type: 'openDashboard' }));

/** Writes `text` into `el` as text, with `code` spans between backticks. */
function writeText(el, text) {
  el.replaceChildren();
  String(text)
    .split('`')
    .forEach((part, i) => {
      if (part === '') return;
      if (i % 2 === 1) {
        const code = document.createElement('code');
        code.textContent = part;
        el.append(code);
      } else el.append(part);
    });
}

function showStatus(s) {
  const ok = s.level === 'ok';
  statusBox.className = `status ${String(s.level)}`;
  statusBox.hidden = ok;
  writeText(statusText, s.text ?? '');
  writeText(statusHint, s.hint ?? '');
  statusHint.hidden = !s.hint;
  setToken.hidden = s.action !== 'setToken';
  openDashboard.hidden = !s.base;
  where.textContent = ok ? s.text : '';
  // The last Floor stays, dimmed, while the daemon cannot be read.
  floorBox.classList.toggle('stale', !ok);
}

window.addEventListener('message', (e) => {
  const m = e.data;
  if (!m || typeof m !== 'object') return;
  if (m.type === 'floor' && m.input && typeof m.input === 'object') showFloor(m.input);
  else if (m.type === 'cues' && Array.isArray(m.cues)) floor?.play(m.cues);
  else if (m.type === 'status' && m.status && typeof m.status === 'object') showStatus(m.status);
});

vscode.postMessage({ type: 'ready' });
