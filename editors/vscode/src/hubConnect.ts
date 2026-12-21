// "Itervox: Connect to the hub": after a dialog that says what runs and
// what it makes, the editor makes its own hub token with the itervox CLI
// (hub.ts mintHubToken), checks that the hub takes it (GET
// /hub/api/v1/whoami), and keeps it in the editor's secret storage, under
// this machine's name. Nothing runs, and no token is made, without that
// yes; no token goes to the hub's address unless the hub there answers its
// health check as the process hub.lock names, asked again before each
// check of the new token. "Itervox: Disconnect from the hub" forgets it
// (revoking it is the CLI's). The token is never logged or shown.

import { hostname } from 'node:os';
import * as vscode from 'vscode';
import {
  HUB_TOKEN_NAME,
  HUB_TOKEN_SCOPE,
  hubClient,
  hubHealthy,
  hubWhoami,
  itervoxBinary,
  mintArgs,
  mintHubToken,
  type Exec,
  type HubCheck,
} from './hub';
import { plainText } from './needsYou';
import type { DaemonRecord, HubLock } from './registry';

/** The secret-storage key of this machine's hub token. */
export const hubTokenKey = (host: string = hostname()): string => `itervox.crew.hubToken:${host}`;

/** The editor's hub token in secret storage, read once until it changes. */
export class HubToken implements vscode.Disposable {
  readonly #secrets: vscode.SecretStorage;
  readonly #key: string;
  readonly #watch: vscode.Disposable;
  #cached: { value: string | undefined } | undefined;

  constructor(secrets: vscode.SecretStorage, key = hubTokenKey()) {
    this.#secrets = secrets;
    this.#key = key;
    this.#watch = secrets.onDidChange((e) => {
      if (e.key === this.#key) this.#cached = undefined;
    });
  }

  dispose(): void {
    this.#watch.dispose();
  }

  async get(): Promise<string | undefined> {
    if (!this.#cached) this.#cached = { value: await this.#secrets.get(this.#key) };
    return this.#cached.value;
  }

  async set(token: string): Promise<void> {
    this.#cached = undefined;
    await this.#secrets.store(this.#key, token);
  }

  async delete(): Promise<void> {
    this.#cached = undefined;
    await this.#secrets.delete(this.#key);
  }
}

/** How often, and how far apart (ms), a new token the hub refuses is checked again. */
export const VERIFY_TRIES = 8;
export const VERIFY_MS = 250;

export interface ConnectDeps {
  hubLock(): Promise<HubLock | null>;
  daemons(): Promise<readonly DaemonRecord[]>;
  token: HubToken;
  exec: Exec;
  fetch?: typeof fetch;
  isFile(path: string): boolean;
  /** The itervox.crew.itervoxPath setting. */
  itervoxPath(): string | undefined;
  /** The folder the CLI runs in (the home folder). */
  cwd: string;
  /** The hub token changed: read everything again. */
  changed(): void;
  /** How far apart a refused new token is checked again (ms; tests). */
  verifyMs?: number;
  log(line: string): void;
}

const NO_HUB =
  'Itervox: no hub serves on this machine. The first itervox daemon started without --no-hub serves it; start one, then connect.';

/** "Itervox: Connect to the hub". */
export async function connectHub(deps: ConnectDeps): Promise<void> {
  const lock = await deps.hubLock();
  if (!lock) {
    void vscode.window.showInformationMessage(NO_HUB);
    return;
  }
  const origin = lock.origin;
  // A hub that does not answer as the one hub.lock names gets no token.
  if (!(await hubHealthy(lock, deps.fetch))) {
    void vscode.window.showWarningMessage(
      `Itervox: the hub at ${origin} is not answering. Is its daemon still running? \`itervox status\` lists the daemons on this machine.`.replace(
        /`/g,
        '',
      ),
    );
    return;
  }
  const held = await deps.token.get();
  if (held) {
    const who = await hubWhoami(hubClient(origin, held, deps.fetch));
    if (who.ok) {
      deps.changed();
      void vscode.window.showInformationMessage(
        `Itervox: connected to the hub at ${origin} already (${who.scope || 'its'} scope).`,
      );
      return;
    }
  }
  const hubDaemon = (await deps.daemons()).find((d) => d.pid === lock.pid);
  const bin = itervoxBinary(hubDaemon, deps.itervoxPath(), deps.isFile);
  const command = [bin.bin, ...mintArgs()].join(' ');
  const binText = plainText(bin.bin, 300);
  const sure = await vscode.window.showWarningMessage(
    held ? 'Connect to the hub again?' : 'Connect Itervox Crew to the hub?',
    {
      modal: true,
      detail: [
        held
          ? 'The hub no longer takes the token the editor keeps for it. This runs:'
          : 'This runs:',
        command,
        '',
        `It makes an ${HUB_TOKEN_SCOPE} token named ${HUB_TOKEN_NAME} in the hub’s own token store. The editor keeps it in its secret storage and sends it only to the hub at ${origin}. With it, the Projects view lists every project on this machine, and a project whose token the editor cannot read is reached through the hub.`,
        '',
        'To take it back: itervox token list --hub, then itervox token revoke --hub <id>.',
      ].join('\n'),
    },
    'Create hub token',
  );
  if (sure !== 'Create hub token') return;
  deps.log(`hub: making a token with ${bin.bin} (from ${bin.from})`);
  const made = await vscode.window.withProgress(
    { location: vscode.ProgressLocation.Notification, title: 'Making a hub token…' },
    () => mintHubToken(deps.exec, bin.bin, { cwd: deps.cwd }),
  );
  if (!made.ok) {
    const said: Record<typeof made.why, string> = {
      missing: `Itervox: ${binText} could not be run, so no hub token was made. Set itervox.crew.itervoxPath to your itervox binary, then connect again.`,
      timeout: `Itervox: ${binText} did not finish in time; no hub token was stored.`,
      failed: `Itervox: making the hub token failed${made.detail ? `: ${plainText(made.detail, 200)}` : '.'}`,
      output: `Itervox: ${binText} did not print a token as expected, so nothing was stored.`,
    };
    deps.log(`hub: token not made (${made.why})`);
    const p = await vscode.window.showWarningMessage(
      said[made.why],
      ...(made.why === 'missing' ? ['Open settings'] : []),
    );
    if (p === 'Open settings')
      await vscode.commands.executeCommand(
        'workbench.action.openSettings',
        'itervox.crew.itervoxPath',
      );
    return;
  }
  // The hub reads its token store again within a moment of a write from
  // another process (every 200 ms): a refusal right away is asked again.
  // Each time, the hub must still answer as the one hub.lock named (the
  // dialog and the CLI took a while): otherwise the token is not sent.
  const client = hubClient(origin, made.token, deps.fetch);
  const check = async (): Promise<HubCheck | { ok: false; why: 'not-the-hub' }> =>
    (await hubHealthy(lock, deps.fetch)) ? hubWhoami(client) : { ok: false, why: 'not-the-hub' };
  let who = await check();
  for (let i = 0; !who.ok && who.why === 'refused' && i < VERIFY_TRIES; i++) {
    await new Promise((r) => setTimeout(r, deps.verifyMs ?? VERIFY_MS));
    who = await check();
  }
  if (!who.ok) {
    deps.log(`hub: the hub did not take the new token (${who.why})`);
    void vscode.window.showWarningMessage(
      who.why === 'refused'
        ? `Itervox: the hub at ${origin} did not take the new token (it was made in another home folder's store?), so it was not stored. Revoke it with itervox token list --hub.`
        : who.why === 'not-the-hub'
          ? `Itervox: the hub at ${origin} stopped answering while the token was made, so the token was not sent there or stored. Connect again in a moment; itervox token list --hub lists the token made.`
          : `Itervox: the hub at ${origin} did not answer after the token was made, so it was not stored. Connect again in a moment.`,
    );
    return;
  }
  await deps.token.set(made.token);
  deps.log(`hub: connected to ${origin} (${who.scope})`);
  deps.changed();
  void vscode.window.showInformationMessage(
    `Itervox: connected to the hub at ${origin}. The Projects view lists every project on this machine.`,
  );
}

/** "Itervox: Disconnect from the hub": forgets the editor's hub token. */
export async function disconnectHub(token: HubToken, changed: () => void): Promise<void> {
  if (!(await token.get())) {
    void vscode.window.showInformationMessage('Itervox: the editor holds no hub token.');
    return;
  }
  const sure = await vscode.window.showWarningMessage(
    'Forget the hub token?',
    {
      modal: true,
      detail:
        'The editor stops reading projects through the hub. The token stays in the hub’s store until you revoke it: itervox token list --hub, then itervox token revoke --hub <id>.',
    },
    'Forget',
  );
  if (sure !== 'Forget') return;
  await token.delete();
  changed();
  void vscode.window.showInformationMessage('Itervox: the hub token is forgotten.');
}
