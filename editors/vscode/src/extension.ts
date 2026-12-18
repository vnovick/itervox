// Itervox Crew: the crew Floor for the open workspace in an editor panel and
// in the bottom panel, the agents that wait on you in the status bar and in
// notifications, and review in the editor. "Itervox: Show the crew" opens
// the panel beside the editor; the extension host reads the daemon
// (poller.ts) while a Floor is visible and hands the page what to draw. In
// the background it reads the daemon's summary (watcher.ts) for the status
// bar and the alerts (alerts.ts), which answer a question or an approval
// from the editor, and the issues ready for review (reviews.ts), whose
// changes open as diffs from your own checkout. The Itervox side bar lists
// both. "Itervox: Set access token" keeps a token per folder in the
// editor's secret storage.

import * as vscode from 'vscode';
import { NeedsYouAlerts } from './alerts';
import { discover, type DiscoveryIO, type Folder, type Found } from './discovery';
import { FloorView, floorOptions, floorPage, type FloorPageDeps } from './floorView';
import type { Git } from './git';
import { issueLink } from './messages';
import type { CrewPoller } from './poller';
import { Reviews } from './reviews';
import { WaitingTree } from './reviewTree';
import { OPERATOR_TOKEN_COMMAND, VIEWER_TOKEN_COMMAND } from './status';
import { SummaryWatcher } from './watcher';

const VIEW_TYPE = 'itervox.crew';

/** The secret-storage key of a folder's token. */
const tokenKey = (folder: Folder): string => `itervox.crew.token:${folder.id}`;

function workspaceFolders(): Folder[] {
  return (vscode.workspace.workspaceFolders ?? []).map((f) => ({
    id: f.uri.toString(),
    name: f.name,
  }));
}

/** The stored tokens, read once each until secret storage changes. */
class Tokens implements vscode.Disposable {
  readonly #secrets: vscode.SecretStorage;
  readonly #cache = new Map<string, string | undefined>();
  readonly #watch: vscode.Disposable;

  constructor(secrets: vscode.SecretStorage) {
    this.#secrets = secrets;
    this.#watch = secrets.onDidChange(() => this.#cache.clear());
  }

  dispose(): void {
    this.#watch.dispose();
  }

  async get(folder: Folder): Promise<string | undefined> {
    if (!this.#cache.has(folder.id))
      this.#cache.set(folder.id, await this.#secrets.get(tokenKey(folder)));
    return this.#cache.get(folder.id);
  }

  async set(folder: Folder, token: string): Promise<void> {
    this.#cache.delete(folder.id);
    if (token === '') await this.#secrets.delete(tokenKey(folder));
    else await this.#secrets.store(tokenKey(folder), token);
  }
}

/**
 * Opens `url` in the browser as written. VS Code opens a Uri as
 * encodeURI(uri.toString(true)), which leaves most links alone but turns a
 * %23 (the # of an identifier such as #12) into %2523; given the string, it
 * opens it as it is. So a link the Uri would change is passed as a string,
 * and as the Uri if the editor takes only that.
 */
async function openInBrowser(url: string): Promise<void> {
  const uri = vscode.Uri.parse(url);
  if (encodeURI(uri.toString(true)) !== url) {
    try {
      await vscode.env.openExternal(url as unknown as vscode.Uri);
      return;
    } catch {
      // Only a Uri is taken here: open that.
    }
  }
  await vscode.env.openExternal(uri);
}

function discoveryIO(tokens: Tokens): DiscoveryIO {
  return {
    folders: workspaceFolders(),
    async read(folder, path) {
      try {
        const uri = vscode.Uri.joinPath(vscode.Uri.parse(folder.id), ...path);
        return new TextDecoder().decode(await vscode.workspace.fs.readFile(uri));
      } catch {
        return null;
      }
    },
    stored: (folder) => tokens.get(folder),
    env: process.env.ITERVOX_API_TOKEN,
  };
}

/** The Floor in an editor panel ("Itervox: Show the crew"). */
class CrewPanel {
  readonly #deps: FloorPageDeps;
  readonly #onVisibility: () => void;
  #panel: vscode.WebviewPanel | undefined;
  #poller: CrewPoller | undefined;

  constructor(deps: FloorPageDeps, onVisibility: () => void) {
    this.#deps = deps;
    this.#onVisibility = onVisibility;
  }

  get visible(): boolean {
    return this.#panel?.visible ?? false;
  }

  show(): void {
    if (this.#panel) {
      this.#panel.reveal(undefined, true);
      return;
    }
    const panel = vscode.window.createWebviewPanel(
      VIEW_TYPE,
      'Itervox Crew',
      { viewColumn: vscode.ViewColumn.Beside, preserveFocus: true },
      floorOptions(this.#deps.extensionUri),
    );
    const { poller, listener } = floorPage(panel.webview, this.#deps);
    this.#panel = panel;
    this.#poller = poller;
    // Read the daemon only while the panel can be seen.
    panel.onDidChangeViewState((e) => {
      if (e.webviewPanel.visible) poller.start();
      else poller.stop();
      this.#onVisibility();
    });
    panel.onDidDispose(() => {
      poller.stop();
      listener.dispose();
      this.#panel = undefined;
      this.#poller = undefined;
      this.#onVisibility();
    });
    poller.start();
    this.#onVisibility();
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
    this.#panel?.dispose();
  }
}

async function setToken(tokens: Tokens, refresh: () => void): Promise<void> {
  const found: Found = await discover(discoveryIO(tokens));
  const folder =
    found.kind === 'found' || found.kind === 'bad-url' ? found.folder : workspaceFolders()[0];
  if (!folder) {
    void vscode.window.showWarningMessage(
      'Itervox: open the folder that holds your project’s WORKFLOW.md first.',
    );
    return;
  }
  const value = await vscode.window.showInputBox({
    title: `Itervox access token for ${folder.name}`,
    prompt: `A viewer token can watch: ${VIEWER_TOKEN_COMMAND}. To reply, approve and send reviews from the editor: ${OPERATOR_TOKEN_COMMAND}. Leave empty to remove the stored token.`,
    password: true,
    ignoreFocusOut: true,
  });
  if (value === undefined) return;
  const token = value.trim();
  await tokens.set(folder, token);
  void vscode.window.showInformationMessage(
    token === ''
      ? `Itervox: removed the token stored for ${folder.name}.`
      : `Itervox: token stored for ${folder.name}.`,
  );
  refresh();
}

/** How often the background reads run (ms), and git and fetch for the tests; VS Code passes only the context. */
export interface ActivateOptions {
  watchMs?: number;
  idleMs?: number;
  review?: { intervalMs?: number; issuesMaxAgeMs?: number; pokeMs?: number };
  gitAt?: (dir: string) => Git;
}

export function activate(ctx: vscode.ExtensionContext, opts: ActivateOptions = {}): void {
  const log = vscode.window.createOutputChannel('Itervox Crew', { log: true });
  const tokens = new Tokens(ctx.secrets);
  const discoverNow = () => discover(discoveryIO(tokens));
  const watcher = new SummaryWatcher({
    discover: discoverNow,
    onChange: (state) => {
      alerts.update(state);
      drawWaiting();
      reviews.watcher.poke();
    },
    log: (line) => log.info(line),
    intervalMs: opts.watchMs,
    idleMs: opts.idleMs,
  });
  const reviews = new Reviews({
    storage: ctx.workspaceState,
    discover: discoverNow,
    scope: () => watcher.state.scope,
    open: openInBrowser,
    log: (line) => log.info(line),
    onReadyChange: () => {
      alerts.render();
      crew.redraw();
      floorView.redraw();
    },
    refreshSummary: () => watcher.refresh(),
    onVisibility: () => applySettings(),
    gitAt: opts.gitAt,
    watch: opts.review,
  });
  const alerts = new NeedsYouAlerts({
    state: () => watcher.state,
    open: openInBrowser,
    refresh: () => watcher.refresh(),
    reviews: () => reviews.ready(),
  });
  // A click on someone on the Floor: the answers for whoever waits on you,
  // what to do with work that waits for your review, and anyone else's
  // issue on the dashboard.
  const select = (identifier: string, base: string) => {
    const row = watcher.state.summary?.needsYou.find((r) => r.identifier === identifier);
    if (row) void alerts.pickFor(row);
    else if (reviews.isReady(identifier)) void reviews.floorMenu(identifier);
    else void openInBrowser(issueLink(base, identifier));
  };
  const page: FloorPageDeps = {
    extensionUri: ctx.extensionUri,
    poller: { discover: discoverNow, log: (line) => log.info(line), ready: () => reviews.ready() },
    select,
    openDashboard: (base) => void openInBrowser(`${base}/`),
    setToken: () => void vscode.commands.executeCommand('itervox.crew.setToken'),
  };
  const crew = new CrewPanel(page, () => applySettings());
  const floorView = new FloorView({ ...page, onVisibility: () => applySettings() });
  const waiting = new WaitingTree(() => watcher.state);
  const waitingView = vscode.window.createTreeView('itervox.crew.waiting', {
    treeDataProvider: waiting,
  });
  const drawWaiting = () => {
    waiting.refresh();
    waitingView.message = waiting.message();
    const n = watcher.state.summary?.waiting ?? 0;
    waitingView.badge =
      n > 0
        ? { value: n, tooltip: `${String(n)} ${n === 1 ? 'waits' : 'wait'} on you` }
        : undefined;
  };
  // Each part has its reads: the summary for the status bar, the
  // notifications and the Waiting on you view; the review list for those
  // and the Ready for review view and the Floor. With the settings off and
  // the views hidden, nothing is read in the background.
  const applySettings = () => {
    const c = vscode.workspace.getConfiguration('itervox.crew');
    const statusBar = c.get<boolean>('statusBar', true);
    const notifications = c.get<boolean>('notifications', true);
    alerts.configure(statusBar, notifications);
    reviews.configure(notifications);
    const floor = crew.visible || floorView.visible;
    if (statusBar || notifications || waitingView.visible) watcher.start();
    else watcher.stop();
    if (statusBar || notifications || reviews.visible || floor) reviews.watcher.start();
    else reviews.watcher.stop();
  };
  ctx.subscriptions.push(
    log,
    tokens,
    alerts,
    reviews,
    waiting,
    waitingView,
    floorView,
    { dispose: () => watcher.stop() },
    { dispose: () => crew.dispose() },
    vscode.window.registerWebviewViewProvider('itervox.crew.floor', floorView),
    waitingView.onDidChangeVisibility(() => applySettings()),
    vscode.commands.registerCommand('itervox.crew.show', () => crew.show()),
    vscode.commands.registerCommand('itervox.crew.setToken', () =>
      setToken(tokens, () => {
        crew.refresh();
        floorView.refresh();
        watcher.refresh();
        reviews.watcher.refresh();
      }),
    ),
    vscode.commands.registerCommand('itervox.crew.needsYou', () => alerts.pick()),
    // A row of the Waiting on you view: the answers, for the request as the
    // daemon lists it now.
    vscode.commands.registerCommand('itervox.crew.answer', (arg: unknown) => {
      const id = (arg as { identifier?: unknown } | undefined)?.identifier;
      const row = watcher.state.summary?.needsYou.find((r) => r.identifier === id);
      if (row) return alerts.pickFor(row);
      void vscode.window.showInformationMessage('Itervox: that request no longer waits on you.');
      return undefined;
    }),
    vscode.commands.registerCommand('itervox.crew.openDashboard', () => {
      const found = watcher.state.found;
      return found.kind === 'found' ? openInBrowser(`${found.base}/`) : undefined;
    }),
    vscode.workspace.onDidChangeConfiguration((e) => {
      if (e.affectsConfiguration('itervox.crew')) applySettings();
    }),
  );
  drawWaiting();
  applySettings();
}

export function deactivate(): void {
  // The panels, the views and their pollers are disposed with the extension's subscriptions.
}
