// The Projects view in the Itervox side bar: every itervox project running
// on this machine (projects.ts), like the hub's project switcher. Each row
// says how its agents are ("2 running · 1 needs you") and whether it is the
// one this window is on; Open project opens its folder (in a new window by
// default: VS Code brings forward a window already on it), Open dashboard
// opens its dashboard in the browser. While a hub serves and the editor
// holds no token for it, the first row offers to connect. The list is read
// when the view is shown, every PROJECTS_MS while it stays visible, and on
// Refresh; never in the background.

import * as vscode from 'vscode';
import { noIcons, plainText } from './needsYou';
import {
  projectDescription,
  projectTooltip,
  type ProjectRow,
  type ProjectsState,
} from './projects';

/** How often the list is read while the view is visible (ms). */
export const PROJECTS_MS = 10_000;

export type ProjectNode = { kind: 'connect'; refused: boolean } | { kind: 'project'; key: string };

export interface ProjectsViewDeps {
  read(): Promise<ProjectsState>;
  log(line: string): void;
  intervalMs?: number;
}

const ICON: Record<ProjectRow['health'], [string, string | undefined]> = {
  ok: ['circle-filled', 'testing.iconPassed'],
  unauthorized: ['lock', 'list.warningForeground'],
  unreachable: ['circle-slash', 'list.errorForeground'],
  error: ['error', 'list.errorForeground'],
};

export class ProjectsView implements vscode.TreeDataProvider<ProjectNode>, vscode.Disposable {
  readonly #deps: ProjectsViewDeps;
  readonly #changed = new vscode.EventEmitter<ProjectNode | undefined>();
  readonly onDidChangeTreeData = this.#changed.event;
  readonly view: vscode.TreeView<ProjectNode>;
  readonly #subs: vscode.Disposable[] = [];
  #state: ProjectsState | undefined;
  #timer: ReturnType<typeof setTimeout> | undefined;
  #reading: Promise<void> | undefined;
  #gen = 0;

  constructor(deps: ProjectsViewDeps) {
    this.#deps = deps;
    this.view = vscode.window.createTreeView('itervox.crew.projects', { treeDataProvider: this });
    this.#subs.push(
      this.view,
      this.view.onDidChangeVisibility(() => {
        if (this.view.visible) void this.refresh();
        else this.#stop();
      }),
    );
    void this.#context('loading');
    if (this.view.visible) void this.refresh();
  }

  dispose(): void {
    this.#stop();
    for (const s of this.#subs) s.dispose();
    this.#changed.dispose();
  }

  /** The list as last read. */
  get state(): ProjectsState | undefined {
    return this.#state;
  }

  /** The row with this key. */
  row(key: string): ProjectRow | undefined {
    return this.#state?.rows.find((r) => r.key === key);
  }

  #stop(): void {
    this.#gen++;
    clearTimeout(this.#timer);
    this.#timer = undefined;
  }

  /** Reads the list now (and then every PROJECTS_MS while the view is visible). */
  refresh(): Promise<void> {
    this.#stop();
    const gen = this.#gen;
    const read = this.#deps
      .read()
      .then((state) => {
        if (gen !== this.#gen) return;
        this.#state = state;
        this.#changed.fire(undefined);
        this.view.message = undefined;
        void this.#context(state.rows.length > 0 ? 'list' : 'none', state.hub);
      })
      .catch((err: unknown) => this.#deps.log(`projects: ${String(err)}`))
      .finally(() => {
        if (this.#reading === read) this.#reading = undefined;
        if (gen === this.#gen && this.view.visible) {
          this.#timer = setTimeout(() => void this.refresh(), this.#deps.intervalMs ?? PROJECTS_MS);
        }
      });
    this.#reading = read;
    return read;
  }

  async #context(list: 'loading' | 'none' | 'list', hub?: ProjectsState['hub']): Promise<void> {
    await vscode.commands.executeCommand('setContext', 'itervox.projects', list);
    if (hub) await vscode.commands.executeCommand('setContext', 'itervox.hub', hub);
  }

  getChildren(node?: ProjectNode): ProjectNode[] {
    if (node || !this.#state) return [];
    const out: ProjectNode[] = [];
    const hub = this.#state.hub;
    // An empty list says it in the view's welcome text, which offers to connect too.
    if ((hub === 'available' || hub === 'refused') && this.#state.rows.length > 0)
      out.push({ kind: 'connect', refused: hub === 'refused' });
    for (const r of this.#state.rows) out.push({ kind: 'project', key: r.key });
    return out;
  }

  getTreeItem(node: ProjectNode): vscode.TreeItem {
    if (node.kind === 'connect') {
      const item = new vscode.TreeItem(
        node.refused ? 'Connect to the hub again' : 'Connect to the hub',
        vscode.TreeItemCollapsibleState.None,
      );
      item.id = 'projects:connect';
      item.iconPath = new vscode.ThemeIcon('plug');
      item.description = node.refused
        ? 'it no longer takes the editor’s token'
        : 'one place for every project';
      item.tooltip = node.refused
        ? 'The hub refused the token the editor keeps for it. Connect again to make a new one.'
        : `The hub at ${this.#state?.hubOrigin ?? ''} serves every project on this machine. Connect once and the editor reads them all through it, the ones whose token it cannot read included.`;
      item.command = { command: 'itervox.crew.hub.connect', title: 'Connect to the hub' };
      item.contextValue = 'hubConnect';
      return item;
    }
    const row = this.row(node.key);
    const item = new vscode.TreeItem(
      noIcons(plainText(row?.name ?? node.key, 120)),
      vscode.TreeItemCollapsibleState.None,
    );
    item.id = `project:${node.key}`;
    if (!row) return item;
    item.description = noIcons(projectDescription(row));
    item.tooltip = projectTooltip(row);
    const [icon, color] = ICON[row.health];
    item.iconPath = new vscode.ThemeIcon(icon, color ? new vscode.ThemeColor(color) : undefined);
    item.contextValue = ['project', row.thisWindow ? 'thisWindow' : ''].filter(Boolean).join(' ');
    item.accessibilityInformation = {
      label: [row.name, projectDescription(row) || row.health].filter(Boolean).join(', '),
    };
    return item;
  }
}
