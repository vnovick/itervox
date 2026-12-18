// A stand-in for the `vscode` module, with only what src/extension.ts uses,
// so the extension's wiring runs under Node's test runner: commands, the
// webview panel and its messages, secret storage, the workspace's files and
// settings, opening links, the status bar, and notifications and quick
// picks whose buttons a test answers (`respond`, `pick`).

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
}

/** A Uri over a URL string. toString(true) decodes like VS Code's: # and ? in the query stay encoded. */
export class FakeUri {
  constructor(readonly value: string) {}
  static parse(value: string): FakeUri {
    return new FakeUri(value);
  }
  static joinPath(base: FakeUri, ...parts: string[]): FakeUri {
    return new FakeUri(`${base.value.replace(/\/+$/, '')}/${parts.join('/')}`);
  }
  toString(skipEncoding?: boolean): string {
    if (!skipEncoding) return this.value;
    const u = new URL(this.value);
    const query = decodeURIComponent(u.search.slice(1)).replace(/[#?]/g, encodeURIComponent);
    return `${u.protocol}//${u.host}${decodeURIComponent(u.pathname)}${u.search ? `?${query}` : ''}`;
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

export function fakeVscode(opts: {
  folders: { uri: string; name: string }[];
  files: Map<string, string>;
}) {
  const commands = new Map<string, (...args: unknown[]) => unknown>();
  const panels: FakePanel[] = [];
  const opened: (FakeUri | string)[] = [];
  const messages: string[] = [];
  const inputs: (string | undefined)[] = [];
  const inputPrompts: unknown[] = [];
  const secrets = new Map<string, string>();
  const secretChange = new Emitter<{ key: string }>();
  const notes: Note[] = [];
  const picks: Pick[] = [];
  const statusItems: FakeStatusBarItem[] = [];
  const settings = new Map<string, unknown>();
  const configChange = new Emitter<{ affectsConfiguration(section: string): boolean }>();
  /** Which button a notification gets (undefined: dismissed). */
  const answers = {
    respond: (_note: Note): string | undefined => undefined,
    pick: (_pick: Pick): unknown => undefined,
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

  const api = {
    Uri: FakeUri,
    ViewColumn: { Beside: -2 },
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
    },
    StatusBarAlignment: { Left: 1, Right: 2 },
    ThemeColor: class {
      constructor(readonly id: string) {}
    },
    window: {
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
      createOutputChannel: () => ({ info: () => undefined, dispose: () => undefined }),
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
      executeCommand: async (id: string, ...args: unknown[]) => commands.get(id)?.(...args),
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
  };

  /** Changes a setting, as the Settings editor does. */
  const setSetting = (key: string, value: unknown): void => {
    settings.set(key, value);
    configChange.fire({ affectsConfiguration: (section) => key.startsWith(section) });
  };

  return {
    api,
    context,
    commands,
    panels,
    opened,
    messages,
    inputs,
    inputPrompts,
    secrets,
    notes,
    picks,
    statusItems,
    answers,
    setSetting,
  };
}
