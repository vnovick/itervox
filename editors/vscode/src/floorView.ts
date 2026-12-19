// The Floor's page, in two places: the editor panel ("Itervox: Show the
// crew") and the Crew view in the bottom panel. Both are the same page
// (webview.ts and media/), fed by a poller of their own (poller.ts) that
// reads the daemon only while the page can be seen.

import * as vscode from 'vscode';
import { readPageMessage, type HostMessage } from './messages';
import { CrewPoller, type PollerDeps } from './poller';
import { newNonce, renderHtml } from './webview';

export interface FloorPageDeps {
  extensionUri: vscode.Uri;
  /** What the poller reads with (its `post` is the page's). */
  poller: Omit<PollerDeps, 'post'>;
  /** A person was clicked: their identifier, and the daemon's address. */
  select(identifier: string, base: string): void;
  openDashboard(base: string): void;
  setToken(): void;
}

/** The webview options the page needs: scripts, and the extension's media/ folder only. */
export function floorOptions(extensionUri: vscode.Uri): vscode.WebviewOptions {
  return {
    enableScripts: true,
    localResourceRoots: [vscode.Uri.joinPath(extensionUri, 'media')],
  };
}

/**
 * Puts the Floor's page in `web` and answers its messages. The poller is
 * the caller's to start and stop (only while the page can be seen).
 */
export function floorPage(
  web: vscode.Webview,
  deps: FloorPageDeps,
): { poller: CrewPoller; listener: vscode.Disposable } {
  const media = vscode.Uri.joinPath(deps.extensionUri, 'media');
  const asset = (name: string) => web.asWebviewUri(vscode.Uri.joinPath(media, name)).toString();
  web.html = renderHtml({
    cspSource: web.cspSource,
    nonce: newNonce(),
    floorScript: asset('itervox-floor.js'),
    mainScript: asset('main.js'),
    styles: asset('main.css'),
  });
  const post = (msg: HostMessage) => void web.postMessage(msg);
  const poller = new CrewPoller({ ...deps.poller, post });
  const listener = web.onDidReceiveMessage((raw: unknown) => {
    const msg = readPageMessage(raw);
    if (!msg) return;
    switch (msg.type) {
      case 'ready':
        // A new page (first open, or shown again): what it should show now.
        post({ type: 'status', status: poller.status });
        if (poller.floor) post({ type: 'floor', input: poller.floor });
        return;
      case 'select':
        if (poller.base) deps.select(msg.identifier, poller.base);
        return;
      case 'openDashboard':
        if (poller.base) deps.openDashboard(poller.base);
        return;
      case 'setToken':
        deps.setToken();
        return;
    }
  });
  return { poller, listener };
}

/** The Crew view in the bottom panel: the Floor, read only while the view is visible. */
export class FloorView implements vscode.WebviewViewProvider, vscode.Disposable {
  readonly #deps: FloorPageDeps & { onVisibility(): void };
  #view: vscode.WebviewView | undefined;
  #poller: CrewPoller | undefined;

  constructor(deps: FloorPageDeps & { onVisibility(): void }) {
    this.#deps = deps;
  }

  get visible(): boolean {
    return this.#view?.visible ?? false;
  }

  resolveWebviewView(view: vscode.WebviewView): void {
    view.webview.options = floorOptions(this.#deps.extensionUri);
    const { poller, listener } = floorPage(view.webview, this.#deps);
    this.#view = view;
    this.#poller = poller;
    view.onDidChangeVisibility(() => {
      if (view.visible) poller.start();
      else poller.stop();
      this.#deps.onVisibility();
    });
    view.onDidDispose(() => {
      poller.stop();
      listener.dispose();
      if (this.#view === view) {
        this.#view = undefined;
        this.#poller = undefined;
      }
      this.#deps.onVisibility();
    });
    if (view.visible) poller.start();
    this.#deps.onVisibility();
  }

  /** Reads the daemon again now (a token was stored or removed). */
  refresh(): void {
    this.#poller?.refresh();
  }

  /** Draws the Floor again: the issues ready for review changed. */
  redraw(): void {
    this.#poller?.redraw();
  }

  dispose(): void {
    this.#poller?.stop();
  }
}
