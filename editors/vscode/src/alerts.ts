// The "Needs you" alerts in the editor: a status bar item with how many
// agents are working and how many wait on you, a notification for each new
// question or approval, and the answers (Reply, Approve, Reject) right
// there, sent through answer.ts. Approve always asks again in a dialog that
// shows what is approved. The status bar and the notifications each have a
// setting.

import * as vscode from 'vscode';
import { answer, type Answer, type AnswerResult } from './answer';
import { daemonClient } from './client';
import { issueLink } from './messages';
import {
  ACTION_LABEL,
  EACH_MAX,
  KIND_LABEL,
  RequestTracker,
  actionsFor,
  manyText,
  draftDetail,
  noIcons,
  notificationText,
  plainText,
  scopeCanAnswer,
  statusBarView,
  waitedFor,
  type Action,
  type StatusBarView,
  type ToReview,
} from './needsYou';
import { OPERATOR_TOKEN_COMMAND, statusForDiscovery } from './status';
import type { NeedsYouKind, NeedsYouRow } from './summary';
import type { WatchState } from './watcher';

export interface AlertsDeps {
  /** What the watcher knows now. */
  state(): WatchState;
  /** Opens a link in the browser. */
  open(url: string): Promise<void>;
  /** Reads the daemon again now (after an answer). */
  refresh(): void;
  /** The issues ready for your review (the status bar counts them). */
  reviews?(): readonly ToReview[];
  /** What the tooltip says about the connection (connectionText): the project and where the token came from. */
  connection?(): string | undefined;
  /** Not an itervox project and never connected: no item while no daemon is found. */
  quiet?(): boolean;
  fetch?: typeof fetch;
  now?: () => number;
}

const CLICK: Record<StatusBarView['click'], string> = {
  needsYou: 'itervox.crew.needsYou',
  review: 'itervox.crew.review',
  show: 'itervox.crew.show',
};

const KIND_ICON: Record<NeedsYouKind, string> = {
  question: '$(comment-discussion)',
  approval: '$(shield)',
  'pipeline-change': '$(git-pull-request)',
  other: '$(bell)',
};

const ACTION_ITEM: Record<Action, string> = {
  'send-draft': '$(send) Send the drafted answer…',
  reply: '$(reply) Reply…',
  approve: '$(check) Approve…',
  reject: '$(close) Reject',
  open: '$(link-external) Open on the dashboard',
};

/** What the agent does after the answer, said once it is sent. */
export function doneText(row: NeedsYouRow, a: Answer): string {
  const id = row.identifier;
  const what = row.kind === 'pipeline-change' ? 'the held push' : 'the held command';
  switch (a.kind) {
    case 'reply':
      return `Sent to ${id}: its agent resumes with your answer.`;
    case 'approve':
      return row.kind === 'pipeline-change'
        ? `Approved ${id}: the held push goes through.`
        : `Approved ${id}: the held command runs once.`;
    case 'reject':
      return `Rejected ${id}: ${what} does not go ahead.`;
  }
}

export class NeedsYouAlerts implements vscode.Disposable {
  readonly #deps: AlertsDeps;
  readonly #item: vscode.StatusBarItem;
  readonly #tracker = new RequestTracker();
  #statusBar = true;
  #notifications = true;
  /** A daemon was found in this window once: say so when it stops, rather than vanish. */
  #seen = false;

  constructor(deps: AlertsDeps) {
    this.#deps = deps;
    this.#item = vscode.window.createStatusBarItem(
      'itervox.crew.status',
      vscode.StatusBarAlignment.Left,
      50,
    );
    this.#item.name = 'Itervox Crew';
  }

  dispose(): void {
    this.#item.dispose();
  }

  /** The two settings: the status bar item, and the notifications. */
  configure(statusBar: boolean, notifications: boolean): void {
    this.#statusBar = statusBar;
    this.#notifications = notifications;
    this.#render(this.#deps.state());
  }

  /** A new state from the watcher: the status bar, and a notification per new request. */
  update(state: WatchState): void {
    this.#render(state);
    if (!state.summary) return;
    const { fresh } = this.#tracker.update(state.summary.needsYou);
    if (!this.#notifications || fresh.length === 0) return;
    if (fresh.length > EACH_MAX) {
      void this.#notifyMany(fresh.length);
      return;
    }
    const canAnswer = scopeCanAnswer(state.scope);
    for (const row of fresh) void this.#notify(row, canAnswer);
  }

  #now(): number {
    return this.#deps.now?.() ?? Date.now();
  }

  /** Draws the status bar again (the issues ready for review changed). */
  render(): void {
    this.#render(this.#deps.state());
  }

  #render(state: WatchState): void {
    const item = this.#item;
    if (state.found.kind === 'found') this.#seen = true;
    if (!this.#statusBar) {
      item.hide();
      return;
    }
    const conn = state.found.kind === 'found' ? this.#deps.connection?.() : undefined;
    const withConn = (tip: string) => (conn ? `${tip}\n\n${conn}` : tip);
    if (state.summary) {
      const view = statusBarView(state.summary, this.#now(), this.#deps.reviews?.() ?? []);
      item.text = view.text;
      item.tooltip = withConn(view.tooltip);
      item.backgroundColor = view.attention
        ? new vscode.ThemeColor('statusBarItem.warningBackground')
        : undefined;
      item.command = CLICK[view.click];
      item.show();
      return;
    }
    if (state.found.kind === 'found' && state.problem) {
      // A daemon this window cannot read: said quietly, in the tooltip.
      const p = state.problem;
      item.text = '$(warning) Itervox';
      item.tooltip = withConn(`${p.text} ${p.hint ?? ''}`.replace(/`/g, '').trim());
      item.backgroundColor = undefined;
      item.command =
        p.action === 'setToken'
          ? 'itervox.crew.setToken'
          : p.action === 'connectHub'
            ? 'itervox.crew.hub.connect'
            : 'itervox.crew.show';
      item.show();
      return;
    }
    if (state.found.kind === 'no-daemon' && !this.#seen && this.#deps.quiet?.()) {
      // A window on something that is not an itervox project: nothing to say.
      item.hide();
      return;
    }
    if (state.found.kind === 'no-daemon' || state.found.kind === 'bad-url') {
      // The project's daemon is not running (it removes dashboard_url when
      // it stops): said quietly, rather than the item vanishing.
      const p = statusForDiscovery(state.found);
      item.text = '$(circle-slash) Itervox';
      item.tooltip = `${p.text} ${p.hint ?? ''}`.replace(/`/g, '').trim();
      item.backgroundColor = undefined;
      item.command = 'itervox.crew.show';
      item.show();
      return;
    }
    item.hide(); // no folder open
  }

  async #notify(row: NeedsYouRow, canAnswer: boolean): Promise<void> {
    const actions = actionsFor(row.kind, canAnswer, row.suggestion !== undefined);
    const labels = actions.map((a) => ACTION_LABEL[a]);
    const text = notificationText(row);
    const picked =
      row.kind === 'question'
        ? await vscode.window.showInformationMessage(text, ...labels)
        : await vscode.window.showWarningMessage(text, ...labels);
    const action = actions.find((a) => ACTION_LABEL[a] === picked);
    if (action) await this.act(row, action);
  }

  async #notifyMany(n: number): Promise<void> {
    if ((await vscode.window.showWarningMessage(manyText(n), 'Show')) === 'Show') await this.pick();
  }

  /** "Itervox: Show who needs you": pick a request, then an answer. */
  async pick(): Promise<void> {
    const state = this.#deps.state();
    const summary = state.summary;
    if (!summary) {
      const why = state.problem?.text ?? 'No Itervox daemon found for this workspace.';
      void vscode.window.showWarningMessage(`Itervox: ${why.replace(/`/g, '')}`);
      return;
    }
    if (summary.needsYou.length === 0) {
      if (summary.waiting > 0) {
        // A daemon that counts them but does not list them (an older one).
        const p = await vscode.window.showInformationMessage(
          `Itervox: ${String(summary.waiting)} waiting on you; this daemon does not list them here.`,
          'Open dashboard',
        );
        if (p) await this.#openDashboard();
        return;
      }
      const p = await vscode.window.showInformationMessage(
        'Itervox: nobody waits on you right now.',
        'Show the crew',
      );
      if (p) await vscode.commands.executeCommand('itervox.crew.show');
      return;
    }
    const now = this.#now();
    type Item = vscode.QuickPickItem & { row?: NeedsYouRow };
    const items: Item[] = summary.needsYou.map((row) => ({
      label: `${KIND_ICON[row.kind]} ${noIcons(row.identifier)}`,
      description: [
        KIND_LABEL[row.kind],
        row.suggestion && 'draft ready',
        waitedFor(row, now),
        row.title && noIcons(row.title),
      ]
        .filter(Boolean)
        .join(' · '),
      detail: noIcons(row.summary),
      row,
    }));
    const more = summary.waiting - summary.needsYou.length;
    if (more > 0) items.push({ label: `$(link-external) ${String(more)} more on the dashboard` });
    const chosen = await vscode.window.showQuickPick(items, {
      title: 'Waiting on you',
      placeHolder: 'Pick one to answer',
      matchOnDescription: true,
      matchOnDetail: true,
    });
    if (!chosen) return;
    if (chosen.row) await this.pickFor(chosen.row);
    else await this.#openDashboard();
  }

  /** The answers for one request, as a quick pick (also a click on the help desk). */
  async pickFor(row: NeedsYouRow): Promise<void> {
    const canAnswer = scopeCanAnswer(this.#deps.state().scope);
    type Item = vscode.QuickPickItem & { action: Action };
    const items: Item[] = actionsFor(row.kind, canAnswer, row.suggestion !== undefined).map(
      (action) => ({
        label: ACTION_ITEM[action],
        action,
        detail:
          action === 'open' && !canAnswer && row.kind !== 'other'
            ? `Answering from the editor needs an operator token: ${OPERATOR_TOKEN_COMMAND}`
            : action === 'send-draft' && row.suggestion
              ? noIcons(plainText(row.suggestion.text, 160))
              : undefined,
      }),
    );
    const chosen = await vscode.window.showQuickPick(items, {
      title: `${row.identifier}: ${KIND_LABEL[row.kind]}`,
      placeHolder: plainText(row.summary, 120) || KIND_LABEL[row.kind],
    });
    if (chosen) await this.act(row, chosen.action);
  }

  /** Does `action` for the request in `row`. */
  async act(row: NeedsYouRow, action: Action): Promise<void> {
    switch (action) {
      case 'open':
        await this.#openIssue(row.identifier);
        return;
      case 'send-draft': {
        const draft = row.suggestion;
        if (!draft) return;
        // The whole draft, as plain text, before it goes: a modal's detail
        // renders no links or icons.
        const sure = await vscode.window.showInformationMessage(
          `Send the drafted answer to ${row.identifier}?`,
          { modal: true, detail: draftDetail(row) },
          'Send',
        );
        if (sure === 'Send') await this.#send(row, { kind: 'reply', text: draft.text });
        return;
      }
      case 'reply': {
        // With a draft, the box starts from it (on one line): Enter sends
        // it, or change it first, or clear it and write your own.
        const text = await vscode.window.showInputBox({
          title: `Reply to ${row.identifier}`,
          prompt: row.suggestion
            ? `${plainText(row.summary, 140) || 'Its agent waits for your answer.'} · starts from the drafted answer: edit it or write your own`
            : plainText(row.summary, 200) || 'Its agent waits for your answer.',
          placeHolder: 'Your answer: the agent resumes with it',
          value: row.suggestion ? row.suggestion.text.replace(/\s+/g, ' ').trim() : undefined,
          ignoreFocusOut: true,
          validateInput: (v) =>
            v.trim() === '' ? 'Type an answer, or press Escape to leave it.' : undefined,
        });
        if (text === undefined || text.trim() === '') return;
        await this.#send(row, { kind: 'reply', text });
        return;
      }
      case 'approve': {
        const sure = await vscode.window.showWarningMessage(
          `Approve ${row.identifier}?`,
          {
            modal: true,
            detail: `${row.summary}\n\n${
              row.kind === 'pipeline-change'
                ? 'The held push goes through. Its pull request is still yours to merge.'
                : 'The held command runs once.'
            }`,
          },
          'Approve',
        );
        if (sure === 'Approve') await this.#send(row, { kind: 'approve' });
        return;
      }
      case 'reject':
        await this.#send(row, { kind: 'reject' });
        return;
    }
  }

  async #send(row: NeedsYouRow, a: Answer): Promise<void> {
    const found = this.#deps.state().found;
    if (found.kind !== 'found') {
      void vscode.window.showWarningMessage('Itervox: no daemon to answer, so nothing was sent.');
      return;
    }
    const client = daemonClient(found.base, found.token, this.#deps.fetch);
    const res = await answer(client, row, a);
    this.#deps.refresh();
    await this.#report(row, a, res, found.base);
  }

  async #report(row: NeedsYouRow, a: Answer, res: AnswerResult, base: string): Promise<void> {
    const id = row.identifier;
    if (res.ok) {
      void vscode.window.showInformationMessage(doneText(row, a));
      return;
    }
    switch (res.why) {
      case 'changed': {
        const p = await vscode.window.showWarningMessage(
          `${id} now waits on something else, so nothing was sent: ${plainText(res.now.summary)}`,
          'Show',
        );
        if (p === 'Show') await this.pickFor(res.now);
        return;
      }
      case 'gone':
        void vscode.window.showInformationMessage(
          `${id} no longer waits on you, so nothing was sent.`,
        );
        return;
      case 'mismatch':
        void vscode.window.showWarningMessage(
          `Itervox: that answer does not fit what ${id} waits on, so nothing was sent.`,
        );
        return;
      case 'unauthorized':
      case 'scope': {
        const text =
          res.why === 'unauthorized'
            ? 'Itervox: the daemon refused the token, so nothing was sent.'
            : `Itervox: answering from the editor needs an operator token, so nothing was sent. Create one with ${OPERATOR_TOKEN_COMMAND}, then set it here.`;
        const p = await vscode.window.showWarningMessage(text, 'Set access token');
        if (p) await vscode.commands.executeCommand('itervox.crew.setToken');
        return;
      }
      case 'inline-input': {
        const p = await vscode.window.showInformationMessage(
          `Itervox: this project answers agents in the tracker (agent.inline_input), so nothing was sent. Reply on ${id} there.`,
          'Open',
        );
        if (p) await this.#openIssue(id);
        return;
      }
      case 'busy':
        void vscode.window.showWarningMessage(
          'Itervox: the daemon is busy, so nothing was sent. Try again in a moment.',
        );
        return;
      case 'unreachable':
        void vscode.window.showErrorMessage(
          res.sent
            ? `Itervox: no answer from the daemon at ${base} after sending. Check ${id} on the dashboard.`
            : `Itervox: the daemon at ${base} is not answering, so nothing was sent.`,
        );
        return;
      case 'refused':
        void vscode.window.showErrorMessage(
          `Itervox: the daemon refused the answer (${String(res.status)}${res.code ? ` ${res.code}` : ''}).`,
        );
        return;
    }
  }

  async #openIssue(identifier: string): Promise<void> {
    const found = this.#deps.state().found;
    if (found.kind === 'found') await this.#deps.open(issueLink(found.base, identifier));
  }

  async #openDashboard(): Promise<void> {
    const found = this.#deps.state().found;
    if (found.kind === 'found') await this.#deps.open(`${found.base}/`);
  }
}
