// Itervox Crew: the crew Floor for the open workspace in an editor panel and
// in the bottom panel, the agents that wait on you in the status bar and in
// notifications, and review in the editor. "Itervox: Show the crew" opens
// the panel beside the editor; the extension host reads the daemon
// (poller.ts) while a Floor is visible and hands the page what to draw. In
// the background it reads the daemon's summary (watcher.ts) for the status
// bar and the alerts (alerts.ts), which answer a question or an approval
// from the editor, and the issues ready for review (reviews.ts), whose
// changes open as diffs from your own checkout, or in the issue's worktree.
// The Itervox side bar lists both, and every project running on this
// machine (projectsView.ts), from the hub when the editor is connected to
// it (hubConnect.ts). The daemon is found on its own (discovery.ts, from
// the machine's daemon registry: machine.ts); "Itervox: Set access token"
// keeps a token per folder in the editor's secret storage for a daemon
// whose token it cannot read.

import { lstat, realpath, stat } from 'node:fs/promises';
import { existsSync, statSync } from 'node:fs';
import { homedir } from 'node:os';
import { isAbsolute, join } from 'node:path';
import * as vscode from 'vscode';
import { NeedsYouAlerts } from './alerts';
import {
  discover,
  type Connection,
  type DiscoveryIO,
  type Folder,
  type Found,
  type FoundDaemon,
} from './discovery';
import { FloorView, floorOptions, floorPage, type FloorPageDeps } from './floorView';
import type { Git } from './git';
import {
  CONNECTION_KEY,
  HANDOFFS_KEY,
  keepConnection,
  readHandoffs,
  readKept,
  takeHandoff,
  type Handoff,
  type KeptConnection,
} from './handoff';
import { HubWatch, nodeExec, type Exec } from './hub';
import { HubToken, connectHub, disconnectHub } from './hubConnect';
import { Machine, registryDir } from './machine';
import { issueLink } from './messages';
import { plainText } from './needsYou';
import type { CrewPoller } from './poller';
import { readProjects, type ProjectRow } from './projects';
import { ProjectsView, type ProjectNode } from './projectsView';
import { samePath } from './registry';
import { Reviews } from './reviews';
import { WaitingTree } from './reviewTree';
import { OPERATOR_TOKEN_COMMAND, VIEWER_TOKEN_COMMAND, connectionText, welcomeFor } from './status';
import { SummaryWatcher, type WatchState } from './watcher';
import type { WorktreeFS } from './worktree';

const VIEW_TYPE = 'itervox.crew';

/** How long one look for the daemon is reused by every part that asks (ms). */
export const DISCOVER_REUSE_MS = 1_000;
/**
 * How long, and how often, a window looks for a handoff after it gets the
 * focus or starts without one (ms): another window's write to the global
 * storage reaches this one a moment later (VS Code relays it).
 */
export const HANDOFF_WAIT_MS = 3_000;
export const HANDOFF_POLL_MS = 250;

/** The secret-storage key of a folder's token. */
const tokenKey = (folder: Pick<Folder, 'id'>): string => `itervox.crew.token:${folder.id}`;

function workspaceFolders(): Folder[] {
  return (vscode.workspace.workspaceFolders ?? []).map((f) => ({
    id: f.uri.toString(),
    name: f.name,
    ...(f.uri.scheme === 'file' ? { path: f.uri.fsPath } : {}),
  }));
}

/** A path with its links resolved (itself when that fails). */
const realOf = async (p: string): Promise<string> => {
  try {
    return await realpath(p);
  } catch {
    return p;
  }
};

/** Whether a workspace folder is an itervox project (WORKFLOW.md or .itervox/ in it). */
const isProjectFolder = (f: Folder): boolean =>
  f.path !== undefined &&
  (existsSync(join(f.path, 'WORKFLOW.md')) || existsSync(join(f.path, '.itervox')));

/** Real paths and folders on this machine, for a worktree's checks. */
const nodeWorktreeFS: WorktreeFS = {
  async realpath(p) {
    try {
      return await realpath(p);
    } catch {
      return null;
    }
  },
  async isDir(p) {
    try {
      return (await stat(p)).isDirectory();
    } catch {
      return false;
    }
  },
  async exists(p) {
    try {
      await lstat(p);
      return true;
    } catch {
      return false;
    }
  },
  async regularFile(p) {
    try {
      return (await lstat(p)).isFile();
    } catch {
      return false;
    }
  },
};

const isFile = (p: string): boolean => {
  try {
    return statSync(p).isFile();
  } catch {
    return false;
  }
};

/** Opens a folder in a new window, or in this one. */
async function openFolder(path: string, newWindow: boolean): Promise<void> {
  await vscode.commands.executeCommand(
    'vscode.openFolder',
    vscode.Uri.file(path),
    newWindow ? { forceNewWindow: true } : { forceReuseWindow: true },
  );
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

  async get(folder: Pick<Folder, 'id'>): Promise<string | undefined> {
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

function discoveryIO(tokens: Tokens, machine: Machine, connection?: Connection): DiscoveryIO {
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
    registry: machine,
    ...(connection ? { connection } : {}),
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

async function setToken(
  tokens: Tokens,
  discoverNow: () => Promise<Found>,
  refresh: () => void,
): Promise<void> {
  const found: Found = await discoverNow();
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

/**
 * How often the background reads run (ms), and git, the registry, the home
 * folder and running programs for the tests; VS Code passes only the
 * context.
 */
export interface ActivateOptions {
  watchMs?: number;
  idleMs?: number;
  review?: { intervalMs?: number; issuesMaxAgeMs?: number; pokeMs?: number };
  gitAt?: (dir: string) => Git;
  /** The daemon registry directory (~/.itervox/daemons). */
  registryDir?: string;
  home?: string;
  exec?: Exec;
  projectsMs?: number;
  /** The key the hub token is kept under. */
  hubTokenKey?: string;
}

/**
 * The handoff a window left for one of this window's folders, taken (once).
 * The handoffs are read first (in memory); the folders' real paths only
 * when there is one, and never on the extension host's own thread.
 */
async function takeLeft(
  ctx: vscode.ExtensionContext,
  folders: readonly Folder[],
): Promise<Handoff | undefined> {
  const now = Date.now();
  const live = readHandoffs(ctx.globalState.get(HANDOFFS_KEY), now);
  if (live.length === 0) return undefined;
  const reals = await Promise.all(folders.flatMap((f) => (f.path ? [realOf(f.path)] : [])));
  const h = live.find((x) => reals.some((r) => samePath(r, x.target)));
  if (h) await takeHandoff(ctx.globalState, h.target, now);
  return h;
}

/** What the window that opened this one handed over: the daemon (kept for a reload, a while) and the issue. */
interface Handed {
  connection?: KeptConnection;
  identifier?: string;
}

export function activate(ctx: vscode.ExtensionContext, opts: ActivateOptions = {}): void {
  const log = vscode.window.createOutputChannel('Itervox Crew', { log: true });
  const tokens = new Tokens(ctx.secrets);
  const home = opts.home ?? homedir();
  const hubToken = new HubToken(ctx.secrets, opts.hubTokenKey);
  let disposed = false;
  // What an earlier window handed over, while it lasts (kept for a reload).
  const handed: Handed = {};
  const kept = readKept(ctx.workspaceState.get(CONNECTION_KEY), Date.now());
  if (kept) handed.connection = kept;
  else if (ctx.workspaceState.get(CONNECTION_KEY) !== undefined)
    void ctx.workspaceState.update(CONNECTION_KEY, undefined);
  /** Takes what a window handed over: the daemon (kept for CONNECTION_MS) and the issue. */
  const takeOver = (h: Handoff) => {
    handed.connection = keepConnection(h, Date.now());
    void ctx.workspaceState.update(CONNECTION_KEY, handed.connection);
    if (h.identifier) handed.identifier = h.identifier;
  };
  /** The handed connection while it lasts; forgotten once it is over. */
  const connection = (): Connection | undefined => {
    const c = handed.connection;
    if (c && c.until > Date.now()) return c;
    if (c) {
      handed.connection = undefined;
      void ctx.workspaceState.update(CONNECTION_KEY, undefined);
    }
    return undefined;
  };
  // The handoff left for this window, if any, before the first look for the daemon.
  const handing: Promise<Handoff | undefined> = takeLeft(ctx, workspaceFolders())
    .then((h) => {
      if (h) takeOver(h);
      return h;
    })
    .catch(() => undefined);
  const machine: Machine = new Machine({
    dir: opts.registryDir ?? registryDir(home),
    viaHub: (rec) => hub.route(rec),
  });
  const hub = new HubWatch({ lock: () => machine.hubLock(), token: () => hubToken.get() });
  let last: { at: number; p: Promise<Found> } | undefined;
  /** The daemon this window found last (for the Projects view's "this window"). */
  let lastFound: FoundDaemon | undefined;
  // Every part looks for the daemon on every read: one look serves them all for a second.
  const discoverNow = (): Promise<Found> => {
    const now = Date.now();
    if (last && now - last.at < DISCOVER_REUSE_MS) return last.p;
    const p = handing.then(async () => {
      const c = connection();
      const f = await discover(discoveryIO(tokens, machine, c));
      lastFound = f.kind === 'found' ? f : undefined;
      // Found by this window's own folder, with no token of the handing-over
      // window's: that handover is done with (unless another came since).
      if (
        c &&
        handed.connection === c &&
        f.kind === 'found' &&
        f.via === 'registry' &&
        !f.handedOver &&
        f.storedFor !== c.source
      ) {
        handed.connection = undefined;
        void ctx.workspaceState.update(CONNECTION_KEY, undefined);
      }
      return f;
    });
    last = { at: now, p };
    return p;
  };
  /** Looks again now: a token was stored or removed, or the hub connected. */
  const rediscover = () => {
    last = undefined;
    machine.forget();
    hub.refresh();
  };
  const projectWindow = () => workspaceFolders().some(isProjectFolder);
  const watcher = new SummaryWatcher({
    discover: discoverNow,
    onChange: (state) => {
      alerts.update(state);
      drawWaiting();
      reviews.watcher.poke();
      void showFix(state);
    },
    log: (line) => log.info(line),
    intervalMs: opts.watchMs,
    idleMs: opts.idleMs,
  });
  const reviews = new Reviews({
    storage: ctx.workspaceState,
    global: ctx.globalState,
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
    fs: nodeWorktreeFS,
    home,
    handedOver: () => handed.identifier,
    openFolder,
  });
  const alerts = new NeedsYouAlerts({
    state: () => watcher.state,
    open: openInBrowser,
    refresh: () => watcher.refresh(),
    reviews: () => reviews.ready(),
    connection: () => {
      const f = watcher.state.found;
      return f.kind === 'found' ? connectionText(f, reviews.here?.identifier) : undefined;
    },
    quiet: () => !projectWindow(),
  });
  /**
   * The window opened on an issue's worktree: its review, as soon as the
   * daemon is found (looked for every second, for up to a minute), whatever
   * the background reads are set to.
   */
  const openHanded = async (identifier: string) => {
    for (let i = 0; (await discoverNow()).kind !== 'found'; i++) {
      if (disposed || i >= 60) return;
      await new Promise((r) => setTimeout(r, DISCOVER_REUSE_MS));
    }
    if (disposed) return;
    reviews.handedOverChanged();
    await reviews.openReview(identifier);
    if (reviews.here?.identifier !== identifier) return;
    void vscode.window.showInformationMessage(
      `Itervox: this window is ${identifier}'s worktree, where its agent worked; the right side of each diff is the file itself. Itervox may remove this worktree when ${identifier} is done (workspace.auto_clear): commit and push what you want to keep.`,
    );
  };
  /** Looking for a handoff left for this window: until `until`, every HANDOFF_POLL_MS. */
  let looking: { timer: ReturnType<typeof setInterval>; until: number } | undefined;
  let lookBusy = false;
  const stopLooking = () => {
    if (looking) clearInterval(looking.timer);
    looking = undefined;
  };
  const lookForHandoff = (ms: number) => {
    if (disposed) return;
    const until = Date.now() + ms;
    if (looking) {
      looking.until = Math.max(looking.until, until);
      return;
    }
    const tick = async () => {
      if (lookBusy) return;
      lookBusy = true;
      let h: Handoff | undefined;
      try {
        h = disposed ? undefined : await takeLeft(ctx, workspaceFolders());
      } catch {
        h = undefined;
      } finally {
        lookBusy = false;
      }
      if (h) {
        stopLooking();
        takeOver(h);
        rediscover();
        if (h.identifier) void openHanded(h.identifier);
      } else if (disposed || !looking || Date.now() >= looking.until) stopLooking();
    };
    looking = { timer: setInterval(() => void tick(), HANDOFF_POLL_MS), until };
    void tick();
  };
  /** What the views' welcome offers: a token, the hub, or how to start a daemon. */
  let fix = '';
  const showFix = async (state: WatchState) => {
    const next = welcomeFor(state);
    if (next === fix) return;
    fix = next;
    await vscode.commands.executeCommand('setContext', 'itervox.fix', fix);
  };
  const projects = new ProjectsView({
    read: async () => {
      // This window's daemon first, so its row says "this window" from the first read.
      await discoverNow();
      return readProjects({
        hub: () => hub.state(),
        daemons: () => machine.daemons(),
        healthy: (rec) => machine.healthy(rec),
        // This window's token goes only to the daemon it was found for.
        tokenFor: async (rec) => {
          const f = await discoverNow();
          if (f.kind === 'found' && f.base === rec.base && f.project?.workflow === rec.workflow)
            return f.token;
          return machine.tokenFile(rec);
        },
        thisWindow: () => lastFound?.project?.workflow,
      });
    },
    log: (line) => log.info(line),
    intervalMs: opts.projectsMs,
  });
  const rowOf = (arg: unknown): ProjectRow | undefined => {
    const key = (arg as Partial<ProjectNode & { key: string }> | undefined)?.key;
    return typeof key === 'string' ? projects.row(key) : undefined;
  };
  const openProject = async (row: ProjectRow | undefined) => {
    if (!row) return;
    let folder = false;
    try {
      folder = isAbsolute(row.dir) && (await stat(row.dir)).isDirectory();
    } catch {
      folder = false;
    }
    // The hub names these: shown as plain text, never as a link.
    if (!folder) {
      void vscode.window.showWarningMessage(
        `Itervox: ${plainText(row.dir, 300)} is not a folder on this machine.`,
      );
      return;
    }
    const dir = await realOf(row.dir);
    const reals = await Promise.all(
      workspaceFolders().flatMap((f) => (f.path ? [realOf(f.path)] : [])),
    );
    if (reals.some((r) => samePath(r, dir))) {
      void vscode.window.showInformationMessage(
        `Itervox: this window is on ${plainText(row.name, 120)} already.`,
      );
      return;
    }
    const where = vscode.workspace
      .getConfiguration('itervox.crew')
      .get<string>('openProjectIn', 'newWindow');
    await openFolder(row.dir, where !== 'currentWindow');
  };
  const hubChanged = () => {
    rediscover();
    void projects.refresh();
    watcher.refresh();
    reviews.watcher.refresh();
    crew.refresh();
    floorView.refresh();
  };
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
    // Deactivated: a panel or view closing with the extension starts nothing again.
    if (disposed) return;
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
    { dispose: () => void (disposed = true) },
    log,
    tokens,
    hubToken,
    projects,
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
      setToken(tokens, discoverNow, () => {
        rediscover();
        crew.refresh();
        floorView.refresh();
        watcher.refresh();
        reviews.watcher.refresh();
        void projects.refresh();
      }),
    ),
    vscode.commands.registerCommand('itervox.crew.projects.refresh', () => {
      rediscover();
      return projects.refresh();
    }),
    vscode.commands.registerCommand('itervox.crew.projects.open', (arg: unknown) =>
      openProject(rowOf(arg)),
    ),
    vscode.commands.registerCommand('itervox.crew.projects.openDashboard', (arg: unknown) => {
      const row = rowOf(arg);
      return row ? openInBrowser(`${row.base}/`) : undefined;
    }),
    vscode.commands.registerCommand('itervox.crew.hub.connect', () =>
      connectHub({
        hubLock: () => machine.hubLock(),
        daemons: () => machine.daemons(),
        token: hubToken,
        exec: opts.exec ?? nodeExec,
        isFile,
        itervoxPath: () =>
          vscode.workspace.getConfiguration('itervox.crew').get<string>('itervoxPath', ''),
        cwd: home,
        changed: hubChanged,
        log: (line) => log.info(line),
      }),
    ),
    vscode.commands.registerCommand('itervox.crew.hub.disconnect', () =>
      disconnectHub(hubToken, hubChanged),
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
    // Open worktree on a folder this window already has open: VS Code
    // brings this window forward instead of opening one, and the review
    // handed over opens here. The handoff may reach this window a moment
    // after the focus does: it is looked for a few times.
    vscode.window.onDidChangeWindowState((e) => {
      if (e.focused) lookForHandoff(HANDOFF_WAIT_MS);
    }),
    { dispose: () => stopLooking() },
  );
  drawWaiting();
  applySettings();
  void handing.then((h) => {
    if (disposed) return;
    if (h?.identifier) void openHanded(h.identifier);
    // None yet: it may still be on its way from the window that opened this one.
    else lookForHandoff(HANDOFF_WAIT_MS);
  });
}

export function deactivate(): void {
  // The panels, the views and their pollers are disposed with the extension's subscriptions.
}
