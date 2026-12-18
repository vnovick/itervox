// Itervox Crew: the crew Floor for the open workspace in an editor panel,
// and the agents that wait on you in the status bar and in notifications.
// "Itervox: Show the crew" opens the panel beside the editor; the extension
// host reads the daemon (poller.ts) while the panel is visible and hands the
// page what to draw. In the background it reads the daemon's summary
// (watcher.ts) for the status bar and the alerts (alerts.ts), which answer
// a question or an approval from the editor. "Itervox: Set access token"
// keeps a token per folder in the editor's secret storage.

import * as vscode from 'vscode';
import { NeedsYouAlerts } from './alerts';
import { discover, type DiscoveryIO, type Folder, type Found } from './discovery';
import { issueLink, readPageMessage, type HostMessage } from './messages';
import { CrewPoller } from './poller';
import { OPERATOR_TOKEN_COMMAND, VIEWER_TOKEN_COMMAND } from './status';
import { SummaryWatcher } from './watcher';
import { newNonce, renderHtml } from './webview';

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

class CrewPanel {
  readonly #extensionUri: vscode.Uri;
  readonly #tokens: Tokens;
  readonly #log: vscode.LogOutputChannel;
  /** A person was clicked: their identifier, and the daemon's address. */
  readonly #select: (identifier: string, base: string) => void;
  #panel: vscode.WebviewPanel | undefined;
  #poller: CrewPoller | undefined;

  constructor(
    extensionUri: vscode.Uri,
    tokens: Tokens,
    log: vscode.LogOutputChannel,
    select: (identifier: string, base: string) => void,
  ) {
    this.#extensionUri = extensionUri;
    this.#tokens = tokens;
    this.#log = log;
    this.#select = select;
  }

  show(): void {
    if (this.#panel) {
      this.#panel.reveal(undefined, true);
      return;
    }
    const media = vscode.Uri.joinPath(this.#extensionUri, 'media');
    const panel = vscode.window.createWebviewPanel(
      VIEW_TYPE,
      'Itervox Crew',
      { viewColumn: vscode.ViewColumn.Beside, preserveFocus: true },
      { enableScripts: true, localResourceRoots: [media] },
    );
    const web = panel.webview;
    const asset = (name: string) => web.asWebviewUri(vscode.Uri.joinPath(media, name)).toString();
    web.html = renderHtml({
      cspSource: web.cspSource,
      nonce: newNonce(),
      floorScript: asset('itervox-floor.js'),
      mainScript: asset('main.js'),
      styles: asset('main.css'),
    });

    const post = (msg: HostMessage) => void web.postMessage(msg);
    const poller = new CrewPoller({
      discover: () => discover(discoveryIO(this.#tokens)),
      post,
      log: (line) => this.#log.info(line),
    });
    this.#panel = panel;
    this.#poller = poller;

    web.onDidReceiveMessage((raw: unknown) => {
      const msg = readPageMessage(raw);
      if (!msg) return;
      switch (msg.type) {
        case 'ready':
          // A new page (first open, or shown again): what it should show now.
          post({ type: 'status', status: poller.status });
          if (poller.floor) post({ type: 'floor', input: poller.floor });
          return;
        case 'select':
          // Someone waiting on you: the answers. Anyone else: the issue on
          // the dashboard, in the browser.
          if (poller.base) this.#select(msg.identifier, poller.base);
          return;
        case 'openDashboard':
          if (poller.base) void openInBrowser(`${poller.base}/`);
          return;
        case 'setToken':
          void vscode.commands.executeCommand('itervox.crew.setToken');
          return;
      }
    });
    // Read the daemon only while the panel can be seen.
    panel.onDidChangeViewState((e) => {
      if (e.webviewPanel.visible) poller.start();
      else poller.stop();
    });
    panel.onDidDispose(() => {
      poller.stop();
      this.#panel = undefined;
      this.#poller = undefined;
    });
    poller.start();
  }

  /** Reads the daemon again now (a token was stored or removed). */
  refresh(): void {
    this.#poller?.refresh();
  }

  dispose(): void {
    this.#panel?.dispose();
  }
}

async function setToken(tokens: Tokens, crew: CrewPanel, watcher: SummaryWatcher): Promise<void> {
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
    prompt: `A viewer token can watch: ${VIEWER_TOKEN_COMMAND}. To reply and approve from the editor: ${OPERATOR_TOKEN_COMMAND}. Leave empty to remove the stored token.`,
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
  crew.refresh();
  watcher.refresh();
}

/** How often the background reads run (ms); for the tests; VS Code passes only the context. */
export interface ActivateOptions {
  watchMs?: number;
  idleMs?: number;
}

export function activate(ctx: vscode.ExtensionContext, opts: ActivateOptions = {}): void {
  const log = vscode.window.createOutputChannel('Itervox Crew', { log: true });
  const tokens = new Tokens(ctx.secrets);
  const watcher = new SummaryWatcher({
    discover: () => discover(discoveryIO(tokens)),
    onChange: (state) => alerts.update(state),
    log: (line) => log.info(line),
    intervalMs: opts.watchMs,
    idleMs: opts.idleMs,
  });
  const alerts = new NeedsYouAlerts({
    state: () => watcher.state,
    open: openInBrowser,
    refresh: () => watcher.refresh(),
  });
  const crew = new CrewPanel(ctx.extensionUri, tokens, log, (identifier, base) => {
    const row = watcher.state.summary?.needsYou.find((r) => r.identifier === identifier);
    if (row) void alerts.pickFor(row);
    else void openInBrowser(issueLink(base, identifier));
  });
  // The status bar and the notifications each have a setting; with both
  // off, nothing is read in the background.
  const applySettings = () => {
    const c = vscode.workspace.getConfiguration('itervox.crew');
    const statusBar = c.get<boolean>('statusBar', true);
    const notifications = c.get<boolean>('notifications', true);
    alerts.configure(statusBar, notifications);
    if (statusBar || notifications) watcher.start();
    else watcher.stop();
  };
  ctx.subscriptions.push(
    log,
    tokens,
    alerts,
    { dispose: () => watcher.stop() },
    { dispose: () => crew.dispose() },
    vscode.commands.registerCommand('itervox.crew.show', () => crew.show()),
    vscode.commands.registerCommand('itervox.crew.setToken', () => setToken(tokens, crew, watcher)),
    vscode.commands.registerCommand('itervox.crew.needsYou', () => alerts.pick()),
    vscode.workspace.onDidChangeConfiguration((e) => {
      if (e.affectsConfiguration('itervox.crew')) applySettings();
    }),
  );
  applySettings();
}

export function deactivate(): void {
  // The panel and its poller are disposed with the extension's subscriptions.
}
