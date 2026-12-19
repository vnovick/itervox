// status.ts: what is said when the daemon refuses, by where the token came
// from (one the editor cannot read, the hub's), and the connection line the
// tooltips carry: the project, the worktree, the token's source, never the
// token.

import assert from 'node:assert/strict';
import { describe, it } from 'node:test';
import type { FoundDaemon } from '../discovery';
import { connectionText, statusForHttp } from '../status';

const err = { code: 'unauthorized', message: 'missing or invalid bearer token' };

describe('statusForHttp', () => {
  it('says the Itervox app keeps a supervised daemon’s token, and offers the hub', () => {
    const s = statusForHttp('http://127.0.0.1:8090', 401, err, 'none', 'supervisor');
    assert.equal(s.text, 'The Itervox app started this daemon and keeps its access token.');
    assert.equal(s.action, 'connectHub');
    assert.match(s.hint ?? '', /Connect to the hub/);
    assert.match(s.hint ?? '', /itervox token create --name vscode --scope operator/);
  });

  it('says the editor cannot see a token from the daemon’s environment', () => {
    const s = statusForHttp('http://127.0.0.1:8090', 401, err, 'none', 'env');
    assert.match(s.text, /the access token it was started with \(ITERVOX_API_TOKEN\)/);
    assert.equal(s.action, 'setToken');
  });

  it('asks to connect again when the hub refuses its token, and names a refused token file', () => {
    const hub = statusForHttp('http://127.0.0.1:8089/hub/p/web', 401, err, 'hub');
    assert.equal(hub.text, 'The hub refused the editor’s hub token.');
    assert.equal(hub.action, 'connectHub');
    const file = statusForHttp('http://127.0.0.1:8090', 401, err, 'token-file');
    assert.equal(file.text, 'The daemon refused the token it wrote to its logs folder.');
    assert.equal(file.action, 'setToken');
    const plain = statusForHttp('http://127.0.0.1:8090', 401, err, 'none');
    assert.equal(plain.text, 'The daemon needs an access token.');
  });
});

describe('connectionText', () => {
  const found: FoundDaemon = {
    kind: 'found',
    folder: { id: 'file:///work/app', name: 'app', path: '/work/app' },
    base: 'http://127.0.0.1:8090',
    token: 'secret-token-never-shown',
    tokenFrom: 'token-file',
    via: 'registry',
    project: {
      name: 'app',
      dir: '/work/app',
      base: 'http://127.0.0.1:8090',
      workflow: '/work/app/WORKFLOW.md',
      pid: 1,
      version: '0.3.0',
      hubMember: true,
      workspaceRoot: '/ws',
    },
  };

  it('names the project, how it was found and where the token came from, never the token', () => {
    const t = connectionText(found);
    assert.equal(
      t,
      'Itervox: app’s daemon (/work/app) at http://127.0.0.1:8090. Token: the token the daemon wrote to its logs folder.',
    );
    assert.ok(!t.includes(found.token));
    const viaFile = connectionText({
      ...found,
      via: 'dashboard-url',
      project: undefined,
      tokenFrom: 'stored',
    });
    assert.equal(
      viaFile,
      'Itervox: the daemon at http://127.0.0.1:8090, from .itervox/dashboard_url. Token: the token stored with Itervox: Set access token.',
    );
  });

  it('says when the token cannot be read, rather than that none is needed', () => {
    const none = { ...found, tokenFrom: 'none' as const, token: '' };
    assert.match(connectionText(none), /Token: none\.$/);
    assert.match(
      connectionText({ ...none, unreadable: 'supervisor' }),
      /Token: none \(the Itervox app keeps this daemon’s token\)\.$/,
    );
    assert.match(
      connectionText({ ...none, unreadable: 'env' }),
      /Token: none \(the editor cannot see the ITERVOX_API_TOKEN the daemon was started with\)\.$/,
    );
  });

  it('says when the window is an issue’s worktree', () => {
    const wt = { ...found, worktree: { root: '/ws', folder: '/ws/worktrees/ENG-42' } };
    assert.match(connectionText(wt, 'ENG-42'), /This window is ENG-42’s worktree\./);
    assert.match(connectionText(wt), /This window is in its workspace folder\./);
    assert.match(
      connectionText({ ...found, tokenFrom: 'hub' }),
      /Token: the hub token, through the hub\.$/,
    );
  });
});
