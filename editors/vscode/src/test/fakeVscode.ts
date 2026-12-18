// A stand-in for the `vscode` module, with only what src/extension.ts uses,
// so the extension's wiring runs under Node's test runner: commands, the
// webview panel and view and their messages, secret and workspace storage,
// the workspace's files and settings, opening links, the status bar, tree
// views, the comments API, text document content providers and the
// documents they make, the URI handler, and notifications and quick picks
// whose buttons a test answers (`respond`, `pick`, `quickPick`).

import { readFileSync } from 'node:fs';
import { resolve, sep } from 'node:path';
import { pathToFileURL } from 'node:url';

type Listener<T> = (e: T) => unknown;

class Emitter<T> {
  readonly #listeners = new Set<Listener<T>>();
  readonly event = (fn: Listener<T>) => {
    this.#listeners.add(fn);
    return { dispose: () => this.#listeners.delete(fn) };
  };
  fire(e: T): void {
    for (const fn of this.#listeners) fn(e);
  }
  dispose(): void {
    this.#listeners.clear();
  }
}

/**
 * A Uri over a URL string, or over its parts (Uri.from). toString(true)
 * decodes like VS Code's: # and ? in the query stay encoded.
 */
export class FakeUri {
  readonly #parts: { scheme: string; path: string; query: string } | undefined;
  constructor(
    readonly value: string,
    parts?: { scheme: string; path: string; query: string },
  ) {
    this.#parts = parts;
  }
  static parse(value: string): FakeUri {
    return new FakeUri(value);
  }
  static from(c: { scheme: string; path?: string; query?: string }): FakeUri {
    const parts = { scheme: c.scheme, path: c.path ?? '', query: c.query ?? '' };
    return new FakeUri(`${c.scheme}:${parts.path}${parts.query ? `?${parts.query}` : ''}`, parts);
  }
  static joinPath(base: FakeUri, ...parts: string[]): FakeUri {
    return new FakeUri(`${base.value.replace(/\/+$/, '')}/${parts.join('/')}`);
  }
  /** A file: URI for a path on disk, as VS Code makes it. */
  static file(path: string): FakeUri {
    return new FakeUri(pathToFileURL(path).href);
  }
  get scheme(): string {
    return this.#parts?.scheme ?? this.value.slice(0, this.value.indexOf(':'));
  }
  get path(): string {
    return this.#parts?.path ?? decodeURIComponent(new URL(this.value).pathname);
  }
  get query(): string {
    return this.#parts?.query ?? decodeURIComponent(new URL(this.value).search.slice(1));
  }
  get fsPath(): string {
    return this.path;
  }
  get authority(): string {
    return this.scheme === 'file' || this.#parts ? '' : new URL(this.value).host;
  }
  toString(skipEncoding?: boolean): string {
    if (!skipEncoding) return this.value;
    const u = new URL(this.value);
    const query = decodeURIComponent(u.search.slice(1)).replace(/[#?]/g, encodeURIComponent);
    return `${u.protocol}//${u.host}${decodeURIComponent(u.pathname)}${u.search ? `?${query}` : ''}`;
  }
}

export class Position {
  constructor(
    readonly line: number,
    readonly character: number,
  ) {}
}

export class Range {
  readonly start: Position;
  readonly end: Position;
  constructor(startLine: number, startCharacter: number, endLine: number, endCharacter: number) {
    this.start = new Position(startLine, startCharacter);
    this.end = new Position(endLine, endCharacter);
  }
}

export class ThemeIcon {
  constructor(
    readonly id: string,
    readonly color?: { id: string },
  ) {}
}

export class TreeItem {
  description?: string;
  tooltip?: string;
  accessibilityInformation?: { label: string };
  iconPath?: ThemeIcon;
  command?: { command: string; title: string; arguments?: unknown[] };
  contextValue?: string;
  id?: string;
  constructor(
    readonly label: string,
    readonly collapsibleState: number,
  ) {}
}

export interface FakeTreeDataProvider<T> {
  getChildren(node?: T): T[] | Promise<T[]>;
  getTreeItem(node: T): TreeItem;
  getParent?(node: T): T | undefined;
  onDidChangeTreeData?: (fn: (e: unknown) => unknown) => { dispose(): unknown };
}

export class FakeTreeView<T = unknown> {
  message: string | undefined;
  badge: { value: number; tooltip: string } | undefined;
  visible = false;
  readonly reveals: { node: T; options: unknown }[] = [];
  readonly #visibility = new Emitter<{ visible: boolean }>();
  readonly onDidChangeVisibility = this.#visibility.event;
  constructor(
    readonly id: string,
    readonly options: { treeDataProvider: FakeTreeDataProvider<T> },
  ) {}
  get provider(): FakeTreeDataProvider<T> {
    return this.options.treeDataProvider;
  }
  setVisible(visible: boolean): void {
    this.visible = visible;
    this.#visibility.fire({ visible });
  }
  async reveal(node: T, options: unknown): Promise<void> {
    this.reveals.push({ node, options });
  }
  dispose(): void {}
}

/** A document a content provider made (or the test opened). */
export class FakeDocument {
  readonly lines: string[];
  /** Edited in the editor and not saved. */
  isDirty = false;
  constructor(
    readonly uri: FakeUri,
    readonly text: string,
  ) {
    this.lines = text.split(/\r?\n/);
  }
  get lineCount(): number {
    return this.lines.length;
  }
  getText(): string {
    return this.text;
  }
  lineAt(i: number): { text: string } {
    return { text: this.lines[i] ?? '' };
  }
}

export class FakeThread {
  label: string | undefined;
  contextValue: string | undefined;
  canReply = true;
  collapsibleState = 0;
  disposed = false;
  constructor(
    readonly uri: FakeUri,
    readonly range: Range,
    public comments: { body: string; label?: string; contextValue?: string }[],
  ) {}
  dispose(): void {
    this.disposed = true;
  }
}

export class FakeCommentController {
  commentingRangeProvider:
    | { provideCommentingRanges(doc: FakeDocument, token: unknown): unknown }
    | undefined;
  options: unknown;
  readonly threads: FakeThread[] = [];
  disposed = false;
  constructor(
    readonly id: string,
    readonly label: string,
  ) {}
  createCommentThread(uri: FakeUri, range: Range, comments: FakeThread['comments']): FakeThread {
    const t = new FakeThread(uri, range, comments);
    this.threads.push(t);
    return t;
  }
  dispose(): void {
    this.disposed = true;
  }
}

/** A quick pick made with createQuickPick: a test picks items, types a value and accepts. */
export class FakeQuickPick<T = { label: string; kind?: number }> {
  title: string | undefined;
  placeholder: string | undefined;
  value = '';
  items: T[] = [];
  selectedItems: T[] = [];
  activeItems: T[] = [];
  canSelectMany = false;
  busy = false;
  ignoreFocusOut = false;
  matchOnDescription = false;
  matchOnDetail = false;
  visible = false;
  disposed = false;
  readonly #accept = new Emitter<void>();
  readonly #hide = new Emitter<void>();
  readonly onDidAccept = this.#accept.event;
  readonly onDidHide = this.#hide.event;
  readonly onDidChangeSelection = new Emitter<T[]>().event;
  readonly onDidChangeValue = new Emitter<string>().event;
  constructor(readonly shown: (qp: FakeQuickPick<T>) => void) {}
  show(): void {
    this.visible = true;
    this.shown(this);
  }
  hide(): void {
    if (!this.visible) return;
    this.visible = false;
    this.#hide.fire();
  }
  dispose(): void {
    this.disposed = true;
    this.hide();
  }
  /** The person presses Enter. */
  accept(): void {
    this.#accept.fire();
  }
}

export class FakePanel {
  readonly posted: unknown[] = [];
  visible = true;
  revealed = 0;
  readonly #message = new Emitter<unknown>();
  readonly #viewState = new Emitter<{ webviewPanel: FakePanel }>();
  readonly #dispose = new Emitter<void>();
  readonly webview = {
    html: '',
    cspSource: 'https://webview.test',
    options: {} as unknown,
    asWebviewUri: (uri: FakeUri) =>
      new FakeUri(`https://webview.test${new URL(uri.value).pathname}`),
    postMessage: async (msg: unknown) => {
      this.posted.push(msg);
      return true;
    },
    onDidReceiveMessage: this.#message.event,
  };
  readonly onDidChangeViewState = this.#viewState.event;
  readonly onDidDispose = this.#dispose.event;

  constructor(
    readonly viewType: string,
    readonly title: string,
    readonly showOptions: unknown,
    readonly options: { enableScripts?: boolean; localResourceRoots?: FakeUri[] },
  ) {}

  /** The page sends the host a message. */
  receive(msg: unknown): void {
    this.#message.fire(msg);
  }
  setVisible(visible: boolean): void {
    this.visible = visible;
    this.#viewState.fire({ webviewPanel: this });
  }
  reveal(): void {
    this.revealed++;
  }
  dispose(): void {
    this.#dispose.fire();
  }
}

/** A webview view (the bottom panel's): the same page, shown and hidden by the editor. */
export class FakeWebviewView {
  readonly posted: unknown[] = [];
  readonly #message = new Emitter<unknown>();
  readonly #visibility = new Emitter<void>();
  readonly #dispose = new Emitter<void>();
  readonly webview = {
    html: '',
    cspSource: 'https://webview.test',
    options: {} as { enableScripts?: boolean; localResourceRoots?: FakeUri[] },
    asWebviewUri: (uri: FakeUri) =>
      new FakeUri(`https://webview.test${new URL(uri.value).pathname}`),
    postMessage: async (msg: unknown) => {
      this.posted.push(msg);
      return true;
    },
    onDidReceiveMessage: this.#message.event,
  };
  readonly onDidChangeVisibility = this.#visibility.event;
  readonly onDidDispose = this.#dispose.event;
  constructor(public visible = true) {}
  receive(msg: unknown): void {
    this.#message.fire(msg);
  }
  setVisible(visible: boolean): void {
    this.visible = visible;
    this.#visibility.fire();
  }
  dispose(): void {
    this.#dispose.fire();
  }
}

export class FakeStatusBarItem {
  text = '';
  tooltip: string | undefined;
  command: string | undefined;
  backgroundColor: { id: string } | undefined;
  name: string | undefined;
  visible = false;
  disposed = false;
  constructor(
    readonly id: string,
    readonly alignment: number,
    readonly priority: number,
  ) {}
  show(): void {
    this.visible = true;
  }
  hide(): void {
    this.visible = false;
  }
  dispose(): void {
    this.disposed = true;
    this.visible = false;
  }
}

/** A notification the extension showed: its level, text, buttons and options (a modal's detail). */
export interface Note {
  level: 'info' | 'warning' | 'error';
  text: string;
  items: string[];
  options?: { modal?: boolean; detail?: string };
}

/** A quick pick the extension showed. */
export interface Pick {
  items: { label: string; description?: string; detail?: string }[];
  options: { title?: string; placeHolder?: string };
}

/**
 * The editor's global storage as several windows share it: a write is seen
 * at once by the window that made it, and reaches every other window
 * `delayMs` later (VS Code relays it through its main process, on a
 * throttle). A window that joins starts with what has reached every window.
 */
export class GlobalBus {
  readonly #windows = new Set<Map<string, unknown>>();
  readonly #delivered = new Map<string, unknown>();
  readonly #timers = new Set<ReturnType<typeof setTimeout>>();
  constructor(readonly delayMs: number) {}
  /** A new window's view of the storage. */
  join(): Map<string, unknown> {
    const view = new Map(this.#delivered);
    this.#windows.add(view);
    return view;
  }
  /** Window `from` writes `key` (undefined removes it). */
  write(from: Map<string, unknown>, key: string, value: unknown): void {
    const stored = value === undefined ? undefined : (JSON.parse(JSON.stringify(value)) as unknown);
    const apply = (m: Map<string, unknown>) =>
      stored === undefined ? m.delete(key) : m.set(key, stored);
    apply(from);
    const t = setTimeout(() => {
      this.#timers.delete(t);
      apply(this.#delivered);
      for (const w of this.#windows) if (w !== from) apply(w);
    }, this.delayMs);
    this.#timers.add(t);
  }
  /** What has reached every window. */
  get delivered(): ReadonlyMap<string, unknown> {
    return this.#delivered;
  }
  /** Drops what is still on its way (a test's end). */
  close(): void {
    for (const t of this.#timers) clearTimeout(t);
    this.#timers.clear();
  }
}

export function fakeVscode(opts: {
  folders: { uri: string; name: string }[];
  files: Map<string, string>;
  /** The editor's global storage and secret storage, shared by every window (a test's second window passes the first's). */
  globalState?: Map<string, unknown>;
  /** Global storage shared through a bus instead, each write reaching the other windows later. */
  globalBus?: GlobalBus;
  secrets?: Map<string, string>;
}) {
  const commands = new Map<string, (...args: unknown[]) => unknown>();
  /** Every executeCommand call, registered or not (vscode.diff, view focus). */
  const executed: unknown[][] = [];
  const panels: FakePanel[] = [];
  const opened: (FakeUri | string)[] = [];
  const messages: string[] = [];
  const inputs: (string | undefined)[] = [];
  const inputPrompts: unknown[] = [];
  const secrets = opts.secrets ?? new Map<string, string>();
  const globalState = opts.globalBus?.join() ?? opts.globalState ?? new Map<string, unknown>();
  /** Every line written to the output channel. */
  const logged: string[] = [];
  const docSaved = new Emitter<FakeDocument>();
  const windowState = new Emitter<{ focused: boolean }>();
  const secretChange = new Emitter<{ key: string }>();
  const notes: Note[] = [];
  const picks: Pick[] = [];
  const quickPicks: FakeQuickPick[] = [];
  const statusItems: FakeStatusBarItem[] = [];
  const treeViews = new Map<string, FakeTreeView>();
  const controllers: FakeCommentController[] = [];
  const contentProviders = new Map<
    string,
    { provideTextDocumentContent(uri: FakeUri, token: unknown): unknown }
  >();
  const viewProviders = new Map<
    string,
    { resolveWebviewView(view: FakeWebviewView, ctx: unknown, token: unknown): unknown }
  >();
  const uriHandlers: { handleUri(uri: FakeUri): unknown }[] = [];
  const documents: FakeDocument[] = [];
  const docOpened = new Emitter<FakeDocument>();
  const settings = new Map<string, unknown>();
  const configChange = new Emitter<{ affectsConfiguration(section: string): boolean }>();
  const workspaceState = new Map<string, unknown>();
  /** Which button a notification gets (undefined: dismissed). */
  const answers = {
    respond: (_note: Note): string | undefined => undefined,
    pick: (_pick: Pick): unknown => undefined,
    /** Called when a createQuickPick pick is shown. */
    quickPick: (_qp: FakeQuickPick): void => undefined,
  };
  const notify =
    (level: Note['level']) =>
    async (text: string, ...rest: unknown[]): Promise<string | undefined> => {
      const options =
        typeof rest[0] === 'object' && rest[0] !== null
          ? (rest.shift() as Note['options'])
          : undefined;
      const note: Note = { level, text, items: rest as string[], options };
      notes.push(note);
      messages.push(text);
      return answers.respond(note);
    };

  /** The document `uri` is (made by its content provider the first time). */
  const openTextDocument = async (uri: FakeUri): Promise<FakeDocument> => {
    const known = documents.find((d) => d.uri.toString() === uri.toString());
    if (known) return known;
    let text: unknown;
    if (uri.scheme === 'file') text = readFileSync(uri.fsPath, 'utf8');
    else {
      const provider = contentProviders.get(uri.scheme);
      if (!provider) throw new Error(`no content provider for ${uri.scheme}`);
      text = await provider.provideTextDocumentContent(uri, {});
    }
    const doc = new FakeDocument(uri, String(text));
    documents.push(doc);
    docOpened.fire(doc);
    return doc;
  };

  const api = {
    Uri: FakeUri,
    Range,
    Position,
    ThemeIcon,
    TreeItem,
    EventEmitter: Emitter,
    ViewColumn: { Beside: -2 },
    TreeItemCollapsibleState: { None: 0, Collapsed: 1, Expanded: 2 },
    CommentMode: { Editing: 0, Preview: 1 },
    CommentThreadCollapsibleState: { Collapsed: 0, Expanded: 1 },
    QuickPickItemKind: { Separator: -1, Default: 0 },
    ProgressLocation: { SourceControl: 1, Window: 10, Notification: 15 },
    workspace: {
      workspaceFolders: opts.folders.map((f, index) => ({
        uri: new FakeUri(f.uri),
        name: f.name,
        index,
      })),
      fs: {
        readFile: async (uri: FakeUri) => {
          const text = opts.files.get(uri.value);
          if (text === undefined) throw new Error(`FileNotFound: ${uri.value}`);
          return new TextEncoder().encode(text);
        },
      },
      getConfiguration: (section: string) => ({
        get: <T>(key: string, fallback: T): T =>
          (settings.has(`${section}.${key}`) ? settings.get(`${section}.${key}`) : fallback) as T,
      }),
      onDidChangeConfiguration: configChange.event,
      registerTextDocumentContentProvider: (
        scheme: string,
        provider: { provideTextDocumentContent(uri: FakeUri, token: unknown): unknown },
      ) => {
        contentProviders.set(scheme, provider);
        return { dispose: () => contentProviders.delete(scheme) };
      },
      openTextDocument,
      get textDocuments() {
        return [...documents];
      },
      onDidOpenTextDocument: docOpened.event,
      onDidSaveTextDocument: docSaved.event,
    },
    comments: {
      createCommentController: (id: string, label: string) => {
        const c = new FakeCommentController(id, label);
        controllers.push(c);
        return c;
      },
    },
    StatusBarAlignment: { Left: 1, Right: 2 },
    ThemeColor: class {
      constructor(readonly id: string) {}
    },
    window: {
      onDidChangeWindowState: windowState.event,
      createStatusBarItem: (id: string, alignment: number, priority: number) => {
        const item = new FakeStatusBarItem(id, alignment, priority);
        statusItems.push(item);
        return item;
      },
      showQuickPick: async (items: Pick['items'], options: Pick['options']) => {
        const p: Pick = { items, options };
        picks.push(p);
        return answers.pick(p);
      },
      createQuickPick: () => {
        const qp = new FakeQuickPick((shown) => queueMicrotask(() => answers.quickPick(shown)));
        quickPicks.push(qp);
        return qp;
      },
      createWebviewPanel: (
        viewType: string,
        title: string,
        showOptions: unknown,
        options: FakePanel['options'],
      ) => {
        const panel = new FakePanel(viewType, title, showOptions, options);
        panels.push(panel);
        return panel;
      },
      registerWebviewViewProvider: (
        id: string,
        provider: {
          resolveWebviewView(view: FakeWebviewView, ctx: unknown, token: unknown): unknown;
        },
      ) => {
        viewProviders.set(id, provider);
        return { dispose: () => viewProviders.delete(id) };
      },
      createTreeView: (
        id: string,
        options: { treeDataProvider: FakeTreeDataProvider<unknown> },
      ) => {
        const view = new FakeTreeView(id, options);
        treeViews.set(id, view);
        return view;
      },
      registerUriHandler: (handler: { handleUri(uri: FakeUri): unknown }) => {
        uriHandlers.push(handler);
        return { dispose: () => uriHandlers.splice(uriHandlers.indexOf(handler), 1) };
      },
      withProgress: async <R>(
        _options: unknown,
        task: (progress: { report(v: unknown): void }, token: unknown) => Promise<R>,
      ): Promise<R> => task({ report: () => undefined }, { isCancellationRequested: false }),
      createOutputChannel: () => ({
        info: (line: string) => void logged.push(line),
        dispose: () => undefined,
      }),
      showInputBox: async (options: unknown) => {
        inputPrompts.push(options);
        return inputs.shift();
      },
      showInformationMessage: notify('info'),
      showWarningMessage: notify('warning'),
      showErrorMessage: notify('error'),
    },
    commands: {
      registerCommand: (id: string, fn: (...args: unknown[]) => unknown) => {
        commands.set(id, fn);
        return { dispose: () => commands.delete(id) };
      },
      executeCommand: async (id: string, ...args: unknown[]) => {
        executed.push([id, ...args]);
        return commands.get(id)?.(...args);
      },
    },
    env: {
      openExternal: async (target: FakeUri | string) => {
        opened.push(target);
        return true;
      },
    },
  };

  const context = {
    subscriptions: [] as { dispose(): unknown }[],
    extensionUri: new FakeUri('file:///ext/itervox-crew'),
    secrets: {
      get: async (key: string) => secrets.get(key),
      store: async (key: string, value: string) => {
        secrets.set(key, value);
        secretChange.fire({ key });
      },
      delete: async (key: string) => {
        secrets.delete(key);
        secretChange.fire({ key });
      },
      onDidChange: secretChange.event,
    },
    workspaceState: {
      get: <T>(key: string, fallback?: T): T | undefined =>
        (workspaceState.has(key) ? workspaceState.get(key) : fallback) as T | undefined,
      update: async (key: string, value: unknown) => {
        if (value === undefined) workspaceState.delete(key);
        // Stored as JSON, as VS Code keeps it.
        else workspaceState.set(key, JSON.parse(JSON.stringify(value)) as unknown);
      },
      keys: () => [...workspaceState.keys()],
    },
    globalState: {
      get: <T>(key: string, fallback?: T): T | undefined =>
        (globalState.has(key) ? globalState.get(key) : fallback) as T | undefined,
      update: async (key: string, value: unknown) => {
        if (opts.globalBus) opts.globalBus.write(globalState, key, value);
        else if (value === undefined) globalState.delete(key);
        else globalState.set(key, JSON.parse(JSON.stringify(value)) as unknown);
      },
      keys: () => [...globalState.keys()],
      setKeysForSync: () => undefined,
    },
  };

  /** Changes a setting, as the Settings editor does. */
  const setSetting = (key: string, value: unknown): void => {
    settings.set(key, value);
    configChange.fire({ affectsConfiguration: (section) => key.startsWith(section) });
  };

  /** The editor saves a document. */
  const save = (doc: FakeDocument): void => docSaved.fire(doc);
  /** The window gets (or loses) the focus. */
  const focus = (focused = true): void => windowState.fire({ focused });

  return {
    api,
    context,
    commands,
    logged,
    globalState,
    save,
    focus,
    executed,
    panels,
    opened,
    messages,
    inputs,
    inputPrompts,
    secrets,
    notes,
    picks,
    quickPicks,
    statusItems,
    treeViews,
    controllers,
    contentProviders,
    viewProviders,
    uriHandlers,
    documents,
    openTextDocument,
    workspaceState,
    answers,
    setSetting,
  };
}

/**
 * Loads the extension (out/extension.js) with `vscode` answered by `api`,
 * afresh: the extension's modules are dropped from require's cache first,
 * so a second stand-in (another window) gets modules of its own.
 */
export function loadExtension(api: unknown): typeof import('../extension') {
  const Module = require('node:module') as {
    _load: (request: string, parent: unknown, isMain: boolean) => unknown;
  };
  const out = resolve(__dirname, '..');
  for (const key of Object.keys(require.cache)) {
    if (key.startsWith(out) && !key.includes(`${sep}test${sep}`)) delete require.cache[key];
  }
  const load = Module._load;
  Module._load = (request, parent, isMain) =>
    request === 'vscode' ? api : load(request, parent, isMain);
  try {
    return require('../extension') as typeof import('../extension');
  } finally {
    Module._load = load;
  }
}
